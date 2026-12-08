package sqlserver

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
)

func TestRegistration(t *testing.T) {
	t.Run("engine name matches the canonical SQL Server", func(t *testing.T) {
		assert.Equal(t, "SQL Server", New().Name())
	})

	t.Run("registered under the canonical name and retrievable via Lookup", func(t *testing.T) {
		got, err := engine.Lookup("SQL Server")
		require.NoError(t, err)
		require.NotNil(t, got)
		assert.Equal(t, "SQL Server", got.Name())
		assert.Equal(t, New(), got)
	})
}

func TestEngineWithoutConnectionStringFailsHonestly(t *testing.T) {
	// New() — the registration path — wires the live adapter, which reads the
	// connection string lazily. With STRATA_MSSQL_DSN unset, every read and
	// batch invocation fails honestly: the named call errors, and ExecuteBatch
	// reports BatchUnknown rather than pretending the batch ran.
	t.Setenv("STRATA_MSSQL_DSN", "")
	eng := New()

	t.Run("Snapshot reports the missing connection string", func(t *testing.T) {
		snapshot, err := eng.Snapshot(context.Background(), "localhost")
		require.Error(t, err)
		assert.Nil(t, snapshot)
		assert.Contains(t, err.Error(), "no connection string")
	})

	t.Run("ExecuteBatch reports BatchUnknown", func(t *testing.T) {
		state, err := eng.ExecuteBatch(context.Background(), "localhost", "CREATE TABLE users (id int)")
		require.Error(t, err)
		assert.Equal(t, engine.BatchUnknown, state)
		assert.Contains(t, err.Error(), "no connection string")
	})
}
