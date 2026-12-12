package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/plan"
	"strata/internal/publish"
)

// planReadBound bounds the snapshot read — every section of the snapshot is
// read under this deadline, matching the spec's default 30 seconds. A var so
// tests can shrink it and exercise the stalled-read abort; production keeps
// the same 30 seconds.
var planReadBound = 30 * time.Second

// historyFile is the append handle appendHistory needs — a slice of os.File
// just wide enough to keep the write/fsync failure paths injectable.
type historyFile interface {
	Write(p []byte) (int, error)
	Sync() error
	Close() error
}

// File operations as package vars so failure paths — a denied temp removal
// or history append — are deterministically testable. Production code uses
// the real os operations.
var (
	lookupEngine = engine.Lookup
	renameFile   = os.Rename
	openHistory  = openHistoryReal
	fsyncDirFn   = fsyncDir
	now          = time.Now
	nonce        = publish.FreshNonce
)

// openHistoryReal opens the history file in append mode with openNoFollow —
// a symlink planted at the history path is refused (ELOOP) rather than
// followed to an unrelated file (Windows: no no-follow flag; see
// openflags_windows.go).
func openHistoryReal(path string, flag int, perm os.FileMode) (historyFile, error) {
	// O_APPEND was requested at the call site; openNoFollow is enforced here
	// regardless of the caller's requested flags.
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_WRONLY|syscall.O_APPEND|openNoFollow, 0o644)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// planCmd computes the delta from a fresh snapshot and publishes the
// approval-ready artifact atomically. It writes two files: the artifact
// (strata.plan.json) and, only after the rename, the publication record
// (strata.history.json). A failure before the rename leaves no partial
// artifact and the previous artifact untouched; a failure after the rename
// leaves an ineligible artifact on disk (no published record) — the
// developer re-runs `strata plan`.
func planCmd(dir string, args []string, out, err io.Writer) int {
	if len(args) == 0 {
		return usageError(out, err, "missing target: usage: strata plan <target>")
	}
	if len(args) > 1 {
		return usageError(out, err, "unexpected arguments: "+strings.Join(args[1:], " "))
	}
	target := strings.TrimSpace(args[0])
	if target == "" {
		return usageError(out, err, "missing target: usage: strata plan <target>")
	}

	tmp := filepath.Join(dir, publish.TempFileName)

	// Stale cleanup — same precedence as init: a leftover temp from an
	// interrupted run is removed before any publication attempt. A
	// denial names the path and blocks the plan. The removal only accepts
	// a regular file: anything else at the temp path is never deleted.
	if stat, statErr := os.Lstat(tmp); statErr == nil {
		if !stat.Mode().IsRegular() {
			reportError(err, "plan", "refusing to remove non-file stale temporary file %s (not a regular file)", tmp)
			return exitCodeFailure
		}
		if rmErr := removeFile(tmp); rmErr != nil {
			reportError(err, "plan", "could not remove stale temporary file %s: %v", tmp, rmErr)
			return exitCodeFailure
		}
	} else if !os.IsNotExist(statErr) {
		reportError(err, "plan", "cannot stat temporary file %s: %v", tmp, statErr)
		return exitCodeFailure
	}

	// Read and parse the desired-state file — before any connection.
	path := filepath.Join(dir, "strata.hcl")
	content, readErr := os.ReadFile(path)
	if readErr != nil {
		reportError(err, "plan", "cannot read %s: %v", path, readErr)
		return exitCodeFailure
	}
	doc, parseErr := desired.Parse(path, content)
	if parseErr != nil {
		reportError(err, "plan", "%s", parseErr)
		return exitCodeFailure
	}
	diags := desired.Validate(doc)
	if len(diags) > 0 {
		reportError(err, "plan", "%s: %d diagnostic(s)", path, len(diags))
		for _, d := range diags {
			reportError(err, "plan", "  - %s", d)
		}
		return exitCodeFailure
	}

	// Look up the engine and read a fresh, read-only snapshot under a bound.
	eng, lookupErr := lookupEngine("SQL Server")
	if lookupErr != nil {
		reportError(err, "plan", "%s", lookupErr)
		return exitCodeFailure
	}
	ctx, cancel := context.WithTimeout(context.Background(), planReadBound)
	snap, snapErr := eng.Snapshot(ctx, target)
	cancel()
	if snapErr != nil {
		reportError(err, "plan", "snapshot: %v", snapErr)
		return exitCodeFailure
	}

	// Compare through the registered engine: the engine owns which
	// comparisons run and their refusal semantics. A refusal refuses the
	// whole plan — no artifact is written and no record is appended.
	comp := eng.Compare(doc, snap)
	rendered, renderErr := plan.Render(doc, snap, comp.Deltas, comp.Synonym)
	if renderErr != nil {
		reportError(err, "plan", "%v", renderErr)
		return exitCodeFailure
	}

	// Build the artifact: a fresh nonce per publication, the payload hash
	// recomputed from the payload, the plan-level classification, one
	// per-delta classification line, and the change summary.
	steps := make([]publish.Step, 0, len(rendered.Steps))
	for _, s := range rendered.Steps {
		steps = append(steps, publish.Step{
			Object:      s.Object.String(),
			Kind:        s.Object.Kind,
			Phase:       string(s.Phase),
			Destructive: s.Destructive,
			Reason:      s.Reason,
		})
	}
	classification := publish.ClassificationNonDestructive
	if rendered.Destructive {
		classification = publish.ClassificationDestructive
	}
	freshNonce, nonceErr := nonce()
	if nonceErr != nil {
		reportError(err, "plan", "%v", nonceErr)
		return exitCodeFailure
	}
	artifact := publish.Build(
		eng.Name(),
		target,
		publish.HashBytes(content),
		snap.Hash,
		rendered.Payload,
		classification,
		steps,
		publish.ComposeSummary(steps),
		freshNonce,
	)
	b, marshalErr := artifact.Marshal()
	if marshalErr != nil {
		reportError(err, "plan", "%v", marshalErr)
		return exitCodeFailure
	}

	// Atomic write: temp file, fsync, rename. A failed write or rename
	// leaves the previous artifact untouched — the temp is removed (or the
	// leftover named as a cleanup failure).
	targetPath := filepath.Join(dir, publish.ArtifactFileName)
	if writeErr := writeTemp(tmp, string(b)); writeErr != nil {
		if rmErr := removeTempIfRegular(tmp); rmErr != nil {
			reportError(err, "plan", "could not remove leftover temporary file %s: %v", tmp, rmErr)
		}
		reportError(err, "plan", "could not write artifact: %v", writeErr)
		return exitCodeFailure
	}
	if renameErr := renameFile(tmp, targetPath); renameErr != nil {
		if rmErr := removeTempIfRegular(tmp); rmErr != nil {
			reportError(err, "plan", "could not remove leftover temporary file %s: %v", tmp, rmErr)
		}
		reportError(err, "plan", "could not publish artifact %s: %v", targetPath, renameErr)
		return exitCodeFailure
	}

	// The artifact is renamed — the publication record is appended only
	// after the rename, via a single append-mode write. A failure here
	// leaves the artifact on disk with no matching published record, so
	// apply refuses it; the developer re-runs `strata plan`.
	histPath := filepath.Join(dir, publish.HistoryFileName)
	// The history path must be a regular file (or absent) — anything else,
	// including a symlink, is refused before any read or append. os.Lstat
	// so a dangling symlink is not followed to an unrelated file.
	if stat, lstatErr := os.Lstat(histPath); lstatErr == nil {
		if !stat.Mode().IsRegular() {
			reportError(err, "plan", "refusing to read or append a non-file history file %s (not a regular file)", histPath)
			return exitCodeFailure
		}
	} else if !os.IsNotExist(lstatErr) {
		reportError(err, "plan", "cannot stat history file %s: %v", histPath, lstatErr)
		return exitCodeFailure
	}
	historyBytes, histReadErr := readRegularFile(histPath)
	if histReadErr != nil && !os.IsNotExist(histReadErr) {
		reportError(err, "plan", "could not read history %s: %v", histPath, histReadErr)
		return exitCodeFailure
	}
	if validateErr := publish.ValidateHistoryBytes(historyBytes); validateErr != nil {
		reportError(err, "plan", "%v", validateErr)
		return exitCodeFailure
	}
	record := publish.PublicationRecord(artifact, b, now())
	if appendErr := appendHistory(histPath, record); appendErr != nil {
		reportError(err, "plan", "could not append publication record: %v", appendErr)
		return exitCodeFailure
	}
	// fsync the directory once: it covers both the rename and the history
	// entry (including a newly created file). A failure is honest — the
	// artifact and record exist, but the publication may be lost on crash,
	// so the CLI reports it and exits non-zero without a success line.
	if syncErr := fsyncDirFn(dir); syncErr != nil {
		reportError(err, "plan", "%v", syncErr)
		return exitCodeFailure
	}

	_, _ = fmt.Fprintf(out, "plan: wrote %s — %d step(s), %s, nonce %s\n",
		targetPath, len(rendered.Steps), artifact.Classification(), artifact.PublishedNonce)
	for _, s := range rendered.Skipped {
		_, _ = fmt.Fprintf(out, "  skipped: %s.%s (%s)\n", s.Schema, s.Name, s.TargetForm)
	}
	return 0
}

// fsyncDir fsyncs the directory holding the published files, so the rename
// and the first created history entry survive a crash.
func fsyncDir(dir string) error {
	d, openErr := os.Open(dir)
	if openErr != nil {
		return fmt.Errorf("could not open directory %s: %w", dir, openErr)
	}
	defer func() { _ = d.Close() }()
	if syncErr := d.Sync(); syncErr != nil {
		return fmt.Errorf("could not fsync directory %s: %w", dir, syncErr)
	}
	return nil
}

// removeTempIfRegular removes tmp only if it is a regular file — a
// non-file at the temp path (e.g. a planted directory) is never deleted.
// A missing temp is not an error.
func removeTempIfRegular(tmp string) error {
	st, err := os.Lstat(tmp)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("refusing to remove non-file temp %s", tmp)
	}
	return removeFile(tmp)
}

// readRegularFile reads a regular file, refusing symlinks (openNoFollow,
// O_NOFOLLOW on unix) at the open — the artifact/history files must never be
// followed to an unrelated path.
func readRegularFile(path string) ([]byte, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|openNoFollow, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()
	return io.ReadAll(f)
}

// appendHistory writes one record as a single line of the history file via
// a single append-mode write, so overlapping writers never clobber each
// other's records.
func appendHistory(path string, r *publish.HistoryRecord) error {
	b, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("publish: marshal history record: %w", err)
	}
	f, err := openHistory(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return fmt.Errorf("publish: open history: %w", err)
	}
	defer func() { _ = f.Close() }() // best-effort; the write error is the reported one
	if _, err := f.Write(append(b, '\n')); err != nil {
		return fmt.Errorf("publish: write history: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("publish: fsync history: %w", err)
	}
	return nil
}
