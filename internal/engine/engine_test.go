package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
)

type testEngine struct{ name string }

func (e *testEngine) Name() string { return e.name }

// Snapshot and ExecuteBatch are the only engine methods beyond Name; tests
// inject neither, so the test engine returns nil/zero — the test surface is
// registration and name lookup, not the read or execute paths (those are
// covered by the sqlserver and CLI tests).
func (e *testEngine) Snapshot(_ context.Context, _ string) (*Snapshot, error) {
	return nil, nil
}

func (e *testEngine) Compare(_ *desired.Document, _ *Snapshot) Comparison {
	return Comparison{}
}

func (e *testEngine) ExecuteBatch(_ context.Context, _ string, _ string) (BatchCommit, error) {
	return BatchConfirmed, nil
}

func TestLookup(t *testing.T) {
	t.Run("returns the registered engine", func(t *testing.T) {
		Register(&testEngine{"TestEngine-A"})
		defer unregisterForTest("TestEngine-A")

		got, err := Lookup("TestEngine-A")
		require.NoError(t, err)
		assert.Equal(t, "TestEngine-A", got.Name())
	})

	t.Run("errors for an unregistered name", func(t *testing.T) {
		got, err := Lookup("not-a-real-engine")
		assert.Error(t, err)
		assert.Nil(t, got)
		assert.True(t, strings.Contains(err.Error(), "not-a-real-engine"), err.Error())
	})
}

func TestRegister(t *testing.T) {
	t.Run("panics on nil engine", func(t *testing.T) {
		assert.Panics(t, func() { Register(nil) })
	})

	t.Run("panics on empty name", func(t *testing.T) {
		assert.Panics(t, func() { Register(&testEngine{""}) })
	})

	t.Run("panics on typed nil engine", func(t *testing.T) {
		var nilEngine *testEngine
		assert.Panics(t, func() { Register(nilEngine) })
	})

	t.Run("panics on duplicate registration", func(t *testing.T) {
		Register(&testEngine{"TestEngine-Dup"})
		defer unregisterForTest("TestEngine-Dup")
		assert.Panics(t, func() { Register(&testEngine{"TestEngine-Dup"}) })
	})
}

// unregisterForTest removes a test registration added by Register.
// It must only be used from tests that added the registration.
func unregisterForTest(name string) {
	mu.Lock()
	defer mu.Unlock()
	delete(registry, name)
}
