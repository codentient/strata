package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"strata/internal/desired"
	"strata/internal/publish"
)

// applyLockPrefix prefixes the per-target lock file. The file is keyed by a
// hash of the target so two applies against different targets of the same
// project root do not contend, while two applies against the same target do.
const applyLockPrefix = ".strata.apply-"

// applyLockPath returns the path of the exclusive lock file for (dir, target).
// The file is an anchor for flock; its content carries nothing.
func applyLockPath(dir, target string) string {
	sum := publish.HashBytes([]byte(target))
	return filepath.Join(dir, applyLockPrefix+sum[:16]+".lock")
}

// applyLock is a held exclusive lock. The caller releases it via defer so the
// lock spans the eligibility checks.
type applyLock struct {
	f *os.File
}

// acquireApplyLock takes the exclusive lock for (dir, target) without
// waiting — a held lock is reported, not waited out.
func acquireApplyLock(dir, target string) (*applyLock, error) {
	p := applyLockPath(dir, target)
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("cannot open apply lock %s: %w", p, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("apply already in flight for target %q", target)
		}
		return nil, fmt.Errorf("cannot lock %s: %w", p, err)
	}
	return &applyLock{f: f}, nil
}

func (l *applyLock) release() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}

// validateArtifactShape rejects a parsed artifact that is structurally
// unreadable — the required fields are missing, the version is unknown, the
// classification is not a known value, or the engine is not one this CLI can
// execute. Anything malformed is refused before any connection or execution.
func validateArtifactShape(a *publish.Artifact) error {
	if a.Version != publish.Version {
		return fmt.Errorf("unsupported artifact version %d (expected %d)", a.Version, publish.Version)
	}
	if strings.TrimSpace(a.Engine) == "" {
		return fmt.Errorf("missing engine")
	}
	if a.Engine != "SQL Server" {
		return fmt.Errorf("unsupported engine: %s", a.Engine)
	}
	if strings.TrimSpace(a.Target) == "" {
		return fmt.Errorf("missing target")
	}
	if strings.TrimSpace(a.DesiredStateSHA256) == "" {
		return fmt.Errorf("missing desired_state_sha256")
	}
	if strings.TrimSpace(a.SnapshotSHA256) == "" {
		return fmt.Errorf("missing snapshot_sha256")
	}
	if strings.TrimSpace(a.PayloadSHA256) == "" {
		return fmt.Errorf("missing payload_sha256")
	}
	if strings.TrimSpace(a.PublishedNonce) == "" {
		return fmt.Errorf("missing published_nonce")
	}
	if a.PlanClassification != publish.ClassificationNonDestructive && a.PlanClassification != publish.ClassificationDestructive {
		return fmt.Errorf("unknown plan classification %q", a.PlanClassification)
	}
	return nil
}

// interruptListener is the interrupt-source seam: it returns a channel that
// closes when an interrupt signal is received, plus a stop func that tears
// the listener down. Production registers real SIGINT/SIGTERM handlers;
// tests substitute a manually-driven channel to drive the interrupt path
// deterministically.
var interruptListener = func() (<-chan struct{}, func()) {
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	interrupt := make(chan struct{})
	done := make(chan struct{})
	go func() {
		select {
		case <-sigCh:
			close(interrupt)
		case <-done:
		}
	}()
	return interrupt, func() {
		close(done)
		signal.Stop(sigCh)
	}
}

// interruptReceived reports whether an interrupt signal has arrived. One
// signal is enough to decide the terminal outcome; the check is non-blocking
// and idempotent.
func interruptReceived(interrupt <-chan struct{}) bool {
	select {
	case <-interrupt:
		return true
	default:
		return false
	}
}

// applyOutcome is one apply invocation's terminal state: the exit code and
// the history record to append. A nil record means the history file is
// malformed or unreadable — the CLI never repairs history, so no record is
// appended and the caller exits non-zero.
type applyOutcome struct {
	code   int
	record *publish.HistoryRecord
}

// buildRecord assembles the terminal history record for an apply invocation.
// artifactHash and published_nonce are carried only when the artifact was
// read and validated — a missing, malformed, or shape-invalid artifact
// carries nulls. target is carried only once the connection has been
// established; a refusal before the connection can be opened carries null.
func buildRecord(outcome publish.Outcome, art *publish.Artifact, artifactBytes []byte, target *string, objects []string, lastBatch *string, commitState string, ts time.Time) *publish.HistoryRecord {
	var hash, nonce *string
	if art != nil && artifactBytes != nil {
		h := publish.HashBytes(artifactBytes)
		hash = &h
		if art.PublishedNonce != "" {
			n := art.PublishedNonce
			nonce = &n
		}
	}
	return publish.ApplyRecord(hash, nonce, target, outcome, objects, lastBatch, commitState, ts)
}

// targetPtr returns a pointer to target, or nil when target is empty — the
// "carrier" for the record's target identity.
func targetPtr(target string) *string {
	if target == "" {
		return nil
	}
	t := target
	return &t
}

// refuses builds the refused terminal record with the connection-established
// target carried: zero batches attempted, none last attempted, none commit.
func refuses(art *publish.Artifact, artifactBytes []byte, target string, ts time.Time) *publish.HistoryRecord {
	return buildRecord(publish.OutcomeRefused, art, artifactBytes, targetPtr(target), nil, nil, "none", ts)
}

// finishApply appends the terminal record (unless nil) and returns the exit
// code: the record write failure is reported and forces a non-zero exit —
// the record must exist or the apply must not look successful.
func finishApply(dir string, res applyOutcome, errOut io.Writer) int {
	if res.record == nil {
		return res.code
	}
	histPath := filepath.Join(dir, publish.HistoryFileName)
	if err := validateAppendableHistory(histPath); err != nil {
		reportError(errOut, "apply", "could not append history record: %v", err)
		return exitCodeFailure
	}
	if err := appendHistory(histPath, res.record); err != nil {
		reportError(errOut, "apply", "could not append history record: %v", err)
		return exitCodeFailure
	}
	if err := fsyncDirFn(dir); err != nil {
		reportError(errOut, "apply", "could not fsync directory: %v", err)
		return exitCodeFailure
	}
	return res.code
}

// validateAppendableHistory refuses a non-regular, unreadable, or malformed
// history file before the record is appended — the CLI never repairs history.
// A missing file is valid (nothing recorded yet).
func validateAppendableHistory(histPath string) error {
	if stat, err := os.Lstat(histPath); err == nil {
		if !stat.Mode().IsRegular() {
			return fmt.Errorf("refusing to append a non-file history file %s (not a regular file)", histPath)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("cannot stat history file %s: %v", histPath, err)
	}
	historyBytes, err := readRegularFile(histPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("could not read history %s: %v", histPath, err)
	}
	if err := publish.ValidateHistoryBytes(historyBytes); err != nil {
		return err
	}
	return nil
}

// applyCmd verifies the approved artifact against the current desired-state
// file, live database, and target, then executes the approved payload —
// batch by batch, in the recorded order, each batch in its own transaction
// scope (owned by the engine) — only after every gate passes, including
// the review gate. A failed batch stops the run; committed batches remain
// committed. Every invocation appends exactly one history record —
// success/failure/interrupted/refused — before the process returns; a
// malformed history file stops the run with a named error and no record is
// appended. (The "published" record is plan's terminal record, not apply's.)
func applyCmd(dir string, args []string, out, errOut io.Writer) int {
	interrupt, stopInterrupt := interruptListener()
	defer stopInterrupt()

	// Parse the --yes attestation flag and the target. --yes asserts the
	// review happened and the prior attempt settled — it is not itself
	// the review.
	var yes bool
	var positional []string
	for _, arg := range args {
		if arg == "--yes" {
			yes = true
			continue
		}
		if strings.HasPrefix(arg, "-") {
			return finishApply(dir, applyOutcome{usageError(out, errOut, "unexpected argument: "+arg), refuses(nil, nil, "", now())}, errOut)
		}
		positional = append(positional, arg)
	}
	if len(positional) == 0 {
		return finishApply(dir, applyOutcome{usageError(out, errOut, "missing target: usage: strata apply <target> [--yes]"), refuses(nil, nil, "", now())}, errOut)
	}
	if len(positional) > 1 {
		return finishApply(dir, applyOutcome{usageError(out, errOut, "unexpected arguments: "+strings.Join(positional, " ")), refuses(nil, nil, "", now())}, errOut)
	}
	target := strings.TrimSpace(positional[0])
	if target == "" {
		return finishApply(dir, applyOutcome{usageError(out, errOut, "missing target: usage: strata apply <target> [--yes]"), refuses(nil, nil, "", now())}, errOut)
	}

	// The exclusive lock is taken before the eligibility checks and held
	// for the rest of the command — a second concurrent apply for the
	// same project root and target is refused.
	lock, lockErr := acquireApplyLock(dir, target)
	if lockErr != nil {
		reportError(errOut, "apply", "%s", lockErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(nil, nil, "", now())}, errOut)
	}
	defer lock.release()

	// The artifact is the unit of review — parse it and verify the
	// structural contract before anything else.
	artifactPath := filepath.Join(dir, publish.ArtifactFileName)
	rawBytes, readErr := readRegularFile(artifactPath)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			reportError(errOut, "apply", "missing artifact %s — run strata plan first", artifactPath)
		} else {
			reportError(errOut, "apply", "cannot read artifact %s: %v", artifactPath, readErr)
		}
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(nil, nil, "", now())}, errOut)
	}
	var art publish.Artifact
	if err := json.Unmarshal(rawBytes, &art); err != nil {
		reportError(errOut, "apply", "malformed artifact %s: %v", artifactPath, err)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(nil, nil, "", now())}, errOut)
	}
	if shapeErr := validateArtifactShape(&art); shapeErr != nil {
		reportError(errOut, "apply", "malformed artifact %s: %v", artifactPath, shapeErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(nil, nil, "", now())}, errOut)
	}

	// The desired-state file is read, parsed, and validated from scratch —
	// before any connection. A missing or invalid declaration stops the run.
	path := filepath.Join(dir, "strata.hcl")
	content, readErr := os.ReadFile(path)
	if readErr != nil {
		reportError(errOut, "apply", "cannot read %s: %v", path, readErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}
	doc, parseErr := desired.Parse(string(content))
	if parseErr != nil {
		reportError(errOut, "apply", "%s", parseErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}
	if diags := desired.Validate(doc); len(diags) > 0 {
		reportError(errOut, "apply", "%s: %d diagnostic(s)", path, len(diags))
		for _, d := range diags {
			reportError(errOut, "apply", "  - %s", d)
		}
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}

	// Target identity: the current connection must target the server
	// instance and database recorded in the artifact.
	if art.Target != target {
		reportError(errOut, "apply", "wrong target: artifact was built for %q, current target is %q", art.Target, target)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}

	// Payload and desired-state hashes: recomputed from the artifact and
	// the file bytes — never trusted from the recorded values.
	if publish.PayloadSHA256(art.Payload) != art.PayloadSHA256 {
		reportError(errOut, "apply", "payload hash mismatch: the artifact's payload does not match its recorded hash")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}
	if publish.HashBytes(content) != art.DesiredStateSHA256 {
		reportError(errOut, "apply", "desired-state hash mismatch: the file changed since the plan was taken")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}

	// History must be readable and valid before the record checks. A
	// non-regular or missing path is handled as below; a malformed file is
	// a named refusal, never a repair — no record is appended.
	histPath := filepath.Join(dir, publish.HistoryFileName)
	if stat, lstatErr := os.Lstat(histPath); lstatErr == nil {
		if !stat.Mode().IsRegular() {
			reportError(errOut, "apply", "refusing to read a non-file history file %s (not a regular file)", histPath)
			return finishApply(dir, applyOutcome{exitCodeFailure, nil}, errOut)
		}
	} else if !os.IsNotExist(lstatErr) {
		reportError(errOut, "apply", "cannot stat history file %s: %v", histPath, lstatErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, nil}, errOut)
	}
	historyBytes, histReadErr := readRegularFile(histPath)
	if histReadErr != nil && !os.IsNotExist(histReadErr) {
		reportError(errOut, "apply", "could not read history %s: %v", histPath, histReadErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, nil}, errOut)
	}
	if validateErr := publish.ValidateHistoryBytes(historyBytes); validateErr != nil {
		reportError(errOut, "apply", "%s", validateErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, nil}, errOut)
	}

	// Parse the records once — both the publication and consumption gates
	// read the same file.
	recomputed := publish.HashBytes(rawBytes)
	records, parseErr := publish.ParseHistoryRecords(historyBytes)
	if parseErr != nil {
		reportError(errOut, "apply", "%s", parseErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, nil}, errOut)
	}
	published := false
	consumed := false
	for _, record := range records {
		if record.PublishedNonce == nil || *record.PublishedNonce != art.PublishedNonce {
			continue
		}
		if record.Outcome == publish.OutcomePublished && record.ArtifactHash != nil && *record.ArtifactHash == recomputed {
			published = true
		}
		if record.Outcome == publish.OutcomeSuccess || record.Outcome == publish.OutcomeFailure || record.Outcome == publish.OutcomeInterrupted {
			consumed = true
		}
	}
	if !published {
		reportError(errOut, "apply", "unpublished artifact: no published record in %s matches the artifact's nonce and content hash", histPath)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}
	if consumed {
		reportError(errOut, "apply", "consumed artifact: nonce %s already executed (success, failure, or interruption) — a fresh plan is required", art.PublishedNonce)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}

	// The live snapshot is re-read immediately before execution, and its
	// hash must equal the value recorded in the artifact.
	eng, lookupErr := lookupEngine("SQL Server")
	if lookupErr != nil {
		reportError(errOut, "apply", "%s", lookupErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, "", now())}, errOut)
	}
	ctx, cancel := context.WithTimeout(context.Background(), planReadBound)
	snap, snapErr := eng.Snapshot(ctx, target)
	cancel()
	if snapErr != nil {
		reportError(errOut, "apply", "snapshot: %v", snapErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}
	if snap.Hash != art.SnapshotSHA256 {
		reportError(errOut, "apply", "live snapshot hash mismatch: the database no longer matches the snapshot the plan was rendered from")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}

	// The hash-locked gate passed. The artifact is split into its batches —
	// an inconsistent artifact is refused before it can be reviewed or
	// executed.
	batches, splitErr := splitBatches(art.Payload, len(art.Steps))
	if splitErr != nil {
		reportError(errOut, "apply", "%s", splitErr)
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}

	// An empty plan's preflight ends at the final confirmation received
	// below — a signal arriving anywhere before it is a refusal: zero
	// batches attempted and the artifact is not consumed. A non-empty
	// plan's preflight ends at the last preflight check (the re-verification
	// above), and the signal is caught just before the batch loop.
	if len(batches) == 0 && interruptReceived(interrupt) {
		_, _ = fmt.Fprintf(out, "apply: interrupted — no batches were attempted\n")
		reportError(errOut, "apply", "interrupted during preflight — no batches were attempted")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}

	// The review gate: the exact artifact — payload, change summary, and
	// each delta's risk classification — is printed, and the apply
	// proceeds only on an explicit confirmation: the interactive prompt or
	// the --yes attestation.
	if !reviewGate(&art, recomputed, yes, stdin, out) {
		reportError(errOut, "apply", "not confirmed — no approved payload is executed")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}

	// The human may have taken minutes to confirm, and the artifact, the
	// desired-state file, or the live database may have moved under them —
	// the hash-locked contract is re-verified immediately before execution:
	// a mismatch refuses with nothing executed. For an empty plan the
	// preflight ends when the final confirmation is received and nothing
	// follows, so the re-verification is skipped entirely.
	if len(art.Steps) > 0 {
		freshBytes, freshArtErr := readRegularFile(artifactPath)
		if freshArtErr != nil {
			reportError(errOut, "apply", "cannot read artifact %s: %v", artifactPath, freshArtErr)
			return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
		}
		if publish.HashBytes(freshBytes) != recomputed {
			reportError(errOut, "apply", "artifact hash mismatch: the artifact changed since the review")
			return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
		}
		freshContent, freshReadErr := os.ReadFile(path)
		if freshReadErr != nil {
			reportError(errOut, "apply", "cannot read %s: %v", path, freshReadErr)
			return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
		}
		if publish.HashBytes(freshContent) != art.DesiredStateSHA256 {
			reportError(errOut, "apply", "desired-state hash mismatch: the file changed since the review")
			return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
		}
		freshCtx, freshCancel := context.WithTimeout(context.Background(), planReadBound)
		freshSnap, freshSnapErr := eng.Snapshot(freshCtx, target)
		freshCancel()
		if freshSnapErr != nil {
			reportError(errOut, "apply", "snapshot: %v", freshSnapErr)
			return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
		}
		if freshSnap.Hash != art.SnapshotSHA256 {
			reportError(errOut, "apply", "live snapshot hash mismatch: the database no longer matches the snapshot the plan was rendered from")
			return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
		}
	}

	// The empty plan left preflight at the final confirmation — an
	// interruption anywhere after that point is terminal interruption,
	// not a preflight refusal. For a non-empty plan the preflight ended at
	// the last preflight check (the re-verification above).
	if len(batches) == 0 {
		if interruptReceived(interrupt) {
			_, _ = fmt.Fprintf(out, "apply: interrupted — no batches were attempted\n")
			reportError(errOut, "apply", "interrupted during execution — no batches were attempted")
			return finishApply(dir, applyOutcome{exitCodeFailure, buildRecord(publish.OutcomeInterrupted, &art, rawBytes, targetPtr(target), nil, nil, "none", now())}, errOut)
		}
		_, _ = fmt.Fprintf(out, "apply: empty plan — no batches to execute\n")
		return finishApply(dir, applyOutcome{0, buildRecord(publish.OutcomeSuccess, &art, rawBytes, targetPtr(target), nil, nil, "none", now())}, errOut)
	}

	// A signal arriving during preflight — including one that arrives after
	// the last preflight check but before the first batch is attempted —
	// is a refusal: zero batches attempted, nothing executed.
	if interruptReceived(interrupt) {
		_, _ = fmt.Fprintf(out, "apply: interrupted — no batches were attempted\n")
		reportError(errOut, "apply", "interrupted during preflight — no batches were attempted")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}

	// The approved payload is executed batch by batch, in the recorded
	// order — each batch in its own transaction scope (owned by the
	// engine). A failed batch rolls back its own effects; committed batches
	// remain committed.
	res := runBatches(eng, target, &art, batches, interrupt)

	// The terminal outcome, computed once — at record time, from the
	// receipt of every batch and the interrupt state — never guessed.
	committed := committedObjects(res.records)
	notAttempted := len(batches) - len(res.records)

	if res.interrupted && len(res.records) == 0 {
		// The signal landed in the preflight window — between the
		// pre-loop check and the first batch — nothing was attempted.
		// A refusal, not an interruption: the artifact is not consumed.
		_, _ = fmt.Fprintf(out, "apply: interrupted — no batches were attempted\n")
		reportError(errOut, "apply", "interrupted during preflight — no batches were attempted")
		return finishApply(dir, applyOutcome{exitCodeFailure, refuses(&art, rawBytes, target, now())}, errOut)
	}

	if res.interrupted {
		// Interruption is reported honestly: what was executed is named, no
		// unconfirmed batch is ever reported as success.
		if len(committed) > 0 {
			_, _ = fmt.Fprintf(out, "apply: committed %d batch(es): %s\n", len(committed), strings.Join(committed, ", "))
		} else {
			_, _ = fmt.Fprintf(out, "apply: no batches committed\n")
		}
		_, _ = fmt.Fprintf(out, "apply: %d batch(es) not attempted\n", notAttempted)
		if res.failedIdx >= 0 {
			failed := res.records[res.failedIdx]
			reportError(errOut, "apply", "batch %d/%d interrupted: %s (%s) — %v", res.failedIdx+1, len(batches), failed.object, failed.state, res.err)
		} else {
			reportError(errOut, "apply", "apply interrupted — no further batch attempted")
		}

		var lastBatch *string
		commitState := "none"
		if len(res.records) > 0 {
			last := res.records[len(res.records)-1]
			b := last.object
			lastBatch = &b
			commitState = string(last.state)
		}
		return finishApply(dir, applyOutcome{exitCodeFailure, buildRecord(publish.OutcomeInterrupted, &art, rawBytes, targetPtr(target), committed, lastBatch, commitState, now())}, errOut)
	}

	if res.failedIdx >= 0 {
		// The failing batch is named; everything that committed is named
		// too — nothing after the failing batch is attempted.
		failed := res.records[res.failedIdx]
		reportError(errOut, "apply", "batch %d/%d failed: %s (%s) — %v", res.failedIdx+1, len(batches), failed.object, failed.state, res.err)
		if len(committed) > 0 {
			_, _ = fmt.Fprintf(out, "apply: committed %d batch(es): %s\n", len(committed), strings.Join(committed, ", "))
		} else {
			_, _ = fmt.Fprintf(out, "apply: no batches committed\n")
		}
		_, _ = fmt.Fprintf(out, "apply: %d batch(es) not attempted\n", notAttempted)

		last := res.records[len(res.records)-1]
		b := last.object
		return finishApply(dir, applyOutcome{exitCodeFailure, buildRecord(publish.OutcomeFailure, &art, rawBytes, targetPtr(target), committed, &b, string(last.state), now())}, errOut)
	}

	// Success: the approved payload ran exactly as recorded.
	_, _ = fmt.Fprintf(out, "apply: applied %d step(s): %s\n", len(batches), strings.Join(committed, ", "))
	last := res.records[len(res.records)-1]
	b := last.object
	return finishApply(dir, applyOutcome{0, buildRecord(publish.OutcomeSuccess, &art, rawBytes, targetPtr(target), committed, &b, string(last.state), now())}, errOut)
}
