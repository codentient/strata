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

// TestLiveReferentialActions attests foreign-key referential-action fidelity
// against a live SQL Server catalog: explicit actions drift against the
// catalog and the emitted definition carries them, omitted actions carry over
// from the live constraint on a rebuild instead of silently resetting to
// NO ACTION, and a disabled constraint re-enables without touching its
// actions.
func TestLiveReferentialActions(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live referential actions test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live referential actions test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_referential_%d", os.Getpid())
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
		snap, err := ReadSnapshot(context.Background(), "strata-referential-fidelity", liveFromEnv())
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
	catalogActions := func(t *testing.T) (string, string) {
		t.Helper()
		var del, upd string
		require.NoError(t, adminDB.QueryRowContext(ctx,
			`SELECT delete_referential_action_desc, update_referential_action_desc FROM sys.foreign_keys WHERE name = 'FK_users_orgs';`).
			Scan(&del, &upd))
		return del, upd
	}

	seed(t, `CREATE TABLE dbo.orgs (
	id INT NOT NULL,
	code INT NOT NULL,
	CONSTRAINT PK_orgs PRIMARY KEY (id, code),
	CONSTRAINT UQ_orgs_id UNIQUE (id)
);`)
	seed(t, `CREATE TABLE dbo.users (
	id INT NOT NULL,
	org_id INT NOT NULL,
	extra INT NOT NULL,
	CONSTRAINT PK_users PRIMARY KEY (id)
);`)
	seed(t, `ALTER TABLE dbo.users ADD CONSTRAINT FK_users_orgs FOREIGN KEY (org_id, extra) REFERENCES dbo.orgs (id, code) ON DELETE CASCADE;`)
	seed(t, `ALTER TABLE dbo.users ADD CONSTRAINT DF_users_org_id DEFAULT 0 FOR org_id;`)
	seed(t, `ALTER TABLE dbo.users ADD CONSTRAINT DF_users_extra DEFAULT 0 FOR extra;`)

	doc := func(onDelete, onUpdate string) *desired.Document {
		t.Helper()
		attr := ""
		if onDelete != "" {
			attr += "    on_delete = \"" + onDelete + "\"\n"
		}
		if onUpdate != "" {
			attr += "    on_update = \"" + onUpdate + "\"\n"
		}
		d, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
    null = false
  }
  column "org_id" {
    type = "int"
    null = false
  }
  column "extra" {
    type = "int"
    null = false
  }
  constraint "PK_users" {
    kind = "primary key"
    columns = ["id"]
  }
  constraint "FK_users_orgs" {
    kind = "foreign key"
    columns = ["org_id"]
    target = "dbo.orgs"
    target_columns = ["id"]
`+attr+`  }
}
`))
		require.NoError(t, err)
		return d
	}

	t.Run("omitted actions survive a rebuild and align afterward", func(t *testing.T) {
		deltas := CompareConstraints(doc("", ""), read(t))
		require.Len(t, deltas, 1, "the referenced-column change alone requires the rebuild")
		assert.Equal(t, OpDropRecreate, deltas[0].Op)
		assert.Contains(t, deltas[0].SQL, "ON DELETE CASCADE", "the omitted delete action must carry the live cascade")
		assert.Contains(t, deltas[0].SQL, "ON UPDATE NO ACTION")
		applyDelta(t, deltas)

		del, upd := catalogActions(t)
		assert.Equal(t, "CASCADE", del, "the catalog must still carry the cascade after the rebuild")
		assert.Equal(t, "NO_ACTION", upd)
		assert.Empty(t, CompareConstraints(doc("", ""), read(t)), "a fresh snapshot must align with the omitted declaration")
	})

	t.Run("explicit action drift realizes in the catalog", func(t *testing.T) {
		deltas := CompareConstraints(doc("no_action", ""), read(t))
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].Reason, "delete action drifted")
		assert.Contains(t, deltas[0].SQL, "ON DELETE NO ACTION")
		applyDelta(t, deltas)

		del, _ := catalogActions(t)
		assert.Equal(t, "NO_ACTION", del, "the catalog must carry the declared action after the rebuild")
		assert.Empty(t, CompareConstraints(doc("no_action", ""), read(t)))
	})

	t.Run("disabled constraint re-enables without touching actions", func(t *testing.T) {
		seed(t, `ALTER TABLE dbo.users NOCHECK CONSTRAINT FK_users_orgs;`)
		deltas := CompareConstraints(doc("no_action", ""), read(t))
		require.Len(t, deltas, 1)
		assert.Equal(t, OpAlter, deltas[0].Op)
		assert.Contains(t, deltas[0].SQL, "WITH CHECK CHECK CONSTRAINT [FK_users_orgs]")
		assert.NotContains(t, deltas[0].SQL, "DROP CONSTRAINT", "re-enabling must not rebuild and reset actions")
		applyDelta(t, deltas)

		del, _ := catalogActions(t)
		assert.Equal(t, "NO_ACTION", del, "the actions must survive the re-enable untouched")
		assert.Empty(t, CompareConstraints(doc("no_action", ""), read(t)))
	})

	docWide := func() *desired.Document {
		t.Helper()
		d, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
    null = false
  }
  column "org_id" {
    type = "int"
    null = false
  }
  column "extra" {
    type = "int"
    null = false
  }
  constraint "PK_users" {
    kind = "primary key"
    columns = ["id"]
  }
  constraint "FK_users_orgs" {
    kind = "foreign key"
    columns = ["org_id", "extra"]
    target = "dbo.orgs"
    target_columns = ["id", "code"]
  }
}
`))
		require.NoError(t, err)
		return d
	}

	t.Run("declared set_default action realizes in the catalog", func(t *testing.T) {
		deltas := CompareConstraints(doc("", "set_default"), read(t))
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].SQL, "ON UPDATE SET DEFAULT", "the T-SQL grammar is spaced; the catalog desc is underscored")
		applyDelta(t, deltas)

		_, upd := catalogActions(t)
		assert.Equal(t, "SET_DEFAULT", upd)
		assert.Empty(t, CompareConstraints(doc("", "set_default"), read(t)))
	})

	t.Run("preserved set_default action survives an unrelated rebuild", func(t *testing.T) {
		deltas := CompareConstraints(docWide(), read(t))
		require.Len(t, deltas, 1)
		assert.Contains(t, deltas[0].SQL, "ON UPDATE SET DEFAULT", "the omitted update action must carry the attested live action")
		applyDelta(t, deltas)

		_, upd := catalogActions(t)
		assert.Equal(t, "SET_DEFAULT", upd)
		assert.Empty(t, CompareConstraints(docWide(), read(t)))
	})
}
