package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/publish"
	"strata/internal/sqlserver"
)

// fakeEngine is a test engine stand-in: it returns the canned snapshot
// (or error) and never touches a database. ExecuteBatch is scriptable:
// execBatch, when set, is consulted per batch and may return a commit
// state alongside a non-nil error. executed records the batches handed to
// ExecuteBatch, in call order.
type fakeEngine struct {
	name      string
	snapshot  *engine.Snapshot
	err       error
	calls     int
	execBatch func(ctx context.Context, batch string) (engine.BatchCommit, error)
	executed  []string
}

func (f *fakeEngine) Name() string { return f.name }

func (f *fakeEngine) Snapshot(ctx context.Context, target string) (*engine.Snapshot, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	snap := *f.snapshot
	snap.Target = target
	snap.Hash = engine.ComputeHash(&snap)
	return &snap, nil
}

func (f *fakeEngine) ExecuteBatch(ctx context.Context, target string, batch string) (engine.BatchCommit, error) {
	f.executed = append(f.executed, batch)
	if f.execBatch != nil {
		return f.execBatch(ctx, batch)
	}
	return engine.BatchConfirmed, nil
}

// Compare delegates to the SQL Server comparison composition: the fake
// stands in for the registered engine, not for the comparison itself.
func (f *fakeEngine) Compare(doc *desired.Document, snap *engine.Snapshot) engine.Comparison {
	return sqlserver.CompareAll(doc, snap)
}

// minimalStrataHcl is a file that passes validation with no objects — an
// empty plan.
const minimalStrataHcl = `default_schema = "dbo"

schema "dbo" {}
`

func stubEngine(t *testing.T, eng *fakeEngine) {
	t.Helper()
	old := lookupEngine
	lookupEngine = func(name string) (engine.Engine, error) {
		if name != "SQL Server" {
			return nil, fmt.Errorf("unsupported engine: %s", name)
		}
		return eng, nil
	}
	t.Cleanup(func() { lookupEngine = old })
}

func stubPlanFileOps(t *testing.T, removeErr, renameErr error, writeErr error, openErr error) {
	t.Helper()
	oldRemove, oldRename, oldWrite, oldOpen := removeFile, renameFile, writeTemp, openHistory
	if removeErr != nil {
		removeFile = func(path string) error { return removeErr }
	}
	if renameErr != nil {
		renameFile = func(oldPath, newPath string) error { return renameErr }
	}
	if writeErr != nil {
		writeTemp = func(tmp, content string) error { return writeErr }
	}
	if openErr != nil {
		openHistory = func(path string, flag int, perm os.FileMode) (historyFile, error) {
			return nil, openErr
		}
	}
	t.Cleanup(func() {
		removeFile, renameFile, writeTemp, openHistory = oldRemove, oldRename, oldWrite, oldOpen
	})
}

func snapshotWithTarget(target string, mutate func(*engine.Snapshot)) *engine.Snapshot {
	snap := &engine.Snapshot{Target: target}
	if mutate != nil {
		mutate(snap)
	}
	snap.Hash = engine.ComputeHash(snap)
	return snap
}

// artifactBytes reads and verifies nothing about the artifact beyond its
// JSON shape; the tests below check the semantic contract.
func readArtifact(t *testing.T, dir string) (publish.Artifact, []byte) {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, publish.ArtifactFileName))
	require.NoError(t, err)
	var art publish.Artifact
	require.NoError(t, json.Unmarshal(b, &art))
	return art, b
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func planIn(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := planCmd(dir, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestPlanWritesCompleteSelfConsistentArtifact(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)

	snap := snapshotWithTarget("localhost", nil)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	code, out, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "plan: wrote")

	art, b := readArtifact(t, dir)
	assert.Equal(t, "SQL Server", art.Engine)
	assert.Equal(t, "localhost", art.Target)
	// Desired-state hash matches the file bytes.
	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	assert.Equal(t, sha256Hex(fileBytes), art.DesiredStateSHA256)
	// Snapshot hash matches the snapshot the delta was rendered from.
	assert.Equal(t, snap.Hash, art.SnapshotSHA256)
	// Payload hash matches the payload.
	assert.Equal(t, sha256Hex([]byte(art.Payload)), art.PayloadSHA256)
	// The table create delta is rendered.
	assert.Contains(t, art.Payload, "CREATE TABLE")
	assert.Len(t, art.Steps, 1)
	assert.Equal(t, "table", art.Steps[0].Kind)
	// The plan is not destructive (a plain CREATE).
	assert.Equal(t, publish.ClassificationNonDestructive, art.PlanClassification)
	assert.Equal(t, publish.ClassificationNonDestructive, art.Steps[0].Classification())
	// Summary names the primary delta.
	assert.Contains(t, art.Summary, "table not found in the live database")
	// Fresh nonce printed in the report.
	assert.Contains(t, out, art.PublishedNonce)
	assert.Len(t, art.PublishedNonce, 32)

	// The publication record is appended, nonce-matched to the artifact.
	historyBytes, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	require.NoError(t, err)
	lines := bytes.Split(historyBytes, []byte("\n"))
	nonEmpty := make([][]byte, 0, len(lines))
	for _, l := range lines {
		if len(bytes.TrimSpace(l)) > 0 {
			nonEmpty = append(nonEmpty, l)
		}
	}
	require.Len(t, nonEmpty, 1)
	var record publish.HistoryRecord
	require.NoError(t, json.Unmarshal(nonEmpty[0], &record))
	assert.NotNil(t, record.ArtifactHash)
	assert.Equal(t, sha256Hex(b), *record.ArtifactHash)
	assert.NotNil(t, record.PublishedNonce)
	assert.Equal(t, art.PublishedNonce, *record.PublishedNonce)
	assert.NotNil(t, record.Target)
	assert.Equal(t, "localhost", *record.Target)
	assert.Equal(t, publish.OutcomePublished, record.Outcome)
	assert.Equal(t, []string{}, record.Objects)
}

func TestPlanEmptyPlanWritesExplicitlyEmptyArtifact(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	snap := snapshotWithTarget("localhost", nil)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	code, out, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "0 step(s)")

	art, _ := readArtifact(t, dir)
	assert.Equal(t, "", art.Payload)
	assert.Equal(t, "", art.Summary)
	assert.Equal(t, publish.ClassificationNonDestructive, art.PlanClassification)
	assert.Equal(t, []publish.Step{}, art.Steps)
	assert.Equal(t, publish.PayloadSHA256(""), art.PayloadSHA256)

	// The publication record is appended even for an empty plan.
	historyBytes, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	require.NoError(t, err)
	assert.Contains(t, string(historyBytes), art.PublishedNonce)
	assert.Contains(t, string(historyBytes), "published")
}

func TestPlanRefusesWholePlanOnSynonymBlocker(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
}

synonym "s" {
  target = "dbo.users"
}
`)

	// A live synonym whose recorded target is three-part, matching the
	// declared synonym's name — the plan fails with a blocker.
	snap := snapshotWithTarget("localhost", func(s *engine.Snapshot) {
		s.Synonyms = []engine.SynonymRecord{
			{Schema: "dbo", Name: "s", BaseSchema: "dbo", BaseObject: "users", TargetForm: "three-part"},
		}
	})
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	// A previous artifact from a prior run must be untouched.
	previous := filepath.Join(dir, publish.ArtifactFileName)
	require.NoError(t, os.WriteFile(previous, []byte(`{"old":true}`), 0o644))

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "a target this plan does not support")
	assert.Contains(t, errOut, "dbo.s")
	// No new artifact: the previous one is untouched.
	b, err := os.ReadFile(previous)
	require.NoError(t, err)
	assert.Equal(t, `{"old":true}`, string(b))
	// No publication record appended.
	_, err = os.Stat(filepath.Join(dir, publish.HistoryFileName))
	assert.True(t, os.IsNotExist(err))
}

func TestPlanDestructiveDeltaFlaggedDestructive(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
}
`)

	// Live table has a stale column the declaration does not carry — the
	// delta drops it, which is destructive.
	snap := snapshotWithTarget("localhost", func(s *engine.Snapshot) {
		s.Tables = []engine.TableRecord{{Schema: "dbo", Name: "users"}}
		s.Columns = []engine.ColumnRecord{
			{Schema: "dbo", Table: "users", Name: "stale_col", Type: "int", Nullable: true},
		}
	})
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 0, code, errOut)
	assert.Empty(t, errOut)

	art, _ := readArtifact(t, dir)
	assert.Equal(t, publish.ClassificationDestructive, art.PlanClassification)
	require.NotEmpty(t, art.Steps)
	for _, step := range art.Steps {
		assert.True(t, step.Destructive, "step %s must be destructive", step.Object)
	}
	assert.Contains(t, art.Payload, "DROP COLUMN")
}

func TestPlanReplacesPreviousArtifactAndAppendsRecord(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// Deterministic nonces: the second run's publication supersedes the
	// first.
	nonces := []string{"nonce-one", "nonce-two"}
	index := -1
	oldNonce := nonce
	nonce = func() (string, error) {
		index++
		if index >= len(nonces) {
			return "", fmt.Errorf("no nonce left")
		}
		return nonces[index], nil
	}
	t.Cleanup(func() { nonce = oldNonce })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	// First publication.
	code, _, errOut := planIn(t, dir, "localhost")
	require.Equal(t, 0, code, errOut)
	art1, bytes1 := readArtifact(t, dir)
	assert.Equal(t, "nonce-one", art1.PublishedNonce)

	// Seed a previous artifact whose nonce will NOT be overwritten — the
	// fresh publication must replace it.
	previous := filepath.Join(dir, publish.ArtifactFileName)
	require.NoError(t, os.WriteFile(previous, bytes1, 0o644))

	// Second publication — same content, new nonce.
	code, _, errOut = planIn(t, dir, "localhost")
	require.Equal(t, 0, code, errOut)
	art2, bytes2 := readArtifact(t, dir)
	assert.Equal(t, "nonce-two", art2.PublishedNonce)
	assert.NotEqual(t, art1.PublishedNonce, art2.PublishedNonce)
	assert.NotEqual(t, sha256Hex(bytes1), sha256Hex(bytes2))

	// Two published records, one per publication, in order.
	historyBytes, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	require.NoError(t, err)
	lines := bytes.Split(historyBytes, []byte("\n"))
	records := []publish.HistoryRecord{}
	for _, line := range lines {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var r publish.HistoryRecord
		require.NoError(t, json.Unmarshal(line, &r))
		records = append(records, r)
	}
	require.Len(t, records, 2)
	assert.Equal(t, "nonce-one", *records[0].PublishedNonce)
	assert.Equal(t, "nonce-two", *records[1].PublishedNonce)
	assert.Equal(t, art2.PublishedNonce, *records[1].PublishedNonce)
}

func TestPlanNamesSkippedUnsupportedSynonymAndContinues(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// A live synonym with an unsupported recorded target and no matching
	// declaration — skipped, named, and the plan still publishes.
	snap := snapshotWithTarget("localhost", func(s *engine.Snapshot) {
		s.Synonyms = []engine.SynonymRecord{
			{Schema: "dbo", Name: "other", BaseSchema: "dbo", BaseObject: "users", TargetForm: "four-part"},
		}
	})
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	code, out, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "skipped: dbo.other (four-part)")
}

func TestPlanMissingTargetErrors(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	for _, args := range [][]string{
		nil,
		{""},
		{"   "},
	} {
		code, _, errOut := planIn(t, dir, args...)
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "missing target")
	}
}

func TestPlanExtraArgumentsError(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	code, _, errOut := planIn(t, dir, "localhost", "extra")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unexpected arguments")
}

func TestPlanMissingFile(t *testing.T) {
	dir := t.TempDir()

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "strata plan: cannot read")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanParseError(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "default_schema = dbo\n")

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "strata plan:")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanValidationDiagnostics(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "default_schema = \"dbo\"\n")

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "diagnostic(s)")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanSnapshotFailure(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	eng := &fakeEngine{name: "SQL Server", err: fmt.Errorf("connection refused")}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "snapshot")
	assert.Contains(t, errOut, "connection refused")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanCleansStaleTempAndPublishes(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	stale := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o644))

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.NoFileExists(t, stale)
	assert.FileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanStaleTempCleanupDeniedBlocksPlan(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	stale := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.WriteFile(stale, []byte("stale"), 0o644))

	old := removeFile
	removeFile = func(path string) error { return fmt.Errorf("permission denied") }
	t.Cleanup(func() { removeFile = old })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not remove stale temporary file")
	assert.Contains(t, errOut, "stale")
	// No artifact, no history.
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
	assert.NoFileExists(t, filepath.Join(dir, publish.HistoryFileName))
}

func TestPlanNonceFailureNamedErrorAndNoArtifact(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	oldNonce := nonce
	nonce = func() (string, error) { return "", fmt.Errorf("entropy unavailable") }
	t.Cleanup(func() { nonce = oldNonce })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "entropy unavailable")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
	assert.NoFileExists(t, filepath.Join(dir, publish.HistoryFileName))
}

func TestPlanFsyncFailureAbortsWithoutSuccessLine(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	oldFsync := fsyncDirFn
	fsyncDirFn = func(dir string) error { return fmt.Errorf("fsync denied") }
	t.Cleanup(func() { fsyncDirFn = oldFsync })

	code, out, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "fsync denied")
	assert.NotContains(t, out, "plan: wrote")
	// The artifact and record are on disk — the publication exists; the
	// CLI reports the durability failure instead of claiming success.
	db, err := os.ReadFile(filepath.Join(dir, "strata.plan.json"))
	require.NoError(t, err)
	assert.Contains(t, string(db), `"steps"`)
}

func TestFsyncDirReportsUnreadableDirectory(t *testing.T) {
	err := fsyncDir(filepath.Join(t.TempDir(), "missing"))
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "could not open directory")
}

func TestFsyncDirSucceedsOnExistingDirectory(t *testing.T) {
	assert.NoError(t, fsyncDir(t.TempDir()))
}

func TestWriteTempRefusesSymlinkTemp(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o644))
	tmp := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.Symlink(target, tmp))

	err := writeTemp(tmp, "payload")
	assert.Error(t, err)

	// The symlink target must be untouched.
	b, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, "keep", string(b))
}

func TestRemoveTempIfRegularToleratesMissingTemp(t *testing.T) {
	dir := t.TempDir()
	assert.NoError(t, removeTempIfRegular(filepath.Join(dir, publish.TempFileName)))
}

func TestRemoveTempIfRegularRemovesRegularTemp(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.WriteFile(stale, []byte("partial"), 0o644))
	assert.NoError(t, removeTempIfRegular(stale))
	assert.NoFileExists(t, stale)
}

func TestRemoveTempIfRegularRefusesNonRegularTemp(t *testing.T) {
	dir := t.TempDir()
	stale := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.Mkdir(stale, 0o755))
	err := removeTempIfRegular(stale)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-file")
	// The directory survives untouched.
	_, err = os.Stat(stale)
	assert.NoError(t, err)
}

func TestRemoveTempIfRegularRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "elsewhere")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o644))
	stale := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.Symlink(target, stale))
	err := removeTempIfRegular(stale)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "non-file")
	// The symlink target is untouched.
	b, readErr := os.ReadFile(target)
	require.NoError(t, readErr)
	assert.Equal(t, "keep", string(b))
}

func TestPlanRefusesNonFileStaleTemp(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// A directory planted at the temp path must never be deleted — the
	// plan refuses with a named error and writes nothing.
	stale := filepath.Join(dir, publish.TempFileName)
	require.NoError(t, os.Mkdir(stale, 0o755))

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "refusing to remove non-file stale temporary file")
	_, err := os.Stat(stale)
	assert.NoError(t, err) // the directory must survive untouched
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanWriteFailureLeavesNoPartialArtifact(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// A previous artifact must survive the failed write.
	previous := filepath.Join(dir, publish.ArtifactFileName)
	require.NoError(t, os.WriteFile(previous, []byte(`{"old":true}`), 0o644))

	stubPlanFileOps(t, nil, nil, fmt.Errorf("ENOSPC"), nil)

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not write artifact")
	b, err := os.ReadFile(previous)
	require.NoError(t, err)
	assert.Equal(t, `{"old":true}`, string(b))
	// No temp, no history.
	assert.NoFileExists(t, filepath.Join(dir, publish.TempFileName))
	assert.NoFileExists(t, filepath.Join(dir, publish.HistoryFileName))
}

func TestPlanWriteFailureLeftoverCleanupFailureReported(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// The new write fails mid-publication — leaving the temp on disk — and
	// the cleanup removal also fails: the leftover is named as a cleanup
	// failure (and the write failure names itself after the cleanup error).
	writeTemp = func(tmp, content string) error {
		_ = os.WriteFile(tmp, []byte("partial"), 0o644)
		return fmt.Errorf("ENOSPC")
	}
	oldRemove := removeFile
	removeFile = func(path string) error { return fmt.Errorf("permission denied") }
	t.Cleanup(func() { writeTemp = writeTempReal; removeFile = oldRemove })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not remove leftover temporary file")
	assert.Contains(t, errOut, publish.TempFileName)
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanRenameFailureLeavesPreviousArtifactUntouched(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	previous := filepath.Join(dir, publish.ArtifactFileName)
	require.NoError(t, os.WriteFile(previous, []byte(`{"old":true}`), 0o644))

	oldRename := renameFile
	renameFile = func(oldPath, newPath string) error { return fmt.Errorf("rename denied") }
	t.Cleanup(func() { renameFile = oldRename })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not publish artifact")
	b, err := os.ReadFile(previous)
	require.NoError(t, err)
	assert.Equal(t, `{"old":true}`, string(b))
	assert.NoFileExists(t, filepath.Join(dir, publish.TempFileName))
}

func TestPlanRenameFailureLeftoverCleanupFailureReported(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	oldRename, oldRemove := renameFile, removeFile
	renameFile = func(oldPath, newPath string) error { return fmt.Errorf("rename denied") }
	removeFile = func(path string) error { return fmt.Errorf("permission denied") }
	t.Cleanup(func() { renameFile, removeFile = oldRename, oldRemove })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not remove leftover temporary file")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}

func TestPlanHistoryUnreadableLeavesArtifactIneligible(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// A directory planted at the history path is refused before any read.
	require.NoError(t, os.Mkdir(filepath.Join(dir, publish.HistoryFileName), 0o755))

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "refusing to read or append a non-file history file")
	// The artifact is published but no record is appended — it is
	// ineligible for apply.
	art, _ := readArtifact(t, dir)
	assert.NotEmpty(t, art.PublishedNonce)
}

func TestPlanHistorySymlinkRefusedAndExternalTargetUntouched(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// A symlink at the history path is never followed — the external
	// target must not be read, created, or appended.
	targetDir := t.TempDir()
	target := filepath.Join(targetDir, "outside.json")
	require.NoError(t, os.WriteFile(target, []byte("keep"), 0o644))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, publish.HistoryFileName)))

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "refusing to read or append a non-file history file")
	b, err := os.ReadFile(target)
	require.NoError(t, err)
	assert.Equal(t, "keep", string(b))
}

func TestPlanMalformedHistoryLeavesArtifactIneligible(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.HistoryFileName), []byte("not-json\n"), 0o644))

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "history line 1")
	art, _ := readArtifact(t, dir)
	assert.NotEmpty(t, art.PublishedNonce)
	// No new record was appended: the file still carries only the corrupt line.
	b, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	require.NoError(t, err)
	assert.Equal(t, "not-json\n", string(b))
}

func TestPlanHistoryAppendFailureLeavesArtifactIneligible(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	oldOpen := openHistory
	openHistory = func(path string, flag int, perm os.FileMode) (historyFile, error) {
		return nil, fmt.Errorf("ENOSPC")
	}
	t.Cleanup(func() { openHistory = oldOpen })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not append publication record")
	art, _ := readArtifact(t, dir)
	assert.NotEmpty(t, art.PublishedNonce)
}

type fakeHistoryFile struct{ failOn string }

func (f *fakeHistoryFile) Write(p []byte) (int, error) {
	if f.failOn == "write" {
		return 0, fmt.Errorf("disk full")
	}
	return len(p), nil
}

func (f *fakeHistoryFile) Sync() error {
	if f.failOn == "sync" {
		return fmt.Errorf("fsync failed")
	}
	return nil
}

func (f *fakeHistoryFile) Close() error { return nil }

func TestPlanHistoryWriteFailureLeavesArtifactIneligible(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	oldOpen := openHistory
	openHistory = func(path string, flag int, perm os.FileMode) (historyFile, error) {
		return &fakeHistoryFile{failOn: "write"}, nil
	}
	t.Cleanup(func() { openHistory = oldOpen })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not append publication record")
	art, _ := readArtifact(t, dir)
	assert.NotEmpty(t, art.PublishedNonce)
}

func TestPlanHistorySyncFailureLeavesArtifactIneligible(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	oldOpen := openHistory
	openHistory = func(path string, flag int, perm os.FileMode) (historyFile, error) {
		return &fakeHistoryFile{failOn: "sync"}, nil
	}
	t.Cleanup(func() { openHistory = oldOpen })

	eng := &fakeEngine{name: "SQL Server", snapshot: snapshotWithTarget("localhost", nil)}
	stubEngine(t, eng)

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not append publication record")
	art, _ := readArtifact(t, dir)
	assert.NotEmpty(t, art.PublishedNonce)
}

func TestPlanUnsupportedEngineNamesAndNeverConnects(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, minimalStrataHcl)

	// The CLI only asks for SQL Server, so simulate an unsupported
	// registration via the lookup seam.
	old := lookupEngine
	lookupEngine = func(name string) (engine.Engine, error) {
		return nil, fmt.Errorf("unsupported engine: %s", name)
	}
	t.Cleanup(func() { lookupEngine = old })

	code, _, errOut := planIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unsupported engine")
	assert.NoFileExists(t, filepath.Join(dir, publish.ArtifactFileName))
}
