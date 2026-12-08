package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
	"strata/internal/publish"
)

// stubInterrupt replaces the interrupt source with a manually-driven
// channel — closing the channel delivers an interrupt signal, deterministically.
func stubInterrupt(t *testing.T) chan struct{} {
	t.Helper()
	interrupt := make(chan struct{})
	old := interruptListener
	interruptListener = func() (<-chan struct{}, func()) {
		return interrupt, func() {}
	}
	t.Cleanup(func() { interruptListener = old })
	return interrupt
}

// historyRecords reads the appended history records of a project root.
func historyRecords(t *testing.T, dir string) []*publish.HistoryRecord {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	require.NoError(t, err)
	records, err := publish.ParseHistoryRecords(b)
	require.NoError(t, err)
	return records
}

// lastHistoryRecord returns the terminal record appended by the apply.
func lastHistoryRecord(t *testing.T, dir string) *publish.HistoryRecord {
	t.Helper()
	records := historyRecords(t, dir)
	require.NotEmpty(t, records, "expected at least the publication record")
	return records[len(records)-1]
}

func historyLineCount(t *testing.T, dir string) int {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	if err != nil {
		if os.IsNotExist(err) {
			return 0
		}
		t.Fatal(err)
	}
	return len(strings.Split(strings.TrimSuffix(string(b), "\n"), "\n"))
}

func TestApplyRecordsSuccessRecord(t *testing.T) {
	dir, _, art, artifactBytes := eligibleFixture(t, "localhost")

	before := historyLineCount(t, dir)
	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Contains(t, out, "applied 1 step(s)")

	assert.Equal(t, before+1, historyLineCount(t, dir), "exactly one record is appended")
	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeSuccess, record.Outcome)
	assert.Equal(t, publish.HashBytes(artifactBytes), *record.ArtifactHash)
	assert.Equal(t, art.PublishedNonce, *record.PublishedNonce)
	assert.Equal(t, "localhost", *record.Target)
	assert.Equal(t, []string{"dbo.users"}, record.Objects)
	assert.Equal(t, "dbo.users", *record.LastBatch)
	assert.Equal(t, "confirmed", *record.CommitState)
	_, err := time.Parse(time.RFC3339Nano, record.Timestamp)
	assert.NoError(t, err)
}

func TestApplyRecordsEmptyPlanSuccessRecord(t *testing.T) {
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", nil, "")

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "empty plan")
	assert.Equal(t, "", errOut)
	assert.Equal(t, 0, len(eng.executed))

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeSuccess, record.Outcome)
	assert.Equal(t, "localhost", *record.Target)
	assert.Empty(t, record.Objects)
	assert.Nil(t, record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyRecordsFailureRecord(t *testing.T) {
	steps := multiStepSteps("dbo.first", "dbo.second")
	payload := "BATCH ONE\nGO\nBATCH TWO"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH TWO" {
			return engine.BatchNone, fmt.Errorf("boom")
		}
		return engine.BatchConfirmed, nil
	}

	code, _, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 2/2 failed")

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeFailure, record.Outcome)
	assert.Equal(t, "localhost", *record.Target)
	assert.Equal(t, []string{"dbo.first"}, record.Objects)
	assert.Equal(t, "dbo.second", *record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyRecordsInterruptedDuringBatch(t *testing.T) {
	interrupt := stubInterrupt(t)
	steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
	payload := "BATCH ONE\nGO\nBATCH TWO\nGO\nBATCH THREE"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH TWO" {
			// The signal arrives mid-batch: the CLI is interrupted even
			// though the batch's commit state is unknown.
			close(interrupt)
			return engine.BatchUnknown, fmt.Errorf("connection lost")
		}
		return engine.BatchConfirmed, nil
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 2/3 interrupted")
	assert.Contains(t, out, "committed 1 batch(es): dbo.first")
	assert.Equal(t, []string{"BATCH ONE", "BATCH TWO"}, eng.executed)

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeInterrupted, record.Outcome)
	assert.Equal(t, "localhost", *record.Target)
	assert.Equal(t, []string{"dbo.first"}, record.Objects)
	assert.Equal(t, "dbo.second", *record.LastBatch)
	assert.Equal(t, "unknown", *record.CommitState)
}

func TestApplyRecordsInterruptedBetweenBatches(t *testing.T) {
	interrupt := stubInterrupt(t)
	steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
	payload := "BATCH ONE\nGO\nBATCH TWO\nGO\nBATCH THREE"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH ONE" {
			// The signal arrives between batches — the last attempted batch
			// was already confirmed and the outcome is interrupted.
			close(interrupt)
		}
		return engine.BatchConfirmed, nil
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "interrupted")
	assert.Contains(t, out, "committed 1 batch(es): dbo.first")
	assert.Equal(t, []string{"BATCH ONE"}, eng.executed, "no further batch is attempted")

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeInterrupted, record.Outcome)
	assert.Equal(t, []string{"dbo.first"}, record.Objects)
	assert.Equal(t, "dbo.first", *record.LastBatch)
	assert.Equal(t, "confirmed", *record.CommitState)
}

func TestApplyRecordsInterruptedAfterLastBatch(t *testing.T) {
	interrupt := stubInterrupt(t)
	steps := multiStepSteps("dbo.first", "dbo.second")
	payload := "BATCH ONE\nGO\nBATCH TWO"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH TWO" {
			// The signal fires inside the last batch — by the time the run
			// returns, the post-loop check still sees it, so the outcome is
			// interrupted rather than success.
			close(interrupt)
		}
		return engine.BatchConfirmed, nil
	}

	code, out, _ := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, out, "committed 2 batch(es): dbo.first, dbo.second")
	assert.Equal(t, []string{"BATCH ONE", "BATCH TWO"}, eng.executed)

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeInterrupted, record.Outcome)
	assert.Equal(t, []string{"dbo.first", "dbo.second"}, record.Objects)
	assert.Equal(t, "dbo.second", *record.LastBatch)
	assert.Equal(t, "confirmed", *record.CommitState)
}

func TestApplyRecordsPreflightInterruptionAsRefusal(t *testing.T) {
	interrupt := stubInterrupt(t)
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// The signal arrives before the first batch is attempted — before the
	// preflight boundary check, so the outcome is refused and nothing runs.
	close(interrupt)

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "interrupted during preflight")
	assert.Contains(t, out, "no batches were attempted")
	assert.Equal(t, 0, len(eng.executed), "no batch is ever executed")

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Equal(t, "localhost", *record.Target)
	assert.Empty(t, record.Objects)
	assert.Nil(t, record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyEmptyPlanSignalBeforeConfirmationIsRefused(t *testing.T) {
	interrupt := stubInterrupt(t)
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", nil, "")
	// The signal arrives before the final confirmation — the empty plan is
	// still in preflight, so the outcome is refused and nothing consumes.
	close(interrupt)

	code, _, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "interrupted during preflight")
	assert.Equal(t, 0, len(eng.executed))

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Equal(t, "localhost", *record.Target)
	assert.Empty(t, record.Objects)
	assert.Nil(t, record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

// closeOnRead closes the interrupt channel when the gate reads it — the
// signal fires inside the gate's Read, before the confirmation is
// processed; the gate still receives "y" and returns, so the post-gate
// check sees the signal and the outcome is interrupted rather than refused.
type closeOnRead struct {
	ch chan struct{}
	in io.Reader
}

func (r closeOnRead) Read(p []byte) (int, error) {
	select {
	case <-r.ch:
	default:
		close(r.ch)
	}
	return r.in.Read(p)
}

func TestApplyEmptyPlanSignalAfterConfirmationIsInterrupted(t *testing.T) {
	interrupt := stubInterrupt(t)
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", nil, "")
	// Interactive confirmation — the gate reads "y"; the signal fires at
	// the gate read, so by the time the post-confirmation check runs the
	// signal is already in flight and the outcome is interrupted.
	stubStdin(t, closeOnRead{interrupt, bytes.NewReader([]byte("y\n"))})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "interrupted during execution")
	assert.Equal(t, 0, len(eng.executed))

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeInterrupted, record.Outcome)
	assert.Equal(t, "localhost", *record.Target)
	assert.Empty(t, record.Objects)
	assert.Nil(t, record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyRefusedRecordCarriesNullTargetBeforeConnection(t *testing.T) {
	dir, _, art, artifactBytes := eligibleFixture(t, "prod")

	// Wrong target: the artifact was built for prod; the invocation targets
	// dev. No connection is opened — the record carries null target.
	code, _, errOut := applyIn(t, dir, "dev")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "wrong target")

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Equal(t, publish.HashBytes(artifactBytes), *record.ArtifactHash)
	assert.Equal(t, art.PublishedNonce, *record.PublishedNonce)
	assert.Nil(t, record.Target)
	assert.Empty(t, record.Objects)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyRefusedRecordCarriesTargetAfterConnection(t *testing.T) {
	dir, _, art, artifactBytes := eligibleFixture(t, "localhost")
	// The reviewer refuses — the connection was already established.
	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "not confirmed")

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Equal(t, publish.HashBytes(artifactBytes), *record.ArtifactHash)
	assert.Equal(t, art.PublishedNonce, *record.PublishedNonce)
	assert.Equal(t, "localhost", *record.Target)
	assert.Nil(t, record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyUsageErrorRecordsRefusedRecord(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	before := historyLineCount(t, dir)
	code, _, errOut := applyIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "usage")

	assert.Equal(t, before+1, historyLineCount(t, dir), "a refusal records exactly one record")
	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Nil(t, record.ArtifactHash)
	assert.Nil(t, record.PublishedNonce)
	assert.Nil(t, record.Target)
	assert.Empty(t, record.Objects)
	assert.Nil(t, record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}

func TestApplyMalformedHistoryAppendsNoRecord(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.WriteFile(histPath, []byte("not json\n"), 0o644))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "history")
	assert.Equal(t, 0, eng.calls)

	// The malformed file is named and never repaired — no record appended.
	after, err := os.ReadFile(histPath)
	require.NoError(t, err)
	assert.Equal(t, "not json\n", string(after))
}

func TestApplyHandRestoredMalformedHistoryIsRefused(t *testing.T) {
	// A history file restored by hand (e.g. from a backup) that is still
	// malformed is refused with a named error — the CLI never repairs it and
	// never adds to it.
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.WriteFile(histPath, []byte(`{"outcome":"nonsense","timestamp":"2024-01-01"}`+"\n"), 0o644))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unknown outcome")
	assert.Equal(t, 0, eng.calls)
	records := historyRecords(t, dir)
	assert.Len(t, records, 1, "the hand-restored file is untouched")
}

func TestApplyLockHeldRecordsRefusedRecord(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")

	lockPath := applyLockPath(dir, "localhost")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()

	before := historyLineCount(t, dir)
	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "in flight")
	assert.Equal(t, 0, eng.calls)
	assert.Equal(t, before+1, historyLineCount(t, dir))

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Nil(t, record.Target)
	assert.Empty(t, record.Objects)
}

func TestApplyHistoryAppendFailureExitsNonZero(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	old := openHistory
	openHistory = func(path string, flag int, perm os.FileMode) (historyFile, error) {
		return nil, errors.New("denied")
	}
	t.Cleanup(func() { openHistory = old })

	code, _, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not append history record")

	// The terminal record is not written — the artifact may appear eligible
	// again, so the run must not look successful.
	records := historyRecords(t, dir)
	assert.Len(t, records, 1, "only the publication record remains")
}

func TestApplyConsumedArtifactAppendedRefusalRecord(t *testing.T) {
	dir, eng, art, artifactBytes := eligibleFixture(t, "localhost")
	// A pre-existing success record consumes the artifact.
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomeSuccess)

	before := historyLineCount(t, dir)
	code, _, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "consumed artifact")
	assert.Equal(t, 0, eng.calls)

	assert.Equal(t, before+1, historyLineCount(t, dir), "exactly one refusal record is appended")
	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeRefused, record.Outcome)
	assert.Equal(t, publish.HashBytes(artifactBytes), *record.ArtifactHash)
	assert.Equal(t, art.PublishedNonce, *record.PublishedNonce)
	assert.Nil(t, record.Target, "a pre-connection refusal carries null target")
}

func TestApplyFinishAppendValidationFailureAppendsNoRecord(t *testing.T) {
	// A refusal whose record cannot be appended (the history file is
	// malformed at append time) is refused with a named error — the record
	// is never appended. The lock-held path never reaches the preflight
	// history gate, so the terminal validation is the only check at play.
	dir, _, _, _ := eligibleFixture(t, "localhost")
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.WriteFile(histPath, []byte("not json\n"), 0o644))

	f, err := os.OpenFile(applyLockPath(dir, "localhost"), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "in flight")
	assert.Contains(t, errOut, "could not append history record")
	after, err := os.ReadFile(histPath)
	require.NoError(t, err)
	assert.Equal(t, "not json\n", string(after))
}

func TestApplyFinishAppendNonRegularHistoryIsRefused(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.Remove(histPath))
	require.NoError(t, os.Mkdir(histPath, 0o755))

	f, err := os.OpenFile(applyLockPath(dir, "localhost"), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not append history record")
	assert.Contains(t, errOut, "not a regular file")
}

func TestApplyFinishAppendUnreadableHistoryIsRefused(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not block root")
	}
	dir, _, _, _ := eligibleFixture(t, "localhost")
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.Chmod(histPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(histPath, 0o644) })

	f, err := os.OpenFile(applyLockPath(dir, "localhost"), os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	t.Cleanup(func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not append history record")
}

func TestApplyFinishAppendFsyncFailureExitsNonZero(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	old := fsyncDirFn
	fsyncDirFn = func(dir string) error { return errors.New("fsync denied") }
	t.Cleanup(func() { fsyncDirFn = old })

	code, _, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not fsync directory")
}

func TestApplyRecordsBatchNoneSignalMidBatchAsInterrupted(t *testing.T) {
	// A signal that arrives during a batch whose commit state is none —
	// the run was interrupted, not a plain failure.
	interrupt := stubInterrupt(t)
	steps := multiStepSteps("dbo.first", "dbo.second")
	payload := "BATCH ONE\nGO\nBATCH TWO"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH TWO" {
			close(interrupt)
			return engine.BatchNone, fmt.Errorf("assertion failed")
		}
		return engine.BatchConfirmed, nil
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 2/2 interrupted")
	assert.Contains(t, out, "committed 1 batch(es): dbo.first")

	record := lastHistoryRecord(t, dir)
	assert.Equal(t, publish.OutcomeInterrupted, record.Outcome)
	assert.Equal(t, []string{"dbo.first"}, record.Objects)
	assert.Equal(t, "dbo.second", *record.LastBatch)
	assert.Equal(t, "none", *record.CommitState)
}
