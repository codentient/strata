//go:build integration

// End-to-end fidelity evidence for tasks 5.1 and 5.2: one dedicated SQL
// Server database per test, driven through the real CLI commands (plan,
// validate, apply, status) against live metadata.
package cli

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
	"strata/internal/publish"

	_ "github.com/microsoft/go-mssqldb"
	msdsn "github.com/microsoft/go-mssqldb/msdsn"
)

// fidelityDB creates a dedicated database for a fidelity test, points the
// engine DSN at it, and registers the drop cleanup.
func fidelityDB(t *testing.T) (baseCfg msdsn.Config, saDSN, dbName string) {
	t.Helper()
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live fidelity test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	var err error
	baseCfg, err = msdsn.Parse(baseDSN)
	require.NoError(t, err, "live fidelity test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName = fmt.Sprintf("strata_fidelity_%d", os.Getpid())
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
	return baseCfg, saCfg.URL().String(), dbName
}

func TestLiveFidelityWorkflow(t *testing.T) {
	_, saDSN, _ := fidelityDB(t)
	target := "strata-fidelity-workflow"
	dir := t.TempDir()

	// A two-schema file: dbo.events with a filtered index, audit.events
	// with a view over the dbo table.
	writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}
schema "audit" {}

table "events" {
  schema = "dbo"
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

	// The engine creates objects, never schemas: audit exists before the
	// plan runs.
	require.NoError(t, execCrossSchemaSQL(t, saDSN, "CREATE SCHEMA audit;"))

	// Validate the two-schema file before any connection or artifact.
	var out, errOut bytes.Buffer
	require.Equal(t, 0, validateCmd(dir, &out, &errOut), out.String()+errOut.String())

	// Plan and apply the all-create plan.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	art := readCrossSchemaArtifact(t, dir)
	objects := crossSchemaStepObjects(art)
	assert.Contains(t, objects, "dbo.events")
	assert.Contains(t, objects, "audit.events")
	assert.Contains(t, objects, "audit.v_audit_events")

	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())

	// The aligned plan is empty: publish and approve it.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	emptyArt := readCrossSchemaArtifact(t, dir)
	assert.Empty(t, emptyArt.Steps, "an aligned database leaves an empty plan")
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())
	assert.Contains(t, out.String(), "empty plan")

	// Change the explicit filter live, inspect the exact artifact, apply.
	require.NoError(t, execCrossSchemaSQL(t, saDSN,
		"DROP INDEX [ix_events_active] ON [dbo].[events];\nCREATE INDEX [ix_events_active] ON [dbo].[events] ([active]) WHERE [active] = 1 AND [id] > 5;"))
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	driftArt := readCrossSchemaArtifact(t, dir)
	require.NotEmpty(t, driftArt.Steps)
	filterStep := false
	for _, s := range driftArt.Steps {
		// Index drift rides its parent table's delta; the reason names
		// the index.
		if strings.Contains(s.Reason, "ix_events_active") {
			filterStep = true
		}
	}
	assert.True(t, filterStep, "the drifted filter is named in the artifact")
	// The exact artifact carries the declared filter and not the live one.
	assert.Contains(t, driftArt.Payload, "WHERE [active] = 1")
	assert.NotContains(t, driftArt.Payload, "[id] > 5")

	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())

	// Status is clean and the stored definitions survived.
	out.Reset()
	errOut.Reset()
	require.Equal(t, 0, statusCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())

	snap := crossSchemaSnapshot(t, target)
	viewBody := ""
	for _, v := range snap.Views {
		if v.Schema == "audit" && v.Name == "v_audit_events" {
			viewBody = v.Body
		}
	}
	assert.Contains(t, viewBody, "SELECT id FROM dbo.events", "the stored view body survived")
	filterFound := false
	for _, ix := range snap.Indexes {
		if ix.Schema == "dbo" && ix.Table == "events" && ix.Name == "ix_events_active" {
			filterFound = true
			assert.Contains(t, ix.FilterExpression, "[active]", "the stored index carries its filter")
		}
	}
	assert.True(t, filterFound, "the filtered index survived")
}

func TestLiveFidelityRefusals(t *testing.T) {
	_, saDSN, _ := fidelityDB(t)
	target := "strata-fidelity-refusals"
	dir := t.TempDir()

	writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

table "orders" {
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

	artifactPath := filepath.Join(dir, publish.ArtifactFileName)
	histPath := filepath.Join(dir, publish.HistoryFileName)

	// snapOrNil reads the live snapshot, returning nil when the metadata
	// is not readable — the refusal under test may itself be the
	// unreadable metadata.
	snapOrNil := func() *engine.Snapshot {
		eng, err := lookupEngine("SQL Server")
		if err != nil {
			return nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		snap, err := eng.Snapshot(ctx, target)
		if err != nil {
			return nil
		}
		return snap
	}

	// refusePlan runs planCmd against the current file and asserts the
	// refusal contract: exit 2, the named message, prior artifact and
	// publication history byte-identical, and no database change.
	refusePlan := func(t *testing.T, want string) {
		t.Helper()
		before := snapOrNil()
		// The prior artifact and history are whatever the last published
		// plan left behind: a refusal must leave both byte-identical.
		artifactBefore, aErr := os.ReadFile(artifactPath)
		require.NoError(t, aErr)
		historyBefore, hErr := os.ReadFile(histPath)
		require.NoError(t, hErr)
		out.Reset()
		errOut.Reset()
		code := planCmd(dir, []string{target}, &out, &errOut)
		assert.Equal(t, 2, code, "unexpected output: %s\n%s", out.String(), errOut.String())
		assert.Contains(t, errOut.String(), want)
		after := snapOrNil()
		if (before == nil) != (after == nil) {
			t.Fatalf("snapshot readability changed across the refused plan: before readable=%v after readable=%v", before != nil, after != nil)
		}
		if before != nil {
			assert.Equal(t, before.Hash, after.Hash, "a refused plan changes nothing")
		}
		artifactAfter, aErrAfter := os.ReadFile(artifactPath)
		require.NoError(t, aErrAfter)
		assert.Equal(t, string(artifactBefore), string(artifactAfter), "the prior artifact is unchanged")
		historyAfter, hErrAfter := os.ReadFile(histPath)
		require.NoError(t, hErrAfter)
		assert.Equal(t, string(historyBefore), string(historyAfter), "a refused plan appends nothing to the publication history")
	}

	t.Run("hidden metadata is refused by name", func(t *testing.T) {
		require.NoError(t, execCrossSchemaSQL(t, saDSN,
			"CREATE PROCEDURE dbo.z_encrypted WITH ENCRYPTION AS BEGIN SELECT 2; END;"))
		refusePlan(t, "z_encrypted")
		require.NoError(t, execCrossSchemaSQL(t, saDSN, "DROP PROCEDURE dbo.z_encrypted;"))

		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	})

	t.Run("wrong-scope trigger header is refused", func(t *testing.T) {
		// The refusal is on the DECLARED header: a DDL trigger whose body
		// opens ON ALL SERVER is not database-scoped.
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

ddl_trigger "trg_server_scope" {
  body = <<BODY_END

CREATE TRIGGER trg_server_scope ON ALL SERVER FOR CREATE_TABLE AS SELECT 1
BODY_END
}
`)
		refusePlan(t, "header scope ON ALL SERVER is not database-scoped")
		// Resolved: the header names the database scope — a fresh plan
		// succeeds.
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

ddl_trigger "trg_ddl_ok" {
  body = <<BODY_END

CREATE TRIGGER trg_ddl_ok ON DATABASE FOR CREATE_TABLE AS SELECT 1
BODY_END
}
`)
		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
	})

	t.Run("issued sequence type change is refused", func(t *testing.T) {
		require.NoError(t, execCrossSchemaSQL(t, saDSN,
			"CREATE SEQUENCE dbo.seq_orders AS int START WITH 1 INCREMENT BY 1 MINVALUE 0 MAXVALUE 100;\nCREATE TABLE dbo.seq_orders_tab (id int NOT NULL DEFAULT NEXT VALUE FOR dbo.seq_orders PRIMARY KEY);"))
		require.NoError(t, execCrossSchemaSQL(t, saDSN, "INSERT INTO dbo.seq_orders_tab DEFAULT VALUES;"))
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

sequence "seq_orders" {
  data_type = "bigint"
  start = 1
  increment = 1
  minimum = 0
  maximum = 100
}
`)
		refusePlan(t, "last issued value")
		// Resolved: the file matches the live type — a fresh plan succeeds.
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

sequence "seq_orders" {
  data_type = "int"
  start = 1
  increment = 1
  minimum = 0
  maximum = 100
}
`)
		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
		require.NoError(t, execCrossSchemaSQL(t, saDSN, "DROP TABLE dbo.seq_orders_tab; DROP SEQUENCE dbo.seq_orders;"))
	})

	t.Run("omitted unpreserved live fact is refused", func(t *testing.T) {
		execWithSessionSetting(t, saDSN, "SET ANSI_NULLS OFF",
			"CREATE PROCEDURE dbo.usp_legacy AS BEGIN SELECT 1; END")
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

procedure "usp_legacy" {
  body = <<BODY_END

CREATE PROCEDURE dbo.usp_legacy AS BEGIN SELECT 99; END
BODY_END
}
`)
		refusePlan(t, "captured session settings the plan cannot preserve")
		// Resolved: the file matches the live body — the aligned routine
		// is never rebuilt, so nothing refuses.
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

procedure "usp_legacy" {
  body = <<BODY_END

CREATE PROCEDURE dbo.usp_legacy AS BEGIN SELECT 1; END
BODY_END
}
`)
		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
		// The unpreserved fact is still live and untouched: the resolved
		// rerun avoids rebuilding the routine, it does not repair the fact.
		settingsFound := false
		for _, r := range crossSchemaSnapshot(t, target).Routines {
			if r.Name == "usp_legacy" {
				for _, s := range r.Settings {
					if s == "ANSI_NULLS OFF" {
						settingsFound = true
					}
				}
			}
		}
		assert.True(t, settingsFound, "the captured ANSI_NULLS OFF fact survived the resolved rerun untouched")
		require.NoError(t, execCrossSchemaSQL(t, saDSN, "DROP PROCEDURE dbo.usp_legacy;"))
	})

	t.Run("refused apply releases the lock", func(t *testing.T) {
		// A published, eligible artifact carrying one create; the live
		// database moves under it before apply.
		writeCrossSchemaFile(t, dir, `default_schema = "dbo"

schema "dbo" {}

table "late" {
  column "id" {
    type = "int"
  }
}
`)
		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
		require.NoError(t, execCrossSchemaSQL(t, saDSN, "CREATE TABLE dbo.extra (id int);"))
		out.Reset()
		errOut.Reset()
		code := applyCmd(dir, []string{target, "--yes"}, &out, &errOut)
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut.String(), "snapshot hash mismatch")
		require.NoError(t, execCrossSchemaSQL(t, saDSN, "DROP TABLE dbo.extra;"))

		// The refused payload left no DDL: dbo.late was never created.
		assert.False(t, hasTable(crossSchemaSnapshot(t, target), "dbo", "late"), "the refused apply executed no DDL")

		// The exclusive project apply lock is released on the refusal.
		lock, lockErr := acquireApplyLock(dir, target)
		require.NoError(t, lockErr, "the refused apply released the apply lock")
		lock.release()

		// Recovery: a fresh plan and apply succeed.
		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, planCmd(dir, []string{target}, &out, &errOut), out.String()+errOut.String())
		out.Reset()
		errOut.Reset()
		require.Equal(t, 0, applyCmd(dir, []string{target, "--yes"}, &out, &errOut), out.String()+errOut.String())
		assert.True(t, hasTable(crossSchemaSnapshot(t, target), "dbo", "late"), "the recovery apply created dbo.late")
	})
}

// execWithSessionSetting runs a statement on a dedicated connection after
// one session setting, so CREATE PROCEDURE captures the setting: session
// state does not survive the pool, and CREATE PROCEDURE must be first in
// its batch.
func execWithSessionSetting(t *testing.T, dsn, setting, stmt string) {
	t.Helper()
	db, err := sql.Open("sqlserver", dsn)
	require.NoError(t, err)
	defer db.Close()
	conn, err := db.Conn(context.Background())
	require.NoError(t, err)
	defer conn.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = conn.ExecContext(ctx, setting)
	require.NoError(t, err)
	_, err = conn.ExecContext(ctx, stmt)
	require.NoError(t, err)
}
