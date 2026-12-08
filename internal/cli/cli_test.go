package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
)

func TestRun(t *testing.T) {
	notImplemented := []struct {
		name string
		args []string
	}{
		{"missing command", nil},
		{"unknown command", []string{"frobnicate"}},
	}
	for _, tc := range notImplemented {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := Run(tc.args, &out, &errOut)
			assert.Equal(t, 2, code)
			assert.Contains(t, out.String(), "Usage")
			assert.Contains(t, errOut.String(), tc.name)
		})
	}

	help := []struct {
		name string
		args []string
	}{
		{"top-level --help", []string{"--help"}},
		{"explicit -h", []string{"-h"}},
		{"explicit help", []string{"help"}},
		{"buried --help after not-implemented", []string{"validate", "--help"}},
		{"buried -h after command", []string{"apply", "-h"}},
		{"buried help in the middle", []string{"validate", "help", "--help"}},
	}
	for _, tc := range help {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := Run(tc.args, &out, &errOut)
			assert.Equal(t, 0, code)
			assert.Contains(t, out.String(), "Usage")
			assert.Empty(t, errOut.String())
		})
	}
}

func TestRunDispatchesInit(t *testing.T) {
	// Dispatches to initCmd; the command is wired end-to-end.
	tmp := t.TempDir()
	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(old) })

	var out, errOut bytes.Buffer
	code := Run([]string{"init"}, &out, &errOut)
	assert.Equal(t, 0, code)
	assert.Contains(t, out.String(), "strata.hcl")
	assert.Empty(t, errOut.String())
	assert.FileExists(t, filepath.Join(tmp, "strata.hcl"))
}

func TestRunDispatchesStatus(t *testing.T) {
	// Dispatches to statusCmd; the command is wired end-to-end.
	tmp := t.TempDir()
	old, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(tmp))
	t.Cleanup(func() { _ = os.Chdir(old) })

	writeFile(t, tmp, validStrataHcl)

	snap := &engine.Snapshot{Target: "localhost"}
	snap.Hash = engine.ComputeHash(snap)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	var out, errOut bytes.Buffer
	code := Run([]string{"status", "localhost"}, &out, &errOut)
	assert.Equal(t, 2, code)
	assert.Contains(t, out.String(), "status: drift detected")
	assert.Empty(t, errOut.String())
}
