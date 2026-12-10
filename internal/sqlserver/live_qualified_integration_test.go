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

	"strata/internal/desired"
)

// TestLiveQualifiedComparison proves qualified identity against a live SQL
// Server catalog: same-named tables and constraints in two schemas match
// under their own schema, a case-variant declaration still matches its
// namesake, same-named synonyms match per owner, and drift in one schema
// never touches the other.
//
// It requires STRATA_MSSQL_DSN. The test creates its own dedicated database
// and drops it on cleanup.
func TestLiveQualifiedComparison(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live qualified test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live qualified test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_qualified_%d", os.Getpid())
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

	saCfg := baseCfg
	saCfg.Database = dbName
	saDSN := saCfg.URL().String()

	// Fixture: the same table, constraint, and synonym names in dbo and
	// audit. Constraint names repeat per schema on purpose — that is the
	// identity the comparison must keep distinct.
	require.NoError(t, execSQL(t, saDSN, "CREATE SCHEMA audit;"))
	require.NoError(t, execSQL(t, saDSN,
		"CREATE TABLE dbo.events (id int NOT NULL CONSTRAINT PK_events PRIMARY KEY (id));"))
	require.NoError(t, execSQL(t, saDSN,
		"CREATE TABLE audit.events (id int NOT NULL CONSTRAINT PK_events PRIMARY KEY (id));"))
	require.NoError(t, execSQL(t, saDSN,
		"CREATE TABLE dbo.users (id int NOT NULL CONSTRAINT UQ_id UNIQUE (id));"))
	require.NoError(t, execSQL(t, saDSN,
		"CREATE TABLE audit.users (id int NOT NULL CONSTRAINT UQ_id UNIQUE (id));"))
	require.NoError(t, execSQL(t, saDSN, "CREATE SYNONYM dbo.s_ev FOR dbo.events;"))
	require.NoError(t, execSQL(t, saDSN, "CREATE SYNONYM audit.s_ev FOR audit.events;"))

	t.Setenv("STRATA_MSSQL_DSN", saDSN)
	snap, err := ReadSnapshot(context.Background(), "strata-qualified", liveFromEnv())
	require.NoError(t, err, "read the dedicated database through the engine seam")

	pkEvents := func() *desired.Constraint {
		return &desired.Constraint{Name: "PK_events", Kind: "primary key", Columns: []string{"id"}}
	}
	uqID := func() *desired.Constraint {
		return &desired.Constraint{Name: "UQ_id", Kind: "unique", Columns: []string{"id"}}
	}
	// The audit table is declared case-variant ("Events" vs live "events")
	// and carries one column the live database lacks.
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Schema: "dbo", Name: "events", Columns: []*desired.Column{{Name: "id", Type: "int"}}, Constraints: []*desired.Constraint{pkEvents()}},
			{Schema: "audit", Name: "Events", Columns: []*desired.Column{{Name: "id", Type: "int"}, {Name: "note", Type: "nvarchar", Length: 20}}, Constraints: []*desired.Constraint{pkEvents()}},
			{Schema: "dbo", Name: "users", Columns: []*desired.Column{{Name: "id", Type: "int"}}, Constraints: []*desired.Constraint{uqID()}},
			{Schema: "audit", Name: "users", Columns: []*desired.Column{{Name: "id", Type: "int"}}, Constraints: []*desired.Constraint{uqID()}},
		},
	}

	t.Run("same-named tables drift independently", func(t *testing.T) {
		deltas := CompareStructural(doc, snap)
		require.Len(t, deltas, 1, "only the audit table drifts; dbo.events and the users tables are aligned")
		assert.Equal(t, OpAdd, deltas[0].Op)
		assert.Equal(t, "audit", deltas[0].Object.Schema)
		assert.Contains(t, deltas[0].SQL, "note")
		assert.NotContains(t, deltas[0].SQL, "dbo", "the dbo namesake must never appear in the audit delta")
	})

	t.Run("same-named constraints match under their own parent", func(t *testing.T) {
		assert.Empty(t, CompareConstraints(doc, snap),
			"PK_events and UQ_id repeat in both schemas and align under their own parent")
	})

	t.Run("same-named synonyms match per owner schema", func(t *testing.T) {
		doc.Synonyms = []*desired.Synonym{
			{Schema: "dbo", Name: "s_ev", Target: "dbo.events"},
			{Schema: "audit", Name: "s_ev", Target: "audit.events"},
		}
		result := CompareSynonyms(doc, snap)
		assert.Empty(t, result.Deltas, "each synonym matches the live record in its own schema")
		assert.Nil(t, result.Blocker)
	})
}
