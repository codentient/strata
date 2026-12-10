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

// TestLiveTriggerOwnership attests trigger headers against a live SQL Server
// catalog: the declared `on` parent and the body header must agree with each
// other and with the trigger's catalog-attested parent; a legacy declaration
// without `on` refuses creation and is accepted again once `on` is added.
func TestLiveTriggerOwnership(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live trigger ownership test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live trigger ownership test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_trigger_%d", os.Getpid())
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

	require.NoError(t, execSQL(t, saDSN, "CREATE TABLE dbo.events (id int NOT NULL);"))
	require.NoError(t, execSQL(t, saDSN, "CREATE TABLE dbo.aux (id int NOT NULL);"))
	require.NoError(t, execSQL(t, saDSN, "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1;"))
	require.NoError(t, execSQL(t, saDSN, "CREATE TRIGGER trg_live_ddl ON DATABASE FOR ALTER_TABLE AS SELECT 1;"))

	// The engine seam reads through the environment exactly as the CLI does.
	t.Setenv("STRATA_MSSQL_DSN", saDSN)

	snap, err := ReadSnapshot(context.Background(), "strata-trigger-ownership", liveFromEnv())
	require.NoError(t, err)

	live := findTrigger(snap, "dbo", "trg_ev", "dml")
	require.NotNil(t, live, "the live DML trigger is read from the catalog")
	assert.Equal(t, "dbo", live.ParentSchema)
	assert.Equal(t, "events", live.ParentTable)

	attested := &desired.Document{
		DefaultSchema: "dbo",
		Triggers: []*desired.Trigger{
			{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"},
		},
		DDLTriggers: []*desired.Trigger{
			{Name: "trg_live_ddl", Body: "CREATE TRIGGER trg_live_ddl ON DATABASE FOR ALTER_TABLE AS SELECT 1"},
		},
	}
	assert.Equal(t, "", AttestTriggers(attested, snap, nil, false),
		"a declared header, on, and catalog parent that agree are attested")

	t.Run("live catalog parent wins over a matching header and on", func(t *testing.T) {
		doc := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_ev", On: "dbo.aux", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.aux AFTER INSERT AS SELECT 1"},
			},
		}
		reason := AttestTriggers(doc, snap, nil, false)
		require.Contains(t, reason, "live parent dbo.events")
	})

	t.Run("legacy without on refuses creation and rerun after fixing on", func(t *testing.T) {
		create := []Delta{{Object: ObjectRef{Schema: "dbo", Name: "trg_new", Kind: "trigger"}, Op: OpCreate}}
		legacy := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_new", On: "", Body: "CREATE TRIGGER trg_new ON dbo.events AFTER INSERT AS SELECT 1"},
			},
		}
		reason := AttestTriggers(legacy, snap, create, false)
		require.Contains(t, reason, "trg_new")
		require.Contains(t, reason, "unknown parent")

		fixed := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_new", On: "dbo.events", Body: "CREATE TRIGGER trg_new ON dbo.events AFTER INSERT AS SELECT 1"},
			},
		}
		assert.Equal(t, "", AttestTriggers(fixed, snap, create, false),
			"adding on makes the fresh plan eligible without a new artifact")
	})

	t.Run("verb realizes the operation", func(t *testing.T) {
		create := []Delta{{Object: ObjectRef{Schema: "dbo", Name: "trg_new", Kind: "trigger"}, Op: OpCreate}}
		alterOnly := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_new", On: "dbo.events", Body: "ALTER TRIGGER trg_new ON dbo.events AFTER INSERT AS SELECT 1"},
			},
		}
		require.Contains(t, AttestTriggers(alterOnly, snap, create, false), "can only alter")

		orAlter := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_new", On: "dbo.events", Body: "CREATE OR ALTER TRIGGER trg_new ON dbo.events AFTER INSERT AS SELECT 1"},
			},
		}
		assert.Equal(t, "", AttestTriggers(orAlter, snap, create, false))
	})

	t.Run("ddl header scope stays database scoped", func(t *testing.T) {
		server := &desired.Document{
			DefaultSchema: "dbo",
			DDLTriggers: []*desired.Trigger{
				{Name: "trg_x", Body: "CREATE TRIGGER trg_x ON ALL SERVER FOR CREATE_TABLE AS SELECT 1"},
			},
		}
		require.Contains(t, AttestTriggers(server, snap, nil, false), "not database-scoped")

		table := &desired.Document{
			DefaultSchema: "dbo",
			DDLTriggers: []*desired.Trigger{
				{Name: "trg_x", Body: "CREATE TRIGGER trg_x ON dbo.events FOR ALTER_TABLE AS SELECT 1"},
			},
		}
		require.Contains(t, AttestTriggers(table, snap, nil, false), "is not ON DATABASE")
	})

	t.Run("teardown restore needs a re-creatable header and on", func(t *testing.T) {
		legacy := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_ev", On: "", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"},
			},
		}
		require.Contains(t, AttestTriggers(legacy, snap, nil, true), "unknown parent")

		attestedLegacy := &desired.Document{
			DefaultSchema: "dbo",
			Triggers: []*desired.Trigger{
				{Schema: "dbo", Name: "trg_ev", On: "dbo.events", Body: "CREATE TRIGGER dbo.trg_ev ON dbo.events AFTER INSERT AS SELECT 1"},
			},
		}
		assert.Equal(t, "", AttestTriggers(attestedLegacy, snap, nil, true))
	})
}
