package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"strata/internal/desired"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func initIn(t *testing.T, dir string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := initCmd(dir, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestInitCreatesFreshFile(t *testing.T) {
	dir := t.TempDir()
	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 0, code)
	target := filepath.Join(dir, "strata.hcl")
	assert.Contains(t, out, target)
	assert.Empty(t, errOut)

	content, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Contains(t, string(content), "default_schema = \"dbo\"")
	assert.Contains(t, string(content), `schema "dbo"`)

	// The freshly initialized file parses as a valid desired-state document.
	doc, err := desired.Parse("strata.hcl", []byte(string(content)))
	require.NoError(t, err)
	assert.Equal(t, "dbo", doc.DefaultSchema)
	require.Len(t, doc.Schemas, 1)
	assert.Equal(t, "dbo", doc.Schemas[0].Name)
	// No procedural definitions are written.
	assert.Empty(t, doc.Views)
	assert.Empty(t, doc.Procedures)
	assert.Empty(t, doc.Functions)
	assert.Empty(t, doc.Triggers)
	assert.Empty(t, doc.DDLTriggers)

	// The temp file is gone after a successful publication.
	_, err = os.Stat(filepath.Join(dir, tmpFileName))
	assert.True(t, os.IsNotExist(err))
}

func TestInitRefusesExistingFile(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "strata.hcl")
	original := "default_schema = \"prod\"\n"
	require.NoError(t, os.WriteFile(target, []byte(original), 0o644))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, target)
	assert.Contains(t, errOut, "already exists")
	assert.Empty(t, out)

	// The existing file is never overwritten.
	content, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, original, string(content))
}

func TestInitCleansStaleTempAndCreates(t *testing.T) {
	dir := t.TempDir()
	// A stale temp file left by an interrupted run.
	require.NoError(t, os.WriteFile(filepath.Join(dir, tmpFileName), []byte("stale"), 0o644))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 0, code)
	assert.Contains(t, out, filepath.Join(dir, "strata.hcl"))
	assert.Empty(t, errOut)

	// The stale temp was cleaned before publication and a fresh file exists.
	_, err := os.Stat(filepath.Join(dir, tmpFileName))
	assert.True(t, os.IsNotExist(err))
	content, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	assert.Equal(t, initTemplate, string(content))
}

func TestInitRefusesSymlinkTempAndExternalTargetUntouched(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o644))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, tmpFileName)))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "refusing to remove non-regular temporary file")
	assert.Empty(t, out)

	// The external target must be untouched.
	b, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(b))
	// No strata.hcl published.
	_, err = os.Stat(filepath.Join(dir, "strata.hcl"))
	assert.True(t, os.IsNotExist(err))
}

func TestInitCleanupFailureBlocksPublication(t *testing.T) {
	dir := t.TempDir()
	tmp := filepath.Join(dir, tmpFileName)
	// A non-empty directory at the temp path cannot be removed: cleanup denied.
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "nested"), 0o755))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, tmp)
	assert.Contains(t, errOut, "refusing to remove non-regular temporary file")
	assert.Empty(t, out)

	// No new file is published.
	_, err := os.Stat(filepath.Join(dir, "strata.hcl"))
	assert.True(t, os.IsNotExist(err))
}

func TestInitCleanupFailureTakesPrecedenceOnRefusalPath(t *testing.T) {
	dir := t.TempDir()
	// Existing file AND a stale temp that cannot be removed.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "strata.hcl"), []byte("keep me"), 0o644))
	tmp := filepath.Join(dir, tmpFileName)
	require.NoError(t, os.MkdirAll(filepath.Join(tmp, "nested"), 0o755))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	// The cleanup failure is named as the failure — not the refusal.
	assert.Contains(t, errOut, tmp)
	assert.NotContains(t, errOut, "already exists")
	assert.Empty(t, out)

	content, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	assert.Equal(t, "keep me", string(content))
}

func TestInitRefusalPathCleansStaleTemp(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "strata.hcl"), []byte("keep me"), 0o644))
	tmp := filepath.Join(dir, tmpFileName)
	require.NoError(t, os.WriteFile(tmp, []byte("stale"), 0o644))

	code, _, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "already exists")

	// The stale temp was still cleaned up before the refusal was reported.
	_, err := os.Stat(tmp)
	assert.True(t, os.IsNotExist(err))
}

func TestInitWriteFailureLeavesNoPartialFile(t *testing.T) {
	// A directory that does not exist: the open fails, no file is published,
	// and nothing is left behind.
	missing := filepath.Join(t.TempDir(), "does-not-exist", "nested")

	code, out, errOut := initIn(t, missing)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not create temporary file")
	assert.Empty(t, out)

	// No partial strata.hcl ever appears.
	_, err := os.Stat(filepath.Join(missing, "strata.hcl"))
	assert.True(t, os.IsNotExist(err))
}

func TestInitPublicationConflictNeverOverwrites(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "strata.hcl")
	// A broken symlink at the target path: os.Stat sees ENOENT, so init
	// proceeds — but the exclusive link fails with EEXIST. This simulates
	// the conflict race deterministically.
	require.NoError(t, os.Symlink(filepath.Join(dir, "no-such-target"), target))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "conflict")
	assert.Empty(t, out)

	// The broken symlink is untouched.
	info, err := os.Lstat(target)
	require.NoError(t, err)
	assert.True(t, info.Mode()&os.ModeSymlink != 0)
}

func TestInitCannotAccessDirectory(t *testing.T) {
	// Stat of the stale temp fails with EACCES, which must be reported.
	// Permission bits do not block root: skip there.
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not block root")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o000))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot stat temporary file")
	assert.Empty(t, out)
}

// stubFileOps replaces the package-level file operations with failing or
// succeeding fakes, restoring the real ones on cleanup. pass err = nil to
// keep the real implementation.
func stubFileOps(t *testing.T, removeErr, linkErr error) {
	t.Helper()
	origRemove, origLink := removeFile, linkFile
	if removeErr != nil {
		removeFile = func(string) error { return removeErr }
	}
	if linkErr != nil {
		linkFile = func(_, _ string) error { return linkErr }
	}
	t.Cleanup(func() { removeFile, linkFile = origRemove, origLink })
}

func TestInitFsyncFailureAbortsWithoutSuccessLine(t *testing.T) {
	// A directory-fsync failure on the success path reports the failure and
	// exits non-zero without the 'created' line — the file is published,
	// but the CLI refuses to claim durability.
	dir := t.TempDir()
	oldFsync := fsyncDirFn
	fsyncDirFn = func(dir string) error { return fmt.Errorf("fsync denied") }
	t.Cleanup(func() { fsyncDirFn = oldFsync })

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "fsync denied")
	assert.NotContains(t, out, "created")

	// The file is still published — honest state.
	_, err := os.Stat(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
}

func TestInitWriteFailureLeftoverReported(t *testing.T) {
	// A write failure whose temp is left behind and whose cleanup removal
	// fails — both the cleanup failure and the write failure are reported.
	dir := t.TempDir()
	oldWrite, oldRemove := writeTemp, removeFile
	writeTemp = func(tmp, content string) error {
		_ = os.WriteFile(tmp, []byte("partial"), 0o644)
		return fmt.Errorf("simulated write failure")
	}
	removeFile = func(string) error { return fmt.Errorf("permission denied") }
	t.Cleanup(func() { writeTemp = oldWrite; removeFile = oldRemove })

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not remove leftover temporary file")
	assert.Contains(t, errOut, "could not create temporary file")
	assert.Empty(t, out)
}

func TestInitPublicationFailureLeftoverReported(t *testing.T) {
	// A publication failure whose temp can't be removed reports BOTH the
	// leftover cleanup failure and the publication failure.
	dir := t.TempDir()
	target := filepath.Join(dir, "strata.hcl")
	require.NoError(t, os.Symlink(filepath.Join(dir, "no-such-target"), target))
	stubFileOps(t, fmt.Errorf("simulated removal failure"), nil)

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not remove leftover temporary file")
	assert.Contains(t, errOut, "conflict publishing")
	assert.Empty(t, out)
}

func TestInitPublishFailureNonExist(t *testing.T) {
	// A publication error that is not EEXIST (here: a simulated generic
	// failure) is reported as a publication failure without overwriting.
	dir := t.TempDir()
	stubFileOps(t, nil, fmt.Errorf("simulated publish failure"))

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not publish")
	assert.Empty(t, out)
	// The partial temp file is cleaned up on failure.
	_, err := os.Stat(filepath.Join(dir, tmpFileName))
	assert.True(t, os.IsNotExist(err))
}

func TestInitSuccessLeftoverWarning(t *testing.T) {
	// A success-path temp-removal failure is a warning, not a failure: the
	// file exists and the command still reports creation and exits 0.
	dir := t.TempDir()
	stubFileOps(t, fmt.Errorf("simulated removal failure"), nil)

	code, out, errOut := initIn(t, dir)
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "created")
	assert.Contains(t, errOut, "could not remove temporary file")
	// The published file exists.
	_, err := os.Stat(filepath.Join(dir, "strata.hcl"))
	assert.NoError(t, err)
}
