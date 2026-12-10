//go:build integration

package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	_ "github.com/microsoft/go-mssqldb"
	"github.com/microsoft/go-mssqldb/msdsn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
	"strata/internal/publish"
)

// TestLiveCrossSchemaPlan proves the plan and apply path against a live SQL
// Server through the registered engine: same-named tables in two schemas
// keep qualified identities, a cross-schema dependent of a changed parent is
// torn down and restored exactly once per plan, and the artifact keeps its
// published JSON shape.
//
// It requires STRATA_MSSQL_DSN. The test creates its own dedicated database
// and drops it on cleanup.
func TestLiveCrossSchemaPlan(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live cross-schema test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live cross-schema test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_crossschema_%d", os.Getpid())
	require.NoError(t, createCrossSchemaDatabase(t, baseDSN, dbName))
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		db, err := sql.Open("sqlserver", baseDSN)
		if err != nil {
			t.Errorf("cleanup: open connection: %v", err)
			return
		}
		defer db.Close()
		if _, err := db.ExecContext(dropCtx, fmt.Sprintf("IF DB_ID('%s') IS NOT NULL DROP DATABASE [%s];", dbName, dbName)); err != nil {
			t.Errorf("cleanup: drop dedicated database %s: %v", dbName, err)
		}
	})

	saCfg := baseCfg
	saCfg.Database = dbName
	t.Setenv("STRATA_MSSQL_DSN", saCfg.URL().String())

	target := "strata-crossschema"
	dir := t.TempDir()

	// Schemas are operator-created: the planner validates declarations and
	// creates objects, never schemas. audit exists before the plan runs.
	require.NoError(t, execCrossSchemaSQL(t, saCfg.URL().String(), "CREATE SCHEMA audit;"))

	writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
schema "audit" {}

table "events" {
  schema = "dbo"
  column "id" {
    type = "int"
  }
  column "note" {
    type = "nvarchar"
    length = 20
  }
}

table "events" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}

view "v_audit_events" {
  schema = "audit"
  body = <<BODY_END

SELECT id FROM dbo.events
BODY_END
}
`)

	// Plan 1: nothing is live yet. Every step carries a qualified identity
	// and no teardown or restore — there are no dependents to preserve.
	var out, errOut bytes.Buffer
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	art := readCrossSchemaArtifact(t, dir)
	assert.Equal(t, "SQL Server", art.Engine)
	assert.Equal(t, target, art.Target)
	objects := crossSchemaStepObjects(art)
	assert.Contains(t, objects, "dbo.events")
	assert.Contains(t, objects, "audit.events")
	assert.Contains(t, objects, "audit.v_audit_events")
	for _, s := range art.Steps {
		assert.NotContains(t, []string{"teardown", "restore"}, s.Phase,
			"an all-create plan has no dependents to tear down or restore")
	}

	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())

	snap := crossSchemaSnapshot(t, target)
	assert.True(t, hasTable(snap, "dbo", "events"))
	assert.True(t, hasTable(snap, "audit", "events"))
	assert.True(t, hasView(snap, "audit", "v_audit_events"))

	// Plan 2: the parent dbo.events drops its note column. The audit view
	// reads dbo.events, so it is a dependent: exactly one teardown and one
	// restore, once per plan — and the audit namesake table is untouched.
	writeCrossSchemaFile(t, dir, `default_schema = "dbo"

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

view "v_audit_events" {
  schema = "audit"
  body = <<BODY_END

SELECT id FROM dbo.events
BODY_END
}
`)

	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	art2 := readCrossSchemaArtifact(t, dir)
	var teardowns, restores []publish.Step
	for _, s := range art2.Steps {
		switch s.Phase {
		case "teardown":
			teardowns = append(teardowns, s)
		case "restore":
			restores = append(restores, s)
		}
	}
	require.Len(t, teardowns, 1, "the dependent is torn down exactly once per plan")
	require.Len(t, restores, 1, "the dependent is restored exactly once per plan")
	assert.Equal(t, "audit.v_audit_events", restores[0].Object)
	assert.Equal(t, "view", restores[0].Kind)
	assert.Contains(t, crossSchemaStepObjects(art2), "dbo.events",
		"the parent drop-column delta stays a primary step under its qualified identity")
	for _, s := range art2.Steps {
		if s.Kind == "table" {
			assert.Equal(t, "dbo", strings.SplitN(s.Object, ".", 2)[0],
				"the audit namesake must not appear in the plan")
		}
	}

	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())

	snap2 := crossSchemaSnapshot(t, target)
	assert.True(t, hasTable(snap2, "dbo", "events"))
	assert.True(t, hasTable(snap2, "audit", "events"))
	assert.True(t, hasView(snap2, "audit", "v_audit_events"), "the dependent survives the once-per-plan restore")
	assert.False(t, hasColumn(snap2, "dbo", "events", "note"), "the dropped column is gone from the parent")
}

func writeCrossSchemaFile(t *testing.T, dir, content string) {
	t.Helper()
	require.NoError(t, os.WriteFile(dir+"/strata.hcl", []byte(content), 0o644))
}

func createCrossSchemaDatabase(t *testing.T, baseDSN, dbName string) error {
	t.Helper()
	db, err := sql.Open("sqlserver", baseDSN)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err = db.ExecContext(ctx, fmt.Sprintf("IF DB_ID('%s') IS NOT NULL DROP DATABASE [%s]; CREATE DATABASE [%s];", dbName, dbName, dbName))
	return err
}

func readCrossSchemaArtifact(t *testing.T, dir string) *publish.Artifact {
	t.Helper()
	b, err := os.ReadFile(dir + "/" + publish.ArtifactFileName)
	require.NoError(t, err)
	var art publish.Artifact
	require.NoError(t, json.Unmarshal(b, &art))
	return &art
}

func crossSchemaStepObjects(art *publish.Artifact) []string {
	out := make([]string, 0, len(art.Steps))
	for _, s := range art.Steps {
		out = append(out, s.Object)
	}
	return out
}

func crossSchemaSnapshot(t *testing.T, target string) *engine.Snapshot {
	t.Helper()
	eng, err := lookupEngine("SQL Server")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	snap, err := eng.Snapshot(ctx, target)
	require.NoError(t, err)
	return snap
}

func hasTable(snap *engine.Snapshot, schema, name string) bool {
	for _, tbl := range snap.Tables {
		if tbl.Schema == schema && tbl.Name == name {
			return true
		}
	}
	return false
}

func hasView(snap *engine.Snapshot, schema, name string) bool {
	for _, v := range snap.Views {
		if v.Schema == schema && v.Name == name {
			return true
		}
	}
	return false
}

func hasColumn(snap *engine.Snapshot, schema, table, column string) bool {
	for _, c := range snap.Columns {
		if c.Schema == schema && c.Table == table && c.Name == column {
			return true
		}
	}
	return false
}

func execCrossSchemaSQL(t *testing.T, dsn, stmt string) error {
	t.Helper()
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_, err = db.ExecContext(ctx, stmt)
	return err
}

func TestLiveCrossSchemaStatus(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live cross-schema test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live cross-schema test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_crossstatus_%d", os.Getpid())
	require.NoError(t, createCrossSchemaDatabase(t, baseDSN, dbName))
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		db, err := sql.Open("sqlserver", baseDSN)
		if err != nil {
			t.Errorf("cleanup: open connection: %v", err)
			return
		}
		defer db.Close()
		if _, err := db.ExecContext(dropCtx, fmt.Sprintf("IF DB_ID('%s') IS NOT NULL DROP DATABASE [%s];", dbName, dbName)); err != nil {
			t.Errorf("cleanup: drop dedicated database %s: %v", dbName, err)
		}
	})

	saCfg := baseCfg
	saCfg.Database = dbName
	t.Setenv("STRATA_MSSQL_DSN", saCfg.URL().String())

	target := "strata-crossstatus"
	dir := t.TempDir()

	require.NoError(t, execCrossSchemaSQL(t, saCfg.URL().String(), "CREATE SCHEMA audit;"))
	writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
schema "audit" {}

table "events" {
  schema = "dbo"
  column "id" {
    type = "int"
  }
  column "note" {
    type = "nvarchar"
    length = 20
  }
}

table "events" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
`)

	var out, errOut bytes.Buffer
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())

	// Aligned across both schemas: no drift, exit 0.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, statusCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	assert.NotContains(t, out.String(), "extra:", "a live database with exactly the declared objects reports no extras")
	assert.Contains(t, out.String(), "last apply: success", "the aligned status shows the recorded apply outcome")

	// Drift confined to audit.events: status names the qualified object and
	// never its dbo namesake.
	require.NoError(t, execCrossSchemaSQL(t, saCfg.URL().String(), "ALTER TABLE [audit].[events] ADD note nvarchar(20) NULL;"))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 2, statusCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	assert.Contains(t, out.String(), "[audit].[events]")
	assert.NotContains(t, out.String(), "[dbo].[events]")

	// Restored: the rerun reads fresh metadata and reports alignment again —
	// status never reuses a stale report.
	require.NoError(t, execCrossSchemaSQL(t, saCfg.URL().String(), "ALTER TABLE [audit].[events] DROP COLUMN note;"))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, statusCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
}

func TestLiveFidelityPreflight(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live preflight test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live preflight test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_preflight_%d", os.Getpid())
	require.NoError(t, createCrossSchemaDatabase(t, baseDSN, dbName))
	t.Cleanup(func() {
		dropCtx, dropCancel := context.WithTimeout(context.Background(), time.Minute)
		defer dropCancel()
		db, err := sql.Open("sqlserver", baseDSN)
		if err != nil {
			t.Errorf("cleanup: open connection: %v", err)
			return
		}
		defer db.Close()
		if _, err := db.ExecContext(dropCtx, fmt.Sprintf("IF DB_ID('%s') IS NOT NULL DROP DATABASE [%s];", dbName, dbName)); err != nil {
			t.Errorf("cleanup: drop dedicated database %s: %v", dbName, err)
		}
	})

	saCfg := baseCfg
	saCfg.Database = dbName
	t.Setenv("STRATA_MSSQL_DSN", saCfg.URL().String())

	target := "strata-preflight"
	dir := t.TempDir()

	writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

table "events" {
  column "id" {
    type = "int"
  }
  column "active" {
    type = "bit"
  }
  index "ix_events_active" {
    columns = ["active"]
    filter = "[active] = 1"
  }
}
`)

	var out, errOut bytes.Buffer
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())

	// The filtered index's predicate moves live before any apply: the
	// preflight hash lock refuses the old artifact before any batch runs.
	require.NoError(t, execCrossSchemaSQL(t, saCfg.URL().String(),
		"CREATE TABLE [dbo].[events] ([id] int, [active] bit);\nCREATE INDEX [ix_events_active] ON [dbo].[events] ([active]) WHERE [active] = 1 AND [id] > 5;"))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 2, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())
	assert.Contains(t, errOut.String(), "snapshot hash mismatch")

	// The refusal does not consume the artifact: a rerun still refuses on
	// the hash lock, never "consumed artifact".
	out.Reset()
	errOut.Reset()
	require.Equal(t, 2, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())
	assert.Contains(t, errOut.String(), "snapshot hash mismatch")
	assert.NotContains(t, errOut.String(), "consumed artifact")

	// Re-planning against the changed baseline publishes a fresh artifact
	// whose apply aligns the filter; the next cycle is an empty plan.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())
	assert.Contains(t, out.String(), "empty plan", "the aligned database leaves no drift for a fresh plan")
}
