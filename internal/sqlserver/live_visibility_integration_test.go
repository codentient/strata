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

// TestLiveVisibilityAndAbort exercises the visibility attestation and the
// bounded-read abort against a dedicated SQL Server database:
//
//   - a login whose metadata visibility is filtered (no VIEW DEFINITION, not
//     db_owner, not sysadmin) is refused rather than reported as an empty
//     database, and the same login is accepted once VIEW DEFINITION is granted;
//   - a cancelled read aborts with a named error;
//   - a read stalled behind a held schema-modification lock aborts at the bound
//     and releases its connection, dropping the pending lock request.
//
// It requires STRATA_MSSQL_DSN, a go-mssqldb connection string that reaches the
// server. The test creates its own dedicated database, populates it, and drops
// it on cleanup.
func TestLiveVisibilityAndAbort(t *testing.T) {
	baseDSN := strings.TrimSpace(os.Getenv("STRATA_MSSQL_DSN"))
	require.NotEmpty(t, baseDSN,
		"live visibility test: no connection string — set STRATA_MSSQL_DSN to a go-mssqldb connection string")

	baseCfg, err := msdsn.Parse(baseDSN)
	require.NoError(t, err, "live visibility test: STRATA_MSSQL_DSN is not a parseable connection string")

	dbName := fmt.Sprintf("strata_visabort_%d", os.Getpid())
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

	// sa connection scoped to the dedicated database, for the fixture and grants.
	saDBCfg := baseCfg
	saDBCfg.Database = dbName
	saDBDSN := saDBCfg.URL().String()

	// Fixture: dbo.events is the lock target and the object the restored login
	// must see. dbo.aux carries a view and a DML trigger so a successful read
	// exercises the views and triggers catalog paths too.
	require.NoError(t, execSQL(t, saDBDSN,
		"CREATE TABLE dbo.events (id int NOT NULL, note varchar(20) NULL);"))
	require.NoError(t, execSQL(t, saDBDSN,
		"CREATE TABLE dbo.aux (id int NOT NULL);"))
	require.NoError(t, execSQL(t, saDBDSN,
		"CREATE VIEW dbo.v_aux AS SELECT id FROM dbo.aux;"))
	require.NoError(t, execSQL(t, saDBDSN,
		"CREATE TRIGGER dbo.trg_aux ON dbo.aux AFTER INSERT AS BEGIN SET NOCOUNT ON; END;"))

	t.Run("filtered login is refused, then accepted once access is restored", func(t *testing.T) {
		lowLogin := fmt.Sprintf("strata_low_%d", os.Getpid())
		lowPassword := "StrataLow23!"
		require.NoError(t, execSQL(t, baseDSN,
			fmt.Sprintf("CREATE LOGIN [%s] WITH PASSWORD = '%s';", lowLogin, lowPassword)))
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			db, err := sql.Open("sqlserver", baseDSN)
			if err != nil {
				return
			}
			defer db.Close()
			db.ExecContext(cleanupCtx, fmt.Sprintf(
				"IF EXISTS (SELECT 1 FROM sys.server_principals WHERE name = '%s') DROP LOGIN [%s];", lowLogin, lowLogin))
		})
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("CREATE USER [%s] FOR LOGIN [%s];", lowLogin, lowLogin)))
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("GRANT CONNECT TO [%s];", lowLogin)))

		lowCfg := baseCfg
		lowCfg.User = lowLogin
		lowCfg.Password = lowPassword
		lowCfg.Database = dbName
		lowDSN := lowCfg.URL().String()

		// Filtered login: refused by name, never an empty-database account.
		t.Setenv("STRATA_MSSQL_DSN", lowDSN)
		snap, err := ReadSnapshot(context.Background(), "strata-visibility", liveFromEnv())
		require.Error(t, err, "a filtered login must be refused, not reported as empty")
		assert.Nil(t, snap)
		assert.Contains(t, err.Error(), "metadata visibility")
		assert.Contains(t, err.Error(), "VIEW DEFINITION")

		// Access restored: the same login is accepted and sees the object.
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("GRANT VIEW DEFINITION TO [%s];", lowLogin)))
		snap, err = ReadSnapshot(context.Background(), "strata-visibility", liveFromEnv())
		require.NoError(t, err, "once VIEW DEFINITION is granted the read must succeed")
		require.NotNil(t, snap)
		requireRecord(t, snap.Tables, func(r engine.TableRecord) bool {
			return strings.EqualFold(r.Schema, "dbo") && strings.EqualFold(r.Name, "events")
		}, "table dbo.events")
	})

	t.Run("applicable DENYs are refused until every deny path is removed", func(t *testing.T) {
		denyLogin := fmt.Sprintf("strata_deny_%d", os.Getpid())
		denyPassword := "StrataDeny23!"
		require.NoError(t, execSQL(t, baseDSN,
			fmt.Sprintf("CREATE LOGIN [%s] WITH PASSWORD = '%s';", denyLogin, denyPassword)))
		t.Cleanup(func() {
			cleanupCtx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			db, err := sql.Open("sqlserver", baseDSN)
			if err != nil {
				return
			}
			defer db.Close()
			db.ExecContext(cleanupCtx, fmt.Sprintf(
				"IF EXISTS (SELECT 1 FROM sys.server_principals WHERE name = '%s') DROP LOGIN [%s];", denyLogin, denyLogin))
		})
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("CREATE USER [%s] FOR LOGIN [%s];", denyLogin, denyLogin)))
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("GRANT CONNECT TO [%s];", denyLogin)))
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("GRANT VIEW DEFINITION TO [%s];", denyLogin)))

		denyCfg := baseCfg
		denyCfg.User = denyLogin
		denyCfg.Password = denyPassword
		denyCfg.Database = dbName
		denyDSN := denyCfg.URL().String()

		// readAsDeny runs the attested read as the denying login: nil when the
		// catalog is provably complete, a visibility refusal when it may be
		// filtered. requireDeny/requireComplete pair one fixture statement with
		// the attested read that must refuse or accept after it.
		readAsDeny := func() error {
			t.Setenv("STRATA_MSSQL_DSN", denyDSN)
			_, err := ReadSnapshot(context.Background(), "strata-visibility", liveFromEnv())
			return err
		}
		requireDeny := func(stmt string) {
			require.NoError(t, execSQL(t, saDBDSN, stmt))
			err := readAsDeny()
			require.Error(t, err, "a filtered catalog must be refused, not read: %s", stmt)
			assert.Contains(t, err.Error(), "metadata visibility")
		}
		requireComplete := func(stmt string) {
			require.NoError(t, execSQL(t, saDBDSN, stmt))
			require.NoError(t, readAsDeny(), "an unfiltered catalog must be accepted: %s", stmt)
		}

		// Baseline: database-level VIEW DEFINITION alone attests completeness.
		require.NoError(t, readAsDeny())

		// Object-level DENY to the login filters dbo.events from sys.tables.
		requireDeny(fmt.Sprintf("DENY VIEW DEFINITION ON OBJECT::dbo.events TO [%s];", denyLogin))
		requireComplete(fmt.Sprintf("REVOKE VIEW DEFINITION ON OBJECT::dbo.events TO [%s];", denyLogin))

		// The same DENY reached through a role filters the same object; leaving
		// the role leaves the DENY in place but no longer applicable.
		require.NoError(t, execSQL(t, saDBDSN, "CREATE ROLE [strata_deny_role];"))
		requireComplete(fmt.Sprintf("ALTER ROLE [strata_deny_role] ADD MEMBER [%s];", denyLogin))
		requireDeny("DENY VIEW DEFINITION ON OBJECT::dbo.events TO [strata_deny_role];")
		requireComplete(fmt.Sprintf("ALTER ROLE [strata_deny_role] DROP MEMBER [%s];", denyLogin))
		require.NoError(t, execSQL(t, saDBDSN, "DROP ROLE [strata_deny_role];"))

		// A DENY to PUBLIC filters every login, including this one.
		requireDeny("DENY VIEW DEFINITION ON OBJECT::dbo.events TO PUBLIC;")
		requireComplete("REVOKE VIEW DEFINITION ON OBJECT::dbo.events TO PUBLIC;")

		// A schema-level DENY filters the whole schema — the catalog can come
		// back empty while the broad-visibility gate passes.
		requireDeny(fmt.Sprintf("DENY VIEW DEFINITION ON SCHEMA::dbo TO [%s];", denyLogin))
		requireComplete(fmt.Sprintf("REVOKE VIEW DEFINITION ON SCHEMA::dbo TO [%s];", denyLogin))

		// SQL-authenticated sessions carry no Windows groups in their token, so
		// a DENY held outside the session's principal graph stays inert for SQL
		// logins: the Windows guard must not over-fire. The Windows-authenticated
		// refusal itself needs a domain-joined server and is pinned by the
		// attestation query's server_principals type guard.
		requireComplete("DENY VIEW DEFINITION ON OBJECT::dbo.events TO guest;")
		requireComplete("REVOKE VIEW DEFINITION ON OBJECT::dbo.events TO guest;")

		// db_owner exemption: a member's catalog reads stay unfiltered under
		// object-level DENYs (verified live), so the attestation accepts;
		// leaving db_owner re-exposes the DENY until it is revoked.
		requireDeny(fmt.Sprintf("DENY VIEW DEFINITION ON OBJECT::dbo.events TO [%s];", denyLogin))
		requireComplete(fmt.Sprintf("ALTER ROLE db_owner ADD MEMBER [%s];", denyLogin))
		require.NoError(t, execSQL(t, saDBDSN,
			fmt.Sprintf("ALTER ROLE db_owner DROP MEMBER [%s];", denyLogin)))
		require.Error(t, readAsDeny(), "leaving db_owner re-exposes the object DENY")
		requireComplete(fmt.Sprintf("REVOKE VIEW DEFINITION ON OBJECT::dbo.events TO [%s];", denyLogin))
	})

	t.Run("cancelled read aborts", func(t *testing.T) {
		t.Setenv("STRATA_MSSQL_DSN", saDBDSN)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		snap, err := ReadSnapshot(ctx, "strata-visibility", liveFromEnv())
		require.Error(t, err)
		assert.Nil(t, snap)
		assert.Contains(t, err.Error(), "cancelled")
	})

	t.Run("stalled read aborts at the bound and releases the read", func(t *testing.T) {
		t.Setenv("STRATA_MSSQL_DSN", saDBDSN)

		// Hold a schema-modification lock on dbo.events inside an open
		// transaction for a few seconds. A catalog read of the table blocks
		// behind it (verified live: sys.tables waits on the held Sch-M lock).
		lockDone := make(chan error, 1)
		go func() {
			db, err := sql.Open("sqlserver", saDBDSN)
			if err != nil {
				lockDone <- err
				return
			}
			defer db.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			_, err = db.ExecContext(ctx,
				"BEGIN TRAN; ALTER TABLE dbo.events ADD probe_col int; WAITFOR DELAY '00:00:03'; ROLLBACK;")
			lockDone <- err
		}()
		// Give the lock holder a moment to acquire the Sch-M lock.
		time.Sleep(500 * time.Millisecond)

		start := time.Now()
		snap, err := readSnapshot(context.Background(), "strata-visibility", liveFromEnv(), 800*time.Millisecond)
		elapsed := time.Since(start)
		require.Error(t, err)
		assert.Nil(t, snap)
		assert.Contains(t, err.Error(), "stalled read")
		assert.Less(t, elapsed, 3*time.Second,
			"the bound must fire and release the read, not wait out the lock holder")

		// The lock holder finishes; give the abandoned read a moment to settle
		// and release its connection before the database is dropped.
		require.NoError(t, <-lockDone)
		time.Sleep(300 * time.Millisecond)
	})

	t.Run("encrypted module is refused by name", func(t *testing.T) {
		t.Setenv("STRATA_MSSQL_DSN", saDBDSN)

		// A normal procedure sorts first so its record path is exercised, then an
		// encrypted one whose definition the catalog attests as NULL.
		require.NoError(t, execSQL(t, saDBDSN,
			"CREATE PROCEDURE dbo.a_normal AS BEGIN SELECT 1; END;"))
		require.NoError(t, execSQL(t, saDBDSN,
			"CREATE PROCEDURE dbo.z_encrypted WITH ENCRYPTION AS BEGIN SELECT 2; END;"))

		snap, err := ReadSnapshot(context.Background(), "strata-visibility", liveFromEnv())
		require.Error(t, err, "an encrypted module must be refused, not read as an empty body")
		assert.Nil(t, snap)
		assert.Contains(t, err.Error(), "module definition not readable")
		assert.Contains(t, err.Error(), "z_encrypted")

		require.NoError(t, execSQL(t, saDBDSN, "DROP PROCEDURE dbo.a_normal;"))
		require.NoError(t, execSQL(t, saDBDSN, "DROP PROCEDURE dbo.z_encrypted;"))
	})
}

// execSQL runs a single statement over a dedicated connection, returning the
// execution error so the caller can require it.
func execSQL(t *testing.T, dsn, stmt string) error {
	t.Helper()
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_, err = db.ExecContext(ctx, stmt)
	return err
}
