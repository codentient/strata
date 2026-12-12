package cli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// initTemplate is the fresh target-state file written by strata init.
// It carries an explicit default_schema naming a declared schema (a file
// missing one would fail validate), and it writes no procedural
// definitions.
const initTemplate = `default_schema = "dbo"

schema "dbo" {}
`

// tmpFileName is the fixed name the in-flight temp file lives under, so a
// rerun can find and clean a stale temp left by an interrupted run.
const tmpFileName = ".strata-init.tmp"

const exitCodeFailure = 2

// File operations as package vars so failure paths — an injected removal or
// publication failure — are deterministically testable. Production code uses
// the package-level defaults (os.Remove, os.Link).
var (
	removeFile = os.Remove
	linkFile   = os.Link
)

// initCmd creates a fresh strata.hcl in dir, or reports why it cannot.
//
// No database is touched: init is an offline filesystem operation. It never
// overwrites an existing strata.hcl. The flow is stale-cleanup, refusal,
// temp write, exclusive atomic publication (link), then the success report.
func initCmd(dir string, out, err io.Writer) int {
	target := filepath.Join(dir, "strata.hcl")
	tmp := filepath.Join(dir, tmpFileName)

	// Stale cleanup: every invocation — first run, refusal path, or rerun —
	// removes a leftover temp before any publication. A non-regular temp
	// (symlink, directory) is refused, never deleted. A cleanup failure is
	// the primary failure and blocks publication.
	if st, statErr := os.Lstat(tmp); statErr == nil {
		if !st.Mode().IsRegular() {
			reportError(err, "init", "refusing to remove non-regular temporary file %s", tmp)
			return exitCodeFailure
		}
		if rmErr := removeFile(tmp); rmErr != nil {
			reportError(err, "init", "could not remove stale temporary file %s: %v", tmp, rmErr)
			return exitCodeFailure
		}
	} else if !os.IsNotExist(statErr) {
		reportError(err, "init", "cannot stat temporary file %s: %v", tmp, statErr)
		return exitCodeFailure
	}

	// Refusal path: never overwrite an existing strata.hcl. The stale temp
	// is already handled; the existing file is what must win.
	if _, statErr := os.Stat(target); statErr == nil {
		reportError(err, "init", "%s already exists", target)
		return exitCodeFailure
	} else if !os.IsNotExist(statErr) {
		reportError(err, "init", "cannot stat target file %s: %v", target, statErr)
		return exitCodeFailure
	}

	// Write the temp file.
	if writeErr := writeTemp(tmp, initTemplate); writeErr != nil {
		// Failure paths attempt their own temp removal; a removal failure
		// and the write failure are both reported, never one masking the
		// other. A nonexistent temp is not a failure — the write error is
		// the only one.
		if rmErr := removeTempIfRegular(tmp); rmErr != nil {
			reportError(err, "init", "could not remove leftover temporary file %s: %v", tmp, rmErr)
		}
		reportError(err, "init", "could not create temporary file %s: %v", tmp, writeErr)
		return exitCodeFailure
	}

	// Exclusive atomic publication: link() publishes without overwriting.
	if linkErr := linkFile(tmp, target); linkErr != nil {
		if rmErr := removeTempIfRegular(tmp); rmErr != nil {
			reportError(err, "init", "could not remove leftover temporary file %s: %v", tmp, rmErr)
		}
		if os.IsExist(linkErr) {
			reportError(err, "init", "conflict publishing %s — existing file wins", target)
			return exitCodeFailure
		}
		reportError(err, "init", "could not publish %s: %v", target, linkErr)
		return exitCodeFailure
	}

	// The file is published — fsync the directory so the hard-link
	// publication is durable, then report it. A leftover temp on the
	// success path is a warning, not a failure: the file exists.
	if syncErr := fsyncDirFn(dir); syncErr != nil {
		reportError(err, "init", "%v", syncErr)
		return exitCodeFailure
	}
	if removeErr := removeTempIfRegular(tmp); removeErr != nil {
		reportError(err, "init", "published %s, but could not remove temporary file %s: %v", target, tmp, removeErr)
	}
	_, _ = fmt.Fprintf(out, "%s created\n", target)
	return 0
}

func reportError(err io.Writer, command, format string, args ...any) {
	_, _ = fmt.Fprintf(err, "strata "+command+": "+format+"\n", args...)
}

// writeTemp writes content to the temp file durably (fsync before the
// caller publishes it). It is a package var so the failure path (a failed
// write) is deterministically testable; production code uses the real
// implementation.
var writeTemp = writeTempReal

func writeTempReal(tmp, content string) error {
	// openNoFollow (O_NOFOLLOW on unix): a symlink planted at the temp path is
	// refused (ELOOP) rather than followed — the temp must never write outside
	// its target. Windows has no no-follow flag (see openflags_windows.go).
	fd, err := syscall.Open(tmp, syscall.O_CREAT|syscall.O_WRONLY|syscall.O_TRUNC|openNoFollow, 0o644)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), tmp)
	defer func() { _ = f.Close() }() // best-effort; the returned error is the real one
	if _, err := f.WriteString(content); err != nil {
		return err
	}
	return f.Sync()
}
