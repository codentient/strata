// Batch execution for the apply path: the approved payload is split into
// object-boundary batches in the recorded order and executed one at a time,
// each in its own transaction scope — a failed batch rolls back its own
// effects and committed batches remain committed. This file owns the split
// and the loop; the per-batch transaction scope lives in the engine behind
// the Engine.ExecuteBatch seam.
package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"strata/internal/engine"
	"strata/internal/publish"
)

// applyBatchBound bounds each batch execution — every phase of an apply is
// bounded by an observable timeout, default 30 seconds.
const applyBatchBound = 30 * time.Second

// batchRecord is the per-batch record of one execution attempt — the
// account of where an approved batch landed. Never guess it: a batch whose
// commit state cannot be determined records unknown, never confirmed.
type batchRecord struct {
	// object is the recorded plan step the batch renders.
	object string
	state  engine.BatchCommit
}

// splitBatches cuts the approved payload into object-boundary batches — one
// batch per recorded step, in recorded order. It refuses (with a named
// error) when the split does not match the recorded steps, so a
// hand-assembled or malformed artifact is never executed on a guessed
// boundary.
func splitBatches(payload string, stepCount int) ([]string, error) {
	if strings.TrimSpace(payload) == "" {
		if stepCount != 0 {
			return nil, fmt.Errorf("artifact is inconsistent: empty payload carried with %d recorded step(s)", stepCount)
		}
		return []string{}, nil
	}
	batches := strings.Split(payload, "\nGO\n")
	if len(batches) != stepCount {
		return nil, fmt.Errorf("artifact is inconsistent: payload splits into %d batch(es) but %d step(s) are recorded", len(batches), stepCount)
	}
	for i, batch := range batches {
		if strings.TrimSpace(batch) == "" {
			return nil, fmt.Errorf("artifact is inconsistent: batch %d is empty", i+1)
		}
	}
	return batches, nil
}

// batchRunResult is the outcome of a batch-execution attempt: one record
// per attempted batch, the failing batch index (-1 on success or when the
// run stopped between batches), the failing batch's error (nil on success),
// and whether the run ended as an interruption — the CLI is interrupted,
// the connection is lost, or execution stalls. Interruption and failure are
// distinct outcomes: a batch that rolls back is a failure; a batch whose
// commit state is unknown, or any signal received, is an interruption.
type batchRunResult struct {
	records     []batchRecord
	failedIdx   int
	err         error
	interrupted bool
}

// runBatches executes the approved payload batch by batch, in the recorded
// order. Each batch runs under its own observable bound. Execution stops at
// the first failure or interruption — no further batch is attempted and the
// failing batch is named. Records are per attempted batch: confirmed batches
// remain committed, a batch that fails and rolls back records none (even if
// an interrupt signal arrives mid-batch — the recorded state is honest, never
// guessed), and a batch whose commit state cannot be determined records
// unknown. Committed batches are never rolled back.
func runBatches(eng engine.Engine, target string, art *publish.Artifact, batches []string, interrupt <-chan struct{}) batchRunResult {
	res := batchRunResult{failedIdx: -1}
	for i, batch := range batches {
		if interruptReceived(interrupt) {
			// The signal arrived before (i == 0) or between batches (i > 0):
			// no further batch is attempted. For i == 0 the loop returns
			// with zero records and the caller maps that to a preflight
			// refusal (nothing was attempted, nothing was recorded); for
			// i > 0 the last attempted batch was already recorded.
			res.interrupted = true
			return res
		}
		ctx, cancel := context.WithTimeout(context.Background(), applyBatchBound)
		state, execErr := eng.ExecuteBatch(ctx, target, batch)
		cancel()
		object := ""
		if i < len(art.Steps) {
			object = art.Steps[i].Object
		}
		if execErr != nil {
			if state != engine.BatchNone && state != engine.BatchUnknown {
				state = engine.BatchUnknown
			}
			res.records = append(res.records, batchRecord{object: object, state: state})
			res.failedIdx = i
			res.err = execErr
			if interruptReceived(interrupt) {
				// The signal arrived during this batch — the outcome is
				// interrupted regardless of the recorded state.
				res.interrupted = true
				return res
			}
			if state == engine.BatchUnknown {
				// Connection lost, stall, or interruption mid-batch — the
				// commit state cannot be determined, never confirmed.
				res.interrupted = true
				return res
			}
			return res
		}
		res.records = append(res.records, batchRecord{object: object, state: engine.BatchConfirmed})
	}
	if interruptReceived(interrupt) {
		// The signal arrived after the last batch but before the terminal
		// record is appended — every executed batch recorded confirmed, and
		// the outcome is interrupted, never success.
		res.interrupted = true
	}
	return res
}

// committedObjects names every confirmed batch, in recorded order.
func committedObjects(records []batchRecord) []string {
	var names []string
	for _, r := range records {
		if r.state == engine.BatchConfirmed {
			names = append(names, r.object)
		}
	}
	return names
}
