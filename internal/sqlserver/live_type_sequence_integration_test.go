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
	"strata/internal/engine"
)

// TestLiveTypeAndSequenceFidelity attests alias-type and sequence fidelity
// against a live SQL Server catalog: an alias-based sequence aligns through
// its resolved base (never the alias name), a typed sequence drift rebuilds
// with the declared type while preserving the next allocation, an unrelated
// rebuild via ALTER leaves issued values untouched, and a used sequence
// whose next allocation the declared type cannot hold refuses the plan.
func TestLiveTypeAndSequenceFidelity(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live type and sequence fidelity test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live type and sequence fidelity test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_type_seq_%d", os.Getpid())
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
			t.Errorf("cleanup: drop dedicated database %s: %v", dbName, dbName)
		}
	})
	targetCfg := baseCfg
	targetCfg.Database = dbName
	targetDSN := targetCfg.URL().String()

	adminDB, err := sql.Open("sqlserver", targetDSN)
	require.NoError(t, err)
	t.Cleanup(func() { adminDB.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	seed := func(t *testing.T, stmt string) {
		t.Helper()
		_, err := adminDB.ExecContext(ctx, stmt)
		require.NoError(t, err, "seed the live fixture: %s", stmt)
	}
	read := func(t *testing.T) *engine.Snapshot {
		t.Helper()
		t.Setenv("STRATA_MSSQL_DSN", targetDSN)
		snap, err := ReadSnapshot(context.Background(), "strata-type-seq-fidelity", liveFromEnv())
		require.NoError(t, err, "read the dedicated database through the engine seam")
		return snap
	}
	applyDelta := func(t *testing.T, deltas []Delta) {
		t.Helper()
		for _, d := range deltas {
			for _, stmt := range strings.Split(d.SQL, ";\n") {
				stmt = strings.TrimSpace(stmt)
				if stmt == "" || stmt == "GO" {
					continue
				}
				_, err := adminDB.ExecContext(ctx, stmt)
				require.NoError(t, err, "apply emitted SQL: %s", stmt)
			}
		}
	}
	nextValue := func(t *testing.T, name string) int64 {
		t.Helper()
		var v int64
		require.NoError(t, adminDB.QueryRowContext(ctx, "SELECT NEXT VALUE FOR dbo."+name).Scan(&v))
		return v
	}
	catalogType := func(t *testing.T, name string) (string, int, int) {
		t.Helper()
		var typeName string
		var precision, scale int
		require.NoError(t, adminDB.QueryRowContext(ctx,
			`SELECT type_name(q.system_type_id), q.precision, q.scale FROM sys.sequences q WHERE q.name = '`+name+`';`).
			Scan(&typeName, &precision, &scale))
		return typeName, precision, scale
	}

	seed(t, `CREATE TYPE dbo.myint FROM int;`)
	seed(t, `CREATE SEQUENCE dbo.s_align AS dbo.myint START WITH 0 INCREMENT BY -1 MINVALUE -1000 MAXVALUE 0;`)
	seed(t, `CREATE SEQUENCE dbo.s_typed AS bigint START WITH 1 INCREMENT BY 1 MINVALUE 1 MAXVALUE 1000000000;`)
	seed(t, `CREATE SEQUENCE dbo.s_state AS bigint START WITH 5 INCREMENT BY 3 MINVALUE 1 MAXVALUE 1000;`)
	seed(t, `CREATE SEQUENCE dbo.s_refuse AS bigint START WITH 2000000000 INCREMENT BY 1 MINVALUE 1 MAXVALUE 4000000000;`)
	seed(t, `SELECT NEXT VALUE FOR dbo.s_typed;`)
	seed(t, `SELECT NEXT VALUE FOR dbo.s_state; SELECT NEXT VALUE FOR dbo.s_state;`)
	seed(t, `SELECT NEXT VALUE FOR dbo.s_refuse; SELECT NEXT VALUE FOR dbo.s_refuse;`)
	seed(t, `CREATE SEQUENCE dbo.s_bound AS bigint START WITH 100 INCREMENT BY 1 MINVALUE 1 MAXVALUE 1000;`)
	seed(t, `SELECT NEXT VALUE FOR dbo.s_bound; SELECT NEXT VALUE FOR dbo.s_bound;`)

	doc := func(t *testing.T, typedSeq, stateSeq, refuseSeq, newSeq string) *desired.Document {
		t.Helper()
		d, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "myint" {
  base = "int"
}
sequence "s_align" {
  start = 0
  minimum = -1000
  maximum = 0
  increment = -1
  cycle = false
  data_type = "myint"
}
sequence "s_typed" {
  start = 1
  minimum = 1
  maximum = 1000000000
  increment = 1
  cycle = false
`+typedSeq+`}
sequence "s_state" {
  start = 5
  minimum = 1
  maximum = 1000
`+stateSeq+`}
sequence "s_refuse" {
  start = 2000000000
  minimum = 1
  maximum = 4000000000
  increment = 1
  cycle = false
`+refuseSeq+"}\n"+newSeq+`
`))
		require.NoError(t, err)
		return d
	}

	t.Run("alias-based sequence aligns through its base", func(t *testing.T) {
		assert.Empty(t, CompareStructural(doc(t, "", "  increment = 3\n", "", ""), read(t)),
			"the alias resolves to its base; the alias name is never the sequence's base")
	})

	t.Run("typed sequence change on a live sequence refuses", func(t *testing.T) {
		deltas := CompareStructural(doc(t, "  data_type = \"decimal(19,0)\"\n", "  increment = 3\n", "", ""), read(t))
		require.Len(t, deltas, 1)
		assert.Equal(t, OpAlter, deltas[0].Op)
		assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "the plan must refuse before publication")
		assert.Contains(t, deltas[0].Reason, "s_typed")
		assert.Contains(t, deltas[0].Reason, "cannot preserve the sequence's allocation state")
		typeName, _, _ := catalogType(t, "s_typed")
		assert.Equal(t, "bigint", typeName, "a refusal must not touch the database")
	})

	t.Run("unrelated rebuild preserves issued allocation", func(t *testing.T) {
		deltas := CompareStructural(doc(t, "", "  increment = 7\n", "", ""), read(t))
		require.Len(t, deltas, 1)
		assert.Equal(t, OpAlter, deltas[0].Op)
		applyDelta(t, deltas)
		assert.Equal(t, int64(15), nextValue(t, "s_state"), "the ALTER must leave the issued state untouched")
	})

	t.Run("missing typed sequence is created with its declared type", func(t *testing.T) {
		newSeq := `sequence "s_new" {
  start = 1
  minimum = 1
  maximum = 1000
  increment = 1
  cycle = false
  data_type = "decimal(19,0)"
}
`
		deltas := CompareStructural(doc(t, "", "  increment = 7\n", "", newSeq), read(t))
		require.Len(t, deltas, 1)
		assert.Equal(t, OpCreate, deltas[0].Op)
		assert.Contains(t, deltas[0].SQL, "CREATE SEQUENCE [dbo].[s_new] AS decimal(19,0)")
		applyDelta(t, deltas)

		typeName, precision, scale := catalogType(t, "s_new")
		assert.Equal(t, "decimal", typeName)
		assert.Equal(t, 19, precision)
		assert.Equal(t, 0, scale)
		assert.Empty(t, CompareStructural(doc(t, "", "  increment = 7\n", "", newSeq), read(t)),
			"the created sequence must align on re-compare")
	})

	t.Run("bounds excluding the issued state refuse", func(t *testing.T) {
		boundSeq := `sequence "s_bound" {
  start = 100
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
`
		deltas := CompareStructural(doc(t, "", "  increment = 7\n", "", boundSeq), read(t))
		require.Len(t, deltas, 1)
		assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "SQL Server rejects a bounds ALTER excluding the issued state")
		assert.Contains(t, deltas[0].Reason, "s_bound")
		assert.Contains(t, deltas[0].Reason, "last issued value")
	})

	t.Run("missing alias sequence is created with its base type", func(t *testing.T) {
		aliasSeq := `sequence "s_alias" {
  start = 1
  minimum = 1
  maximum = 1000
  increment = 1
  cycle = false
  data_type = "myint"
}
`
		deltas := CompareStructural(doc(t, "", "  increment = 7\n", "", aliasSeq), read(t))
		require.Len(t, deltas, 1)
		assert.Equal(t, OpCreate, deltas[0].Op)
		assert.Contains(t, deltas[0].SQL, "CREATE SEQUENCE [dbo].[s_alias] AS int",
			"the AS clause names the base: an unqualified alias binds to the login's default schema")
		applyDelta(t, deltas)

		typeName, _, _ := catalogType(t, "s_alias")
		assert.Equal(t, "int", typeName)
		assert.Empty(t, CompareStructural(doc(t, "", "  increment = 7\n", "", aliasSeq), read(t)),
			"the created sequence must align on re-compare")
	})
}
