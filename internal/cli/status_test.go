package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/publish"
	"strata/internal/sqlserver"
)

// statusValidFile declares schema dbo and the users table with one
// aligned column — the same file plan_test.go and validate_test.go use.
const statusValidFile = `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
}
`

// statusAlignedSnapshot is the live view the valid file matches exactly:
// schema dbo, table users with a non-null id column of type int.
func statusAlignedSnapshot() *engine.Snapshot {
	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}},
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: true}},
	}
	snap.Hash = engine.ComputeHash(snap)
	return snap
}

func statusIn(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := statusCmd(dir, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func stubStatusEngine(t *testing.T, eng *fakeEngine) {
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

// writeHistory writes publish-shaped history lines directly, so the tests
// exercise the read/parse path — not the writer — for these cases.
func writeHistory(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.HistoryFileName), []byte(content), 0o644))
}

func applyRecordJSON(target, outcome string, ts time.Time) string {
	timestamp := ts.UTC().Format(time.RFC3339Nano)
	return fmt.Sprintf(`{"artifact_hash":null,"published_nonce":null,"target":%s,"outcome":%s,"objects":["users"],"last_attempted_batch":null,"commit_state":"none","timestamp":%q}`, fmt.Sprintf("%q", target), fmt.Sprintf("%q", outcome), timestamp)
}

func publicationRecordJSON(target string, ts time.Time) string {
	timestamp := ts.UTC().Format(time.RFC3339Nano)
	return fmt.Sprintf(`{"artifact_hash":null,"published_nonce":null,"target":%s,"outcome":"published","objects":[],"last_attempted_batch":null,"commit_state":null,"timestamp":%q}`, fmt.Sprintf("%q", target), timestamp)
}

func TestStatusNoDriftExitsZero(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: no drift")
	assert.Contains(t, out, "last apply: none recorded")
}

func TestStatusMissingDeclaredObjectExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	// Empty live database: the declared users table is missing.
	snap := &engine.Snapshot{}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: drift detected")
	assert.Contains(t, out, "missing: table [dbo].[users]")
	assert.Contains(t, out, "last apply: none recorded")
}

func TestStatusChangedDeclaredObjectExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	// Live users table (aligned) but the column type differs.
	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}},
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "id", Type: "bigint", Nullable: true}},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: drift detected")
	assert.Contains(t, out, "changed: table [dbo].[users]")
	assert.Contains(t, out, "id")
}

func TestStatusExtraObjectExitsNonZero(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	// The declared users table is aligned; an un-declared table exists live.
	snap := statusAlignedSnapshot()
	snap.Tables = append(snap.Tables, engine.TableRecord{Schema: "dbo", Name: "legacy"})
	snap.Columns = append(snap.Columns,
		engine.ColumnRecord{Schema: "dbo", Table: "legacy", Name: "id", Type: "int", Nullable: true})
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: drift detected")
	assert.Contains(t, out, "extra: table [dbo].[legacy]")
	// The aligned declared table must not be reported.
	assert.NotContains(t, out, "missing: table [dbo].[users]")
	assert.NotContains(t, out, "changed: table [dbo].[users]")
}

func TestStatusNeverReportsEngineDerivedAsExtra(t *testing.T) {
	dir := t.TempDir()
	// Declares only the default schema — nothing else.
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
`)

	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}},
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "usersHistory"},
			{Schema: "dbo", Name: "usersHistory"},
		},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, errOut)
	// The history table is engine-derived — never reported.
	assert.NotContains(t, out, "usersHistory")
	// The temporal parent is a real, un-declared object — reported.
	assert.Contains(t, out, "extra: table [dbo].[users]")
}

func TestStatusNeverReportsSkippedSynonymAsExtra(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
`)

	// A three-part live synonym matching no declaration — unsupported form.
	snap := &engine.Snapshot{
		Schemas:  []engine.SchemaRecord{{Name: "dbo"}},
		Synonyms: []engine.SynonymRecord{{Schema: "dbo", Name: "LegacySynonym", BaseSchema: "dbo", BaseObject: "Other", TargetForm: "three-part"}},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: no drift")
	assert.NotContains(t, out, "LegacySynonym")
}

func TestStatusBlockedSynonymIsReportedAndNonZero(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
}

synonym "LegacyView" {
  target = "dbo.users"
}
`)

	snap := &engine.Snapshot{
		Schemas:  []engine.SchemaRecord{{Name: "dbo"}},
		Tables:   []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns:  []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: true}},
		Synonyms: []engine.SynonymRecord{{Schema: "audit", Name: "LegacyView", BaseSchema: "dbo", BaseObject: "users", TargetForm: "three-part"}},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "blocked: synonym [audit].[LegacyView]", "the blocker names the live synonym's own schema")
	assert.NotContains(t, out, "extra:", "the blocked synonym is named once, as blocked, never as extra")
	assert.Contains(t, out, "three-part")
}

func TestStatusShowsLastRecordedApply(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	ts := time.Date(2026, 12, 7, 19, 40, 0, 0, time.UTC)
	writeHistory(t, dir, publicationRecordJSON("localhost", ts)+"\n"+applyRecordJSON("localhost", "success", ts.Add(time.Minute))+"\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: success ("+ts.Add(time.Minute).UTC().Format(time.RFC3339Nano)+")")
}

func TestStatusLastApplyIsPerTarget(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	ts := time.Date(2026, 12, 7, 19, 40, 0, 0, time.UTC)
	writeHistory(t, dir, applyRecordJSON("other-target", "failure", ts)+"\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: none recorded")
}

func TestStatusUnavailableHistoryNeverFails(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)
	writeHistory(t, dir, "not json\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: no drift")
	assert.Contains(t, out, "last apply: unavailable")
}

func TestStatusUnreadableHistoryNeverFails(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.Mkdir(histPath, 0o755))

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: unavailable")
}

func TestStatusMissingFileRefusesBeforeConnect(t *testing.T) {
	dir := t.TempDir()

	eng := &fakeEngine{name: "SQL Server", snapshot: &engine.Snapshot{}}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "status")
	assert.Contains(t, errOut, "cannot read")
	assert.Equal(t, 0, eng.calls, "no connection is opened for a missing file")
}

func TestStatusInvalidFileRefusesBeforeConnect(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "this is not hcl\n")

	eng := &fakeEngine{name: "SQL Server", snapshot: &engine.Snapshot{}}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "status")
	assert.Equal(t, 0, eng.calls, "no connection is opened for an invalid file")
}

func TestStatusInvalidDocumentRefusesBeforeConnect(t *testing.T) {
	dir := t.TempDir()
	// Valid HCL, but the default schema is not declared — a validation error.
	writeFile(t, dir, `default_schema = "missing"

schema "dbo" {}
`)

	eng := &fakeEngine{name: "SQL Server", snapshot: &engine.Snapshot{}}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "status")
	assert.Equal(t, 0, eng.calls, "no connection is opened for an invalid document")
}

func TestStatusSnapshotErrorNamesIt(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	eng := &fakeEngine{name: "SQL Server", err: fmt.Errorf("stalled read (schemas): exceeded bound — the read did not return")}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out, "no stale drift is reported on a stalled read")
	assert.Contains(t, errOut, "snapshot:")
	assert.Contains(t, errOut, "stalled read")
	assert.Equal(t, 1, eng.calls)
}

// blockingEngine never returns and ignores the context — a pathologically
// slow adapter. The CLI enforces its own bound: the command must report a
// named stalled read, exit non-zero, and print nothing.
type blockingEngine struct{}

func (blockingEngine) Name() string { return "SQL Server" }

func (blockingEngine) Snapshot(context.Context, string) (*engine.Snapshot, error) {
	select {} // never returns
}

func (blockingEngine) ExecuteBatch(context.Context, string, string) (engine.BatchCommit, error) {
	return engine.BatchConfirmed, nil
}

func (blockingEngine) Compare(*desired.Document, *engine.Snapshot) engine.Comparison {
	return engine.Comparison{}
}

func TestStatusStalledLiveReadReportsNoDrift(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	oldBound := statusReadBound
	statusReadBound = 5 * time.Millisecond
	t.Cleanup(func() { statusReadBound = oldBound })

	old := lookupEngine
	lookupEngine = func(name string) (engine.Engine, error) {
		if name != "SQL Server" {
			return nil, fmt.Errorf("unsupported engine: %s", name)
		}
		return blockingEngine{}, nil
	}
	t.Cleanup(func() { lookupEngine = old })

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out, "no stale drift is reported on a stalled live read")
	assert.Contains(t, errOut, "stalled read")
}

func TestStatusSymlinkedHistoryFileIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)
	// A symlink planted at the history path is refused, never followed.
	require.NoError(t, os.Symlink("dangling-target", filepath.Join(dir, publish.HistoryFileName)))

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code, "an unreadable history never fails the run")
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: unavailable")
}

func TestStatusHistoryWithUnknownOutcomeIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)
	ts := time.Date(2026, 12, 7, 19, 40, 0, 0, time.UTC)
	writeHistory(t, dir, applyRecordJSON("localhost", "bogus", ts)+"\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: unavailable")
}

func TestStatusHistoryWithUnparseableTimestampIsUnavailable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)
	// A record whose timestamp does not parse makes the file damaged.
	writeHistory(t, dir, `{"artifact_hash":null,"published_nonce":null,"target":"localhost","outcome":"success","objects":["users"],"last_attempted_batch":null,"commit_state":"none","timestamp":"not-a-timestamp"}`+"\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: unavailable")
}

func TestStatusBlankHistoryFileIsNoneRecorded(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)
	writeHistory(t, dir, "\n\n\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: none recorded")
}

func TestStatusUsageErrors(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	t.Run("missing target", func(t *testing.T) {
		code, out, errOut := statusIn(t, dir)
		assert.Equal(t, 2, code)
		assert.Contains(t, out, "Usage")
		assert.Contains(t, errOut, "missing target")
	})

	t.Run("extra argument", func(t *testing.T) {
		code, out, errOut := statusIn(t, dir, "localhost", "extra")
		assert.Equal(t, 2, code)
		assert.Contains(t, out, "Usage")
		assert.Contains(t, errOut, "unexpected argument")
	})

	t.Run("flag", func(t *testing.T) {
		code, out, errOut := statusIn(t, dir, "--help")
		assert.Equal(t, 2, code)
		assert.Contains(t, out, "Usage")
		assert.Contains(t, errOut, "unexpected argument")
	})

	t.Run("blank target", func(t *testing.T) {
		code, out, errOut := statusIn(t, dir, " ")
		assert.Equal(t, 2, code)
		assert.Contains(t, out, "Usage")
		assert.Contains(t, errOut, "missing target")
	})
}

func TestStatusCanonicalDispatchNoConnection(t *testing.T) {
	// The Run dispatch is wired end to end; the command must refuse before
	// any connection when the desired file is missing.
	tmp := t.TempDir()
	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(old) })

	eng := &fakeEngine{name: "SQL Server", snapshot: &engine.Snapshot{}}
	stubStatusEngine(t, eng)

	var out, errOut bytes.Buffer
	code := Run([]string{"status", "localhost"}, &out, &errOut)
	assert.Equal(t, 2, code)
	assert.Equal(t, 0, eng.calls)
	assert.Empty(t, out)
}

func TestStatusReportsEveryMissingKind(t *testing.T) {
	cases := []struct {
		name     string
		file     string
		wantLine string
	}{
		{
			"type",
			`default_schema = "dbo"

schema "dbo" {}
type "legacy_usd" {
  base = "money"
}`,
			"missing: type [dbo].[legacy_usd]",
		},
		{
			"sequence",
			`default_schema = "dbo"

schema "dbo" {}
sequence "seq_users" {
  start = 1
  increment = 1
}`,
			"missing: sequence [dbo].[seq_users]",
		},
		{
			"view",
			`default_schema = "dbo"

schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id FROM dbo.users WHERE id > 0
BODY_END
}`,
			"missing: view [dbo].[active_users]",
		},
		{
			"procedure",
			`default_schema = "dbo"

schema "dbo" {}
procedure "sp_do_work" {
  body = <<BODY_END

SELECT 1
BODY_END
}`,
			"missing: procedure [dbo].[sp_do_work]",
		},
		{
			"function",
			`default_schema = "dbo"

schema "dbo" {}
function "fn_status" {
  body = <<BODY_END

RETURNS int
BEGIN RETURN 1 END
BODY_END
}`,
			"missing: function [dbo].[fn_status]",
		},
		{
			"dml trigger",
			`default_schema = "dbo"

schema "dbo" {}
trigger "tr_users_insert" {
  body = <<BODY_END

AFTER INSERT ON dbo.users
AS BEGIN SELECT 1 END
BODY_END
}`,
			"missing: trigger [dbo].[tr_users_insert]",
		},
		{
			"ddl trigger",
			`default_schema = "dbo"

schema "dbo" {}
ddl_trigger "tr_ddl_db" {
  body = <<BODY_END

AFTER CREATE TABLE ON DATABASE
AS BEGIN SELECT 1 END
BODY_END
}`,
			"missing: ddl_trigger [tr_ddl_db]",
		},
		{
			"synonym",
			`default_schema = "dbo"

schema "dbo" {}
table "orgs" {
  column "id" {
    type = "int"
  }
}

synonym "sync_orgs" {
  target = "dbo.orgs"
}`,
			"missing: synonym [dbo].[sync_orgs]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, tc.file)

			snap := &engine.Snapshot{}
			snap.Hash = engine.ComputeHash(snap)
			eng := &fakeEngine{name: "SQL Server", snapshot: snap}
			stubStatusEngine(t, eng)

			code, out, errOut := statusIn(t, dir, "localhost")
			assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
			assert.Contains(t, out, tc.wantLine)
		})
	}
}

func TestStatusReportsEveryExtraKind(t *testing.T) {
	baseFile := `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
}
`
	cases := []struct {
		name     string
		mutate   func(*engine.Snapshot)
		wantLine string
	}{
		{
			"type",
			func(s *engine.Snapshot) {
				s.Types = append(s.Types, engine.TypeRecord{Schema: "dbo", Name: "legacy_usd", Base: "money"})
			},
			"extra: type [dbo].[legacy_usd]",
		},
		{
			"sequence",
			func(s *engine.Snapshot) {
				s.Sequences = append(s.Sequences, engine.SequenceRecord{Schema: "dbo", Name: "seq_users", Start: 1, Increment: 1})
			},
			"extra: sequence [dbo].[seq_users]",
		},
		{
			"view",
			func(s *engine.Snapshot) {
				s.Views = append(s.Views, engine.ViewRecord{Schema: "dbo", Name: "active_users", Body: "SELECT 1"})
			},
			"extra: view [dbo].[active_users]",
		},
		{
			"procedure",
			func(s *engine.Snapshot) {
				s.Routines = append(s.Routines, engine.RoutineRecord{Schema: "dbo", Name: "sp_do_work", Kind: "procedure", Body: "SELECT 1"})
			},
			"extra: procedure [dbo].[sp_do_work]",
		},
		{
			"function",
			func(s *engine.Snapshot) {
				s.Routines = append(s.Routines, engine.RoutineRecord{Schema: "dbo", Name: "fn_status", Kind: "function", Body: "RETURNS int BEGIN RETURN 1 END"})
			},
			"extra: function [dbo].[fn_status]",
		},
		{
			"dml trigger",
			func(s *engine.Snapshot) {
				s.Triggers = append(s.Triggers, engine.TriggerRecord{Schema: "dbo", Name: "tr_users_insert", Kind: "dml", Body: "AFTER INSERT ON dbo.users AS BEGIN SELECT 1 END"})
			},
			"extra: trigger [dbo].[tr_users_insert]",
		},
		{
			"ddl trigger",
			func(s *engine.Snapshot) {
				s.Triggers = append(s.Triggers, engine.TriggerRecord{Name: "tr_ddl_db", Kind: "ddl", Body: "AFTER CREATE TABLE ON DATABASE AS BEGIN SELECT 1 END"})
			},
			"extra: ddl_trigger [tr_ddl_db]",
		},
		{
			"synonym",
			func(s *engine.Snapshot) {
				s.Synonyms = append(s.Synonyms, engine.SynonymRecord{Schema: "dbo", Name: "sync_orgs", BaseSchema: "dbo", BaseObject: "orgs", TargetForm: "two-part"})
			},
			"extra: synonym [dbo].[sync_orgs]",
		},
		{
			"constraint",
			func(s *engine.Snapshot) {
				s.Constraints = append(s.Constraints, engine.ConstraintRecord{Schema: "dbo", Table: "users", Name: "ck_users_id", Kind: "check", Expression: "id > 0", Enabled: true, Columns: []string{"id"}})
			},
			"extra: constraint [dbo].[users].[ck_users_id]",
		},
		{
			"schema",
			func(s *engine.Snapshot) {
				s.Schemas = append(s.Schemas, engine.SchemaRecord{Name: "billing"})
			},
			"extra: schema [billing]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, baseFile)

			snap := statusAlignedSnapshot()
			tc.mutate(snap)
			snap.Hash = engine.ComputeHash(snap)
			eng := &fakeEngine{name: "SQL Server", snapshot: snap}
			stubStatusEngine(t, eng)

			code, out, errOut := statusIn(t, dir, "localhost")
			assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
			assert.Contains(t, out, tc.wantLine)
		})
	}
}

func TestStatusExtraConstraintOnUndeclaredTableIsSkipped(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
`)

	// The users table itself is extra; its constraint must not be reported twice.
	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}},
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "ck_users_id", Kind: "check", Expression: "id > 0", Enabled: true, Columns: []string{"id"}},
		},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "extra: table [dbo].[users]")
	assert.NotContains(t, out, "extra: constraint")
}

func TestStatusReportsEveryChangedKind(t *testing.T) {
	baseFile := `default_schema = "dbo"

schema "dbo" {}
`
	cases := []struct {
		name        string
		declaration string
		mutate      func(*engine.Snapshot)
		wantLine    string
	}{
		{
			"type",
			`type "legacy_usd" {
  base = "decimal(18,2)"
}`,
			func(s *engine.Snapshot) {
				s.Types = append(s.Types, engine.TypeRecord{Schema: "dbo", Name: "legacy_usd", Base: "money"})
			},
			"changed: type [dbo].[legacy_usd]",
		},
		{
			"sequence",
			`sequence "seq_users" {
  start = 1
  increment = 1
  minimum = 0
  maximum = 9999
}`,
			func(s *engine.Snapshot) {
				s.Sequences = append(s.Sequences, engine.SequenceRecord{Schema: "dbo", Name: "seq_users", Start: 5, Increment: 1, Min: 0, Max: 9999})
			},
			"changed: sequence [dbo].[seq_users]",
		},
		{
			"view",
			`view "active_users" {
  body = <<BODY_END

SELECT 1
BODY_END
}`,
			func(s *engine.Snapshot) {
				s.Views = append(s.Views, engine.ViewRecord{Schema: "dbo", Name: "active_users", Body: "SELECT 2"})
			},
			"changed: view [dbo].[active_users]",
		},
		{
			"procedure",
			`procedure "sp_do_work" {
  body = <<BODY_END

SELECT 1
BODY_END
}`,
			func(s *engine.Snapshot) {
				s.Routines = append(s.Routines, engine.RoutineRecord{Schema: "dbo", Name: "sp_do_work", Kind: "procedure", Body: "SELECT 2"})
			},
			"changed: procedure [dbo].[sp_do_work]",
		},
		{
			"function",
			`function "fn_status" {
  body = <<BODY_END

RETURNS int
BEGIN RETURN 1 END
BODY_END
}`,
			func(s *engine.Snapshot) {
				s.Routines = append(s.Routines, engine.RoutineRecord{Schema: "dbo", Name: "fn_status", Kind: "function", Body: "RETURNS int BEGIN RETURN 2 END"})
			},
			"changed: function [dbo].[fn_status]",
		},
		{
			"dml trigger",
			`trigger "tr_users_insert" {
  body = <<BODY_END

AFTER INSERT ON dbo.users
AS BEGIN SELECT 1 END
BODY_END
}`,
			func(s *engine.Snapshot) {
				s.Triggers = append(s.Triggers, engine.TriggerRecord{Schema: "dbo", Name: "tr_users_insert", Kind: "dml", Body: "AFTER INSERT ON dbo.users AS BEGIN SELECT 2 END"})
			},
			"changed: trigger [dbo].[tr_users_insert]",
		},
		{
			"ddl trigger",
			`ddl_trigger "tr_ddl_db" {
  body = <<BODY_END

AFTER CREATE TABLE ON DATABASE
AS BEGIN SELECT 1 END
BODY_END
}`,
			func(s *engine.Snapshot) {
				s.Triggers = append(s.Triggers, engine.TriggerRecord{Name: "tr_ddl_db", Kind: "ddl", Body: "AFTER CREATE TABLE ON DATABASE AS BEGIN SELECT 2 END"})
			},
			"changed: ddl_trigger [tr_ddl_db]",
		},
		{
			"synonym",
			`table "orgs" {
  column "id" {
    type = "int"
  }
}

synonym "sync_orgs" {
  target = "dbo.orgs"
}`,
			func(s *engine.Snapshot) {
				s.Tables = append(s.Tables, engine.TableRecord{Schema: "dbo", Name: "orgs"})
				s.Columns = append(s.Columns, engine.ColumnRecord{Schema: "dbo", Table: "orgs", Name: "id", Type: "int", Nullable: true})
				s.Synonyms = append(s.Synonyms, engine.SynonymRecord{Schema: "dbo", Name: "sync_orgs", BaseSchema: "dbo", BaseObject: "customers", TargetForm: "two-part"})
			},
			"changed: synonym [dbo].[sync_orgs]",
		},
		{
			"constraint",
			`table "users" {
  column "id" {
    type = "int"
  }
  constraint "ck_users_id" {
    kind = "check"
    expression = "id > 0"
  }
}`,
			func(s *engine.Snapshot) {
				s.Tables = append(s.Tables, engine.TableRecord{Schema: "dbo", Name: "users"})
				s.Columns = append(s.Columns, engine.ColumnRecord{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: true})
				s.Constraints = append(s.Constraints, engine.ConstraintRecord{Schema: "dbo", Table: "users", Name: "ck_users_id", Kind: "check", Expression: "id > 5", Enabled: true, Columns: []string{"id"}})
			},
			"changed: constraint [dbo].[users].[ck_users_id]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, baseFile+"\n"+tc.declaration+"\n")

			snap := &engine.Snapshot{
				Schemas: []engine.SchemaRecord{{Name: "dbo"}},
			}
			tc.mutate(snap)
			snap.Hash = engine.ComputeHash(snap)
			eng := &fakeEngine{name: "SQL Server", snapshot: snap}
			stubStatusEngine(t, eng)

			code, out, errOut := statusIn(t, dir, "localhost")
			assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
			assert.Contains(t, out, tc.wantLine)
		})
	}
}

func TestStatusSkippedEmptyNameRows(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
`)

	// Garbage live rows carry no identity — they are never reported and
	// never crash the run.
	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}, {Name: ""}},
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: ""}},
		Types:   []engine.TypeRecord{{Schema: "dbo", Name: ""}},
		Views:   []engine.ViewRecord{{Schema: "dbo", Name: ""}},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "", Kind: "procedure", Body: "SELECT 1"},
		},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "", Name: "ck_empty", Kind: "check", Expression: "1=1", Enabled: true},
		},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: no drift")
}

func TestStatusMissingTriggerInOtherSchema(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
trigger "tr_users_insert" {
  body = <<BODY_END

AFTER INSERT ON dbo.users
AS BEGIN SELECT 1 END
BODY_END
}`)

	// A live DML trigger with the same name in another schema is a different
	// object, never the declared counterpart.
	snap := &engine.Snapshot{
		Schemas:  []engine.SchemaRecord{{Name: "dbo"}},
		Triggers: []engine.TriggerRecord{{Schema: "staging", Name: "tr_users_insert", Kind: "dml", Body: "AFTER INSERT ON staging.users AS BEGIN SELECT 1 END"}},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "missing: trigger [dbo].[tr_users_insert]")
	// The staging-schema live trigger is extra — not the declared object.
	assert.Contains(t, out, "extra: trigger [staging].[tr_users_insert]")
}

func TestStatusLookupFailureReportsIt(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	old := lookupEngine
	lookupEngine = func(name string) (engine.Engine, error) {
		return nil, fmt.Errorf("unsupported engine: %s", name)
	}
	t.Cleanup(func() { lookupEngine = old })

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "status")
	assert.Contains(t, errOut, "unsupported engine")
}

func TestStatusDeclaredTriggerWithSameLiveNameOfWrongKind(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
trigger "tr_users_insert" {
  body = <<BODY_END

AFTER INSERT ON dbo.users
AS BEGIN SELECT 1 END
BODY_END
}`)

	// Live DDL trigger with the same name — a different object, never the
	// declared counterpart.
	snap := &engine.Snapshot{
		Schemas:  []engine.SchemaRecord{{Name: "dbo"}},
		Triggers: []engine.TriggerRecord{{Name: "tr_users_insert", Kind: "ddl", Body: "AFTER CREATE TABLE ON DATABASE AS BEGIN SELECT 1 END"}},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "missing: trigger [dbo].[tr_users_insert]")
	assert.Contains(t, out, "extra: ddl_trigger [tr_users_insert]")
}

func TestStatusReportsExtraIndexOnDeclaredTable(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	snap := statusAlignedSnapshot()
	snap.Indexes = append(snap.Indexes, engine.IndexRecord{Schema: "dbo", Table: "users", Name: "ix_users_id", Kind: "nonclustered", Keys: []string{"id"}})
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "extra: index [dbo].[users].[ix_users_id]")
}

func TestStatusExtraSynonymInOtherSchemaIsReported(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
table "orgs" {
  column "id" {
    type = "int"
  }
}

synonym "sync_orgs" {
  target = "dbo.orgs"
}`)

	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}},
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "orgs"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "orgs", Name: "id", Type: "int", Nullable: true}},
		Synonyms: []engine.SynonymRecord{
			{Schema: "staging", Name: "sync_orgs", BaseSchema: "dbo", BaseObject: "orgs", TargetForm: "two-part"},
		},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	// The declared synonym is missing live — the staging one is a different object.
	assert.Contains(t, out, "missing: synonym [dbo].[sync_orgs]")
	assert.Contains(t, out, "extra: synonym [staging].[sync_orgs]")
}

func TestStatusPublishedOnlyHistoryShowsNoneRecorded(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	ts := time.Date(2026, 12, 7, 19, 40, 0, 0, time.UTC)
	writeHistory(t, dir, publicationRecordJSON("localhost", ts)+"\n")

	snap := statusAlignedSnapshot()
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "last apply: none recorded")
}

func TestStatusDeclaredIndexMatchedByLiveIndexIsNotExtra(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
  index "ix_users_id" {
    columns = ["id"]
  }
}`)

	snap := statusAlignedSnapshot()
	snap.Indexes = append(snap.Indexes, engine.IndexRecord{Schema: "dbo", Table: "users", Name: "ix_users_id", Kind: "nonclustered", Keys: []string{"id"}})
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 0, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "status: no drift")
	assert.NotContains(t, out, "extra:")
}

func TestStatusReportsExtraIndexOnDeclaredView(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT 1
BODY_END
}`)

	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}},
		Views:   []engine.ViewRecord{{Schema: "dbo", Name: "active_users", Body: "SELECT 1"}},
		Indexes: []engine.IndexRecord{{Schema: "dbo", Table: "active_users", Name: "ix_active_users", Kind: "nonclustered", Keys: []string{"id"}}},
	}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Empty(t, errOut)
	assert.Contains(t, out, "extra: index [dbo].[active_users].[ix_active_users]")
}

func TestStatusNamesakeInOtherSchemaIsNotConfused(t *testing.T) {
	// dbo.events matches its declaration; audit.events drifts in one
	// column type. Status names audit.events and never dbo.events: the
	// qualified identity keeps the same-name objects apart.
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
schema "audit" {}

table "events" {
  schema = "dbo"
  column "id" {
    type = "int"
  }
}

table "events" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
`)
	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}, {Name: "audit"}},
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "events"},
			{Schema: "audit", Name: "events"},
		},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "id", Type: "int", Nullable: true},
			{Schema: "audit", Table: "events", Name: "id", Type: "varchar(10)", Nullable: true},
		},
	}

	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Contains(t, out, "[audit].[events]")
	assert.NotContains(t, out, "[dbo].[events]")
	assert.NotContains(t, out, "extra:", "a declared object in another schema is never extra, drifted or not")
	assert.Empty(t, errOut)
}

func TestStatusThirdSchemaExtraIsReported(t *testing.T) {
	// The file declares only dbo.users; a live table in a third schema the
	// file never mentions is extra under its qualified identity.
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	snap := statusAlignedSnapshot()
	snap.Schemas = append(snap.Schemas,
		engine.SchemaRecord{Name: "audit"},
		engine.SchemaRecord{Name: "reporting"},
	)
	snap.Tables = append(snap.Tables, engine.TableRecord{Schema: "reporting", Name: "events"})
	snap.Columns = append(snap.Columns, engine.ColumnRecord{Schema: "reporting", Table: "events", Name: "id", Type: "int", Nullable: true})

	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Contains(t, out, "extra: table [reporting].[events]")
	assert.Contains(t, out, "extra: schema [audit]", "every undeclared live schema is extra, even an empty one")
}

func TestStatusMissingQualifiedObjectNotSatisfiedByNamesake(t *testing.T) {
	// audit.events is declared and missing live; dbo.events exists but
	// never satisfies it: the missing fact carries the qualified identity.
	dir := t.TempDir()
	writeFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
schema "audit" {}

table "events" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
`)
	snap := &engine.Snapshot{
		Schemas: []engine.SchemaRecord{{Name: "dbo"}, {Name: "audit"}},
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "events", Name: "id", Type: "int", Nullable: true}},
	}

	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code, "unexpected output: %s\n%s", out, errOut)
	assert.Contains(t, out, "missing: table [audit].[events]")
	assert.NotContains(t, out, "missing: table [dbo].[events]")
	assert.Contains(t, out, "extra: table [dbo].[events]", "the undeclared namesake live object is extra under its qualified identity")
}

func TestStatusProtectedDefinitionNamesObject(t *testing.T) {
	// A definition the login cannot read aborts the snapshot read: status
	// names the qualified object and never claims no drift.
	dir := t.TempDir()
	writeFile(t, dir, statusValidFile)

	eng := &fakeEngine{name: "SQL Server", err: fmt.Errorf("view [audit].[v_events]: definition not readable — the object is encrypted or the login lacks metadata visibility")}
	stubStatusEngine(t, eng)

	code, out, errOut := statusIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Empty(t, out, "no drift is reported when the read cannot complete")
	assert.Contains(t, errOut, "snapshot:")
	assert.Contains(t, errOut, "[audit].[v_events]")
}

func TestStatusExtraMatchingSkipsNilAndEmptyNameRows(t *testing.T) {
	// Nil and empty-name declaration rows and live records are skipped,
	// never reported: an empty identity is not an object.
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables:        []*desired.Table{nil, {Name: "  "}, {Name: "users"}, {Schema: "audit", Name: "events", Indexes: []*desired.Index{nil, {Name: "ix_e"}}, Constraints: []*desired.Constraint{nil, {Name: "ck_e"}}}},
		Types:         []*desired.Type{nil, {Name: ""}, {Schema: "audit", Name: "eid"}},
		Sequences:     []*desired.Sequence{nil, {Name: ""}, {Schema: "audit", Name: "seq"}},
		Synonyms:      []*desired.Synonym{nil, {Name: ""}, {Schema: "audit", Name: "syn"}},
		Views:         []*desired.View{nil, {Name: ""}, {Schema: "audit", Name: "v"}},
		Procedures:    []*desired.Procedure{nil, {Name: ""}, {Schema: "audit", Name: "p"}},
		Functions:     []*desired.Function{nil, {Name: ""}, {Schema: "audit", Name: "f"}},
		Triggers:      []*desired.Trigger{nil, {Name: ""}, {Schema: "audit", Name: "tr"}},
		DDLTriggers:   []*desired.Trigger{nil, {Name: ""}, {Name: "dt"}},
	}
	snap := &engine.Snapshot{
		Tables:    []engine.TableRecord{{Schema: "dbo", Name: ""}},
		Types:     []engine.TypeRecord{{Schema: "dbo", Name: ""}},
		Sequences: []engine.SequenceRecord{{Schema: "dbo", Name: ""}},
		Synonyms:  []engine.SynonymRecord{{Schema: "dbo", Name: ""}},
		Views:     []engine.ViewRecord{{Schema: "dbo", Name: ""}},
		Routines:  []engine.RoutineRecord{{Schema: "dbo", Name: ""}},
		Triggers:  []engine.TriggerRecord{{Schema: "dbo", Name: ""}},
		Indexes: []engine.IndexRecord{
			{Schema: "dbo", Table: "events", Name: ""},
			{Schema: "audit", Table: "events", Name: "ix_e"},
			{Schema: "audit", Table: "events", Name: "ix_x"},
			{Schema: "audit", Table: "ghost", Name: "ix_g"},
		},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "events", Name: ""},
			{Schema: "audit", Table: "events", Name: "ck_e"},
			{Schema: "audit", Table: "events", Name: "ck_x"},
			{Schema: "dbo", Table: "ghost", Name: "c_g"},
		},
	}

	extra := extraObjects(doc, snap, "dbo", sqlserver.SynonymResult{})
	objects := make([]string, 0, len(extra))
	for _, line := range extra {
		objects = append(objects, line.object)
	}
	assert.Equal(t, []string{
		"index [audit].[events].[ix_x]",
		"constraint [audit].[events].[ck_x]",
	}, objects)
}
