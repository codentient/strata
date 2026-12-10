//go:build integration

package sqlserver

import (
	"context"
	"database/sql"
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
)

// TestLiveFidelityCatalog exercises the catalog reads against a dedicated
// SQL Server database and proves the snapshot attests the fidelity facts the
// comparison and emission contract needs: alias types with their true
// underlying base and definition facts, DML trigger parents on tables and
// views, database-scoped DDL triggers without parent or owner, and the
// column, index, foreign-key, and sequence facts — including same-named
// objects in two schemas.
//
// It requires STRATA_MSSQL_DSN, a go-mssqldb connection string that reaches
// the server; the base DSN's database is used only to reach the server. The
// test creates its own dedicated database, populates it, reads it through
// the engine seam, and drops the database on cleanup.
func TestLiveFidelityCatalog(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live fidelity test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live fidelity test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_fidelity_%d", os.Getpid())
	require.NoError(t, createDatabase(t, baseDSN, dbName))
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
	targetCfg := baseCfg
	targetCfg.Database = dbName
	targetDSN := targetCfg.URL().String()
	require.NoError(t, populateFixtureDatabase(t, targetDSN))

	// The engine seam reads through the environment exactly as the CLI does.
	t.Setenv("STRATA_MSSQL_DSN", targetDSN)
	snap, err := ReadSnapshot(context.Background(), "strata-fidelity-catalog", liveFromEnv())
	require.NoError(t, err, "read the dedicated database through the engine seam")

	t.Run("alias types attest their underlying base", func(t *testing.T) {
		// Same-named aliases in two schemas, different bases — the base is
		// the underlying system type definition, never the alias's own name.
		dboCounter := requireRecord(t, snap.Types, func(r engine.TypeRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Name, "counter_type")
		}, "type dbo.counter_type")
		assert.Equal(t, "varchar(50)", dboCounter.Base)
		assert.Equal(t, 50, dboCounter.MaxLength)
		assert.True(t, dboCounter.Nullable)

		auditCounter := requireRecord(t, snap.Types, func(r engine.TypeRecord) bool {
			return strings.EqualFold(r.Schema, "audit") && strings.EqualFold(r.Name, "counter_type")
		}, "type audit.counter_type")
		assert.Equal(t, "int", auditCounter.Base)
		assert.Equal(t, 4, auditCounter.MaxLength)
		assert.False(t, auditCounter.Nullable)

		money := requireRecord(t, snap.Types, func(r engine.TypeRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Name, "money_type")
		}, "type dbo.money_type")
		assert.Equal(t, "decimal(19,4)", money.Base)
		assert.Equal(t, 19, money.Precision)
		assert.Equal(t, 4, money.Scale)
		assert.False(t, money.Nullable)
	})

	t.Run("DML triggers attest their catalog parent", func(t *testing.T) {
		trgEvents := requireRecord(t, snap.Triggers, func(r engine.TriggerRecord) bool {
			return strings.EqualFold(r.Name, "trg_events")
		}, "trigger trg_events")
		assert.Equal(t, "dml", trgEvents.Kind)
		assert.Equal(t, "dbo", trgEvents.ParentSchema)
		assert.Equal(t, "events", trgEvents.ParentTable)
		assert.Equal(t, "dbo", trgEvents.Schema)
		// The body stays the raw SQL bytes.
		assert.Contains(t, trgEvents.Body, "AFTER INSERT")

		trgView := requireRecord(t, snap.Triggers, func(r engine.TriggerRecord) bool {
			return strings.EqualFold(r.Name, "trg_v_events")
		}, "trigger trg_v_events")
		assert.Equal(t, "dml", trgView.Kind)
		assert.Equal(t, "audit", trgView.ParentSchema)
		assert.Equal(t, "v_events", trgView.ParentTable)
		assert.Equal(t, "audit", trgView.Schema)
		assert.Contains(t, trgView.Body, "INSTEAD OF INSERT")
	})

	t.Run("DDL triggers are database-scoped", func(t *testing.T) {
		trgDDL := requireRecord(t, snap.Triggers, func(r engine.TriggerRecord) bool {
			return strings.EqualFold(r.Name, "trg_ddl")
		}, "trigger trg_ddl")
		assert.Equal(t, "ddl", trgDDL.Kind)
		assert.Empty(t, trgDDL.ParentSchema)
		assert.Empty(t, trgDDL.ParentTable)
		assert.Empty(t, trgDDL.Schema) // never the default schema
	})

	t.Run("column facts survive the catalog read", func(t *testing.T) {
		idCol := requireRecord(t, snap.Columns, func(r engine.ColumnRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Table, "events") && strings.EqualFold(r.Name, "id")
		}, "column dbo.events.id")
		assert.True(t, idCol.IsIdentity)
		assert.Equal(t, int64(10), idCol.IdentitySeed)
		assert.Equal(t, int64(-2), idCol.IdentityIncrement)

		noteCol := requireRecord(t, snap.Columns, func(r engine.ColumnRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Table, "events") && strings.EqualFold(r.Name, "note")
		}, "column dbo.events.note")
		assert.Equal(t, "Latin1_General_CI_AS", noteCol.Collation)
		assert.True(t, noteCol.Nullable)

		calcCol := requireRecord(t, snap.Columns, func(r engine.ColumnRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Table, "events") && strings.EqualFold(r.Name, "calc")
		}, "column dbo.events.calc")
		assert.True(t, calcCol.Persisted)
		assert.Equal(t, "([id]*(2))", calcCol.ComputedExpression)

		tagCol := requireRecord(t, snap.Columns, func(r engine.ColumnRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Table, "events") && strings.EqualFold(r.Name, "tag")
		}, "column dbo.events.tag")
		assert.True(t, tagCol.Sparse)
	})

	t.Run("index facts survive the catalog read", func(t *testing.T) {
		ix := requireRecord(t, snap.Indexes, func(r engine.IndexRecord) bool {
			return strings.EqualFold(r.Schema, "audit") && strings.EqualFold(r.Table, "events") && strings.EqualFold(r.Name, "ix_events_note")
		}, "index audit.events.ix_events_note")
		assert.Equal(t, "nonclustered", ix.Kind)
		assert.Equal(t, []string{"note"}, ix.Keys)
		assert.Equal(t, []string{"desc"}, ix.KeyDirections)
		// The filter in the catalog's normalized spelling.
		assert.Equal(t, "([note] IS NOT NULL)", ix.FilterExpression)
	})

	t.Run("foreign-key facts survive the catalog read", func(t *testing.T) {
		fk := requireRecord(t, snap.Constraints, func(r engine.ConstraintRecord) bool {
			return strings.EqualFold(r.Schema, "audit") && strings.EqualFold(r.Table, "events") && strings.EqualFold(r.Name, "fk_events_org")
		}, "constraint audit.events.fk_events_org")
		assert.Equal(t, "foreign key", fk.Kind)
		assert.Equal(t, "CASCADE", fk.DeleteAction)
		assert.Equal(t, "SET_NULL", fk.UpdateAction)
		assert.True(t, fk.Enabled)
		assert.False(t, fk.Untrusted)
		assert.Equal(t, "dbo", fk.ReferencedSchema)
		assert.Equal(t, "orgs", fk.ReferencedTable)
		assert.Equal(t, []string{"org_id"}, fk.Columns)
		assert.Equal(t, []string{"id"}, fk.ReferencedColumns)
	})

	t.Run("sequence facts survive the catalog read", func(t *testing.T) {
		seq := requireRecord(t, snap.Sequences, func(r engine.SequenceRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Name, "seq_events")
		}, "sequence dbo.seq_events")
		// The data type in the canonical parameterized form.
		assert.Equal(t, "decimal(19,0)", seq.DataType)
		assert.Equal(t, int64(-1), seq.Start)
		assert.Equal(t, int64(-1), seq.Increment)
		assert.Equal(t, int64(-100), seq.Min)
		assert.Equal(t, int64(0), seq.Max)
		assert.False(t, seq.Cycle)
		assert.Equal(t, "dbo", seq.OwnerSchema)
	})

	t.Run("same-named objects in two schemas stay distinct", func(t *testing.T) {
		requireRecord(t, snap.Tables, func(r engine.TableRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Name, "events")
		}, "table dbo.events")
		requireRecord(t, snap.Tables, func(r engine.TableRecord) bool {
			return strings.EqualFold(r.Schema, "audit") && strings.EqualFold(r.Name, "events")
		}, "table audit.events")
	})
}

// fidelityFixtureBatches are the dedicated database's schema — two schemas,
// same-named aliases and tables, and every fidelity fact kind the snapshot
// must attest — one statement per batch: SQL Server requires CREATE SCHEMA,
// CREATE VIEW, and CREATE TRIGGER to open their batch. The batches run on
// one dedicated connection with QUOTED_IDENTIFIER on, which the persisted
// computed column and the filtered index require.
var fidelityFixtureBatches = []string{
	`SET QUOTED_IDENTIFIER ON`,
	`CREATE SCHEMA audit`,
	`CREATE TYPE dbo.counter_type FROM varchar(50) NULL`,
	`CREATE TYPE audit.counter_type FROM int NOT NULL`,
	`CREATE TYPE dbo.money_type FROM decimal(19,4) NOT NULL`,
	`CREATE TABLE dbo.orgs (id bigint PRIMARY KEY)`,
	`CREATE TABLE dbo.events (id int IDENTITY(10,-2) PRIMARY KEY, note varchar(50) COLLATE Latin1_General_CI_AS NULL)`,
	`CREATE TABLE audit.events (id int PRIMARY KEY, note nvarchar(100) NULL)`,
	`ALTER TABLE dbo.events ADD calc AS id * 2 PERSISTED`,
	`ALTER TABLE dbo.events ADD tag int SPARSE NULL`,
	`CREATE INDEX ix_events_note ON audit.events (note DESC) WHERE note IS NOT NULL`,
	`ALTER TABLE audit.events ADD org_id bigint NULL`,
	`ALTER TABLE audit.events ADD CONSTRAINT fk_events_org FOREIGN KEY (org_id) REFERENCES dbo.orgs (id) ON DELETE CASCADE ON UPDATE SET NULL`,
	`CREATE SEQUENCE dbo.seq_events AS decimal(19,0) START WITH -1 INCREMENT BY -1 MINVALUE -100 MAXVALUE 0`,
	`CREATE VIEW audit.v_events AS SELECT id FROM audit.events`,
	`CREATE TRIGGER dbo.trg_events ON dbo.events AFTER INSERT AS BEGIN SELECT 1 END`,
	`CREATE TRIGGER trg_v_events ON audit.v_events INSTEAD OF INSERT AS BEGIN SELECT 1 END`,
	`CREATE TRIGGER trg_ddl ON DATABASE FOR DDL_TABLE_EVENTS AS BEGIN PRINT 'ddl' END`,
}

// createDatabase creates the dedicated database on the server the DSN
// reaches, dropping a stale database of the same name first.
func createDatabase(t *testing.T, baseDSN, dbName string) error {
	t.Helper()
	db, err := sql.Open("sqlserver", baseDSN)
	if err != nil {
		return fmt.Errorf("open admin connection: %w", err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if _, err := db.ExecContext(ctx, fmt.Sprintf("IF DB_ID('%s') IS NOT NULL DROP DATABASE [%s];", dbName, dbName)); err != nil {
		return fmt.Errorf("drop stale dedicated database: %w", err)
	}
	if _, err := db.ExecContext(ctx, fmt.Sprintf("CREATE DATABASE [%s];", dbName)); err != nil {
		return fmt.Errorf("create dedicated database: %w", err)
	}
	return nil
}

// populateFixtureDatabase creates the fidelity fixtures in the dedicated
// database.
func populateFixtureDatabase(t *testing.T, targetDSN string) error {
	t.Helper()
	db, err := sql.Open("sqlserver", targetDSN)
	if err != nil {
		return fmt.Errorf("open fixture connection: %w", err)
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	// One dedicated connection: the fixture's SET option must hold for
	// every statement, and the pool could hand a fresh connection to a
	// later batch.
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("open dedicated fixture connection: %w", err)
	}
	defer conn.Close()
	for i, batch := range fidelityFixtureBatches {
		if _, err := conn.ExecContext(ctx, batch); err != nil {
			return fmt.Errorf("populate fixture database (batch %d): %w", i, err)
		}
	}
	return nil
}

// requireRecord returns the first record matching the predicate, failing the
// test when the snapshot does not carry it — every fixture object must be
// visible.
func requireRecord[T any](t *testing.T, records []T, match func(T) bool, what string) T {
	t.Helper()
	for _, rec := range records {
		if match(rec) {
			return rec
		}
	}
	t.Fatalf("%s missing from the snapshot", what)
	var zero T
	return zero
}
