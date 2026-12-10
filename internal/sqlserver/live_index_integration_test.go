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

// TestLiveIndexFidelity attests index fidelity against a live SQL Server
// catalog: declared key directions and filters are compared against the
// catalog facts, explicit differences produce executable DDL the catalog
// really carries, omitted directions and filters carry over from the live
// index on a rebuild, and an unchanged indexed view restores through the
// planner's recreation batch without drifting.
func TestLiveIndexFidelity(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live index fidelity test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live index fidelity test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_index_%d", os.Getpid())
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

	seed := func(t *testing.T, stmt string) {
		t.Helper()
		_, err := adminDB.ExecContext(ctx, stmt)
		require.NoError(t, err, "seed the live fixture: %s", stmt)
	}
	read := func(t *testing.T) *engine.Snapshot {
		t.Helper()
		t.Setenv("STRATA_MSSQL_DSN", targetDSN)
		snap, err := ReadSnapshot(context.Background(), "strata-index-fidelity", liveFromEnv())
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
	seed(t, `CREATE TABLE dbo.users (
	id INT NOT NULL,
	name NVARCHAR(50) NULL,
	active INT NOT NULL CONSTRAINT DF_users_active DEFAULT 1
);`)

	t.Run("explicit direction and filter changes realize in the catalog", func(t *testing.T) {
		seed(t, `CREATE INDEX ix_name ON dbo.users (name);`)
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
    null = false
  }
  column "name" {
    type = "nvarchar"
    length = 50
  }
  column "active" {
    type = "int"
    null = false
  }
  index "ix_name" {
    kind = "nonclustered"
    columns = ["name"]
    key_directions = ["desc"]
    filter = "active = 1"
  }
}
`))
		require.NoError(t, err)
		deltas := CompareStructural(doc, read(t))
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].SQL, "[name] DESC")
		assert.Contains(t, deltas[0].SQL, "WHERE active = 1")
		applyDelta(t, deltas)

		var desc bool
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT ic.is_descending_key
FROM sys.index_columns ic
JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id
WHERE i.name = 'ix_name' AND ic.key_ordinal = 1;`).Scan(&desc))
		assert.Equal(t, true, desc, "the rebuilt key must carry DESC in the catalog")
		var filter sql.NullString
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT filter_definition FROM sys.indexes WHERE name = 'ix_name';`).Scan(&filter))
		assert.True(t, filter.Valid && strings.Contains(filter.String, "active"), "the catalog filter must carry the declared predicate")
		assert.Empty(t, CompareStructural(doc, read(t)), "a fresh snapshot must align after the rebuild")
	})

	t.Run("omitted direction and filter survive a uniqueness rebuild", func(t *testing.T) {
		seed(t, `CREATE INDEX ix_note ON dbo.users (name DESC) WHERE active = 1;`)
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
    null = false
  }
  column "name" {
    type = "nvarchar"
    length = 50
  }
  column "active" {
    type = "int"
    null = false
  }
  index "ix_note" {
    kind = "nonclustered"
    unique = true
    columns = ["name"]
  }
}
`))
		require.NoError(t, err)
		deltas := CompareStructural(doc, read(t))
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].SQL, "[name] DESC")
		assert.Contains(t, deltas[0].SQL, "WHERE ([active]=(1))")
		applyDelta(t, deltas)

		var desc bool
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT ic.is_descending_key
FROM sys.index_columns ic
JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id
WHERE i.name = 'ix_note' AND ic.key_ordinal = 1;`).Scan(&desc))
		assert.Equal(t, true, desc, "the rebuilt key must keep the live DESC")
		var unique bool
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT is_unique FROM sys.indexes WHERE name = 'ix_note';`).Scan(&unique))
		assert.Equal(t, true, unique, "the declared uniqueness must realize")
		var filter sql.NullString
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT filter_definition FROM sys.indexes WHERE name = 'ix_note';`).Scan(&filter))
		assert.True(t, filter.Valid && strings.Contains(filter.String, "active"), "the live filter must survive the rebuild")
		assert.Empty(t, CompareStructural(doc, read(t)), "a fresh snapshot must align after the rebuild")
	})

	t.Run("view index omitted direction carries over on rebuild", func(t *testing.T) {
		seed(t, `CREATE VIEW dbo.active_users WITH SCHEMABINDING AS
SELECT id, name FROM dbo.users WHERE active = 1;`)
		seed(t, `CREATE UNIQUE CLUSTERED INDEX IX_active_users_id ON dbo.active_users (id);`)
		seed(t, `CREATE INDEX ix_name ON dbo.active_users (name DESC);`)
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE active = 1 AND id > 0
BODY_END
  index "IX_active_users_id" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
  index "ix_name" {
    kind = "nonclustered"
    columns = ["name"]
  }
}
`))
		require.NoError(t, err)
		deltas := CompareProcedurals(doc, read(t))
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].SQL, "[name] DESC", "the omitted direction must carry over from the live view index")
		applyDelta(t, deltas)
		var desc bool
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT ic.is_descending_key
FROM sys.index_columns ic
JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id
WHERE i.name = 'ix_name' AND ic.key_ordinal = 1;`).Scan(&desc))
		assert.Equal(t, true, desc, "the rebuilt view index must keep the live DESC")
		assert.Empty(t, CompareProcedurals(doc, read(t)), "a fresh snapshot must align after the rebuild")
	})

	t.Run("unchanged indexed view restores with omitted facts", func(t *testing.T) {
		seed(t, `DROP VIEW dbo.active_users;`)
		seed(t, `CREATE VIEW dbo.active_users WITH SCHEMABINDING AS
SELECT id, name FROM dbo.users WHERE active = 1;`)
		seed(t, `CREATE UNIQUE CLUSTERED INDEX IX_active_users_id ON dbo.active_users (id);`)
		seed(t, `CREATE INDEX ix_name ON dbo.active_users (name DESC);`)
		doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE active = 1
BODY_END
  index "IX_active_users_id" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
  index "ix_name" {
    kind = "nonclustered"
    columns = ["name"]
  }
}
`))
		require.NoError(t, err)
		ref := ObjectRef{Schema: "dbo", Name: "active_users", Kind: "view"}
		assert.Empty(t, CompareProcedurals(doc, read(t)), "a seeded indexed view must align")
		snapBefore := read(t)

		// The planner's teardown/restore path: drop the view (its indexes
		// go with it) and restore through the recreation batch built from
		// the pre-teardown snapshot — omitted facts must survive the
		// restore instead of falling back to SQL Server defaults.
		seed(t, `DROP VIEW dbo.active_users;`)
		var dropped int
		require.NoError(t, adminDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM sys.indexes WHERE name = 'IX_active_users_id';`).Scan(&dropped))
		assert.Equal(t, 0, dropped, "the drop must remove the view indexes")
		batch := ViewRecreateSQL(ref, doc.Views[0], snapBefore)
		assert.Contains(t, batch, "[name] DESC", "the restore batch must carry the pre-teardown direction")
		for _, stmt := range strings.Split(batch, ";\n") {
			stmt = strings.TrimSpace(stmt)
			if stmt == "" || stmt == "GO" {
				continue
			}
			_, err := adminDB.ExecContext(ctx, stmt)
			require.NoError(t, err, "restore the indexed view: %s", stmt)
		}
		var desc bool
		require.NoError(t, adminDB.QueryRowContext(ctx, `
SELECT ic.is_descending_key
FROM sys.index_columns ic
JOIN sys.indexes i ON i.object_id = ic.object_id AND i.index_id = ic.index_id
WHERE i.name = 'ix_name' AND ic.key_ordinal = 1;`).Scan(&desc))
		assert.Equal(t, true, desc, "the restored view index must keep the pre-teardown DESC")
		snap := read(t)
		assert.Empty(t, CompareProcedurals(doc, snap), "a restored indexed view must align")
		var names []string
		for _, v := range snap.Views {
			if strings.EqualFold(v.Name, "active_users") {
				names = v.IndexNames
			}
		}
		assert.Contains(t, names, "IX_active_users_id", "the restored view must carry its clustered index")
	})
}
