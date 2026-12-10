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

// TestLiveColumnFidelity attests column fidelity against a live SQL Server
// catalog: declared collation, identity seed/increment, and computed
// PERSISTED are compared against the catalog facts, explicit differences
// produce an executable delta (or an honest refusal for identity facts),
// omitted facts carry over from the live definition on rebuild, and the
// emitted SQL really realizes the declared values.
func TestLiveColumnFidelity(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live column fidelity test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live column fidelity test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_column_%d", os.Getpid())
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

	adminDB, err := sql.Open("sqlserver", targetDSN)
	require.NoError(t, err)
	t.Cleanup(func() { adminDB.Close() })
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	_, err = adminDB.ExecContext(ctx, `
CREATE TABLE dbo.fidelity (
	note NVARCHAR(50) COLLATE Latin1_General_100_CI_AI NULL,
	id INT IDENTITY(100,5) NOT NULL,
	dbl AS id*2 PERSISTED NOT NULL
);`)
	require.NoError(t, err, "create the column fidelity fixture")

	read := func() *engine.Snapshot {
		t.Helper()
		t.Setenv("STRATA_MSSQL_DSN", targetDSN)
		snap, err := ReadSnapshot(context.Background(), "strata-column-fidelity", liveFromEnv())
		require.NoError(t, err, "read the dedicated database through the engine seam")
		return snap
	}

	applyDelta := func(deltas []Delta) {
		t.Helper()
		for _, d := range deltas {
			for _, stmt := range strings.Split(d.SQL, ";\n") {
				stmt = strings.TrimSpace(stmt)
				if stmt == "" {
					continue
				}
				_, err := adminDB.ExecContext(ctx, stmt)
				require.NoError(t, err, "apply emitted SQL: %s", stmt)
			}
		}
	}

	alignedDoc := func(t *testing.T) *desired.Document {
		t.Helper()
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AI"
  }
  column "id" {
    type = "int"
    identity = true
  }
  column "dbl" {
    computed = "id*2"
    persisted = true
    null = false
  }
}
`))
		require.NoError(t, err)
		return doc
	}

	t.Run("aligned declaration reports no drift", func(t *testing.T) {
		snap := read()
		deltas := CompareStructural(alignedDoc(t), snap)
		assert.Empty(t, deltas, "a declaration matching the live catalog must report no drift")
	})

	t.Run("explicit collation difference reports drift and realizes in place", func(t *testing.T) {
		snap := read()
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
  column "id" {
    type = "int"
    identity = true
  }
  column "dbl" {
    computed = "id*2"
    persisted = true
    null = false
  }
}
`))
		require.NoError(t, err)
		deltas := CompareStructural(doc, snap)
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].Reason, "collation Latin1_General_100_CI_AS vs live Latin1_General_100_CI_AI")
		assert.Contains(t, deltas[0].SQL, "ALTER COLUMN [note] nvarchar(50) COLLATE Latin1_General_100_CI_AS NULL")
		applyDelta(deltas)
		assert.Empty(t, CompareStructural(alignedDocWith(t, "Latin1_General_100_CI_AS"), read()),
			"the realized collation must survive a fresh snapshot")
	})

	t.Run("identity seed change refuses without dropping row data", func(t *testing.T) {
		snap := read()
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
  column "id" {
    type = "int"
    identity = true
    identity_seed = 200
  }
  column "dbl" {
    computed = "id*2"
    persisted = true
    null = false
  }
}
`))
		require.NoError(t, err)
		deltas := CompareStructural(doc, snap)
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].Reason, "changing identity seed/increment on an existing identity column would drop row data")
		assert.Contains(t, deltas[0].SQL, "not realized")
		assert.NotContains(t, deltas[0].SQL, "DROP COLUMN")
	})

	t.Run("persisted difference recreates with the declared persistence", func(t *testing.T) {
		snap := read()
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
  column "id" {
    type = "int"
    identity = true
  }
  column "dbl" {
    computed = "id*2"
    persisted = false
  }
}
`))
		require.NoError(t, err)
		deltas := CompareStructural(doc, snap)
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].Reason, "persisted false vs live true")
		assert.Contains(t, deltas[0].SQL, "DROP COLUMN [dbl]")
		assert.Contains(t, deltas[0].SQL, "ADD [dbl] AS id*2")
		applyDelta(deltas)
		realigned, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
  column "id" {
    type = "int"
    identity = true
  }
  column "dbl" {
    computed = "id*2"
    persisted = false
  }
}
`))
		require.NoError(t, err)
		assert.Empty(t, CompareStructural(realigned, read()),
			"the realized persistence setting must survive a fresh snapshot")
	})

	t.Run("identity type drift refuses without dropping populated rows", func(t *testing.T) {
		_, err := adminDB.ExecContext(ctx, `INSERT dbo.fidelity (note) VALUES ('row-one');`)
		require.NoError(t, err)
		snap := read()
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
  column "id" {
    type = "bigint"
    identity = true
  }
  column "dbl" {
    computed = "id*2"
  }
}
`))
		require.NoError(t, err)
		deltas := CompareStructural(doc, snap)
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].Reason, "changing an existing identity column is refused")
		assert.Contains(t, deltas[0].SQL, "not realized")
		assert.NotContains(t, deltas[0].SQL, "DROP COLUMN")
		var rows int
		require.NoError(t, adminDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM dbo.fidelity`).Scan(&rows))
		require.Equal(t, 1, rows, "the refusal must leave populated rows untouched")
		_, err = adminDB.ExecContext(ctx, `INSERT dbo.fidelity (note) VALUES ('row-two');`)
		require.NoError(t, err)
		var newID int64
		require.NoError(t, adminDB.QueryRowContext(ctx, `SELECT TOP 1 id FROM dbo.fidelity WHERE note = 'row-two'`).Scan(&newID))
		assert.Equal(t, int64(105), newID, "the identity continuation must survive the refusal")
	})
}

// alignedDocWith is alignedDoc with the note collation parameterized, so a
// realized collation can be re-asserted against a fresh snapshot.
func alignedDocWith(t *testing.T, collation string) *desired.Document {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "fidelity" {
  column "note" {
    type = "nvarchar"
    length = 50
    collation = "`+collation+`"
  }
  column "id" {
    type = "int"
    identity = true
  }
  column "dbl" {
    computed = "id*2"
    persisted = true
    null = false
  }
}
`))
	require.NoError(t, err)
	return doc
}
