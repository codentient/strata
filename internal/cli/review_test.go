package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
	"strata/internal/publish"
)

// stubStdin points the interactive review gate at a controlled reader for
// one test and restores the process stdin afterwards.
func stubStdin(t *testing.T, r io.Reader) {
	t.Helper()
	old := stdin
	stdin = r
	t.Cleanup(func() { stdin = old })
}

// unreadableReader fails the test if the gate ever reads from it — it
// stands in for a real stdin so the --yes path can be proven non-interactive.
type unreadableReader struct{ t *testing.T }

func (r unreadableReader) Read([]byte) (int, error) {
	r.t.Error("review gate read stdin under --yes")
	return 0, nil
}

func TestApplyRefusesWithoutConfirmation(t *testing.T) {
	dir, eng, art, artifactBytes := eligibleFixture(t, "localhost")
	stubStdin(t, bytes.NewReader([]byte{}))

	code, out, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "not confirmed")
	assert.Equal(t, 0, len(eng.executed))

	// The review block is printed before the refusal: the exact artifact —
	// payload, change summary, per-delta risk — is shown, not just the
	// refusal reason.
	assert.Contains(t, out, "apply: reviewing exact artifact")
	assert.Contains(t, out, "artifact sha256:")
	assert.Contains(t, out, sha256Hex(artifactBytes))
	assert.Contains(t, out, "payload sha256:")
	assert.Contains(t, out, art.PayloadSHA256)
	assert.Contains(t, out, "desired-state sha256:")
	assert.Contains(t, out, art.DesiredStateSHA256)
	assert.Contains(t, out, "snapshot sha256:")
	assert.Contains(t, out, art.SnapshotSHA256)
	assert.Contains(t, out, "classification:")
	assert.Contains(t, out, "non-destructive")
	assert.Contains(t, out, "nonce:")
	assert.Contains(t, out, art.PublishedNonce)
	assert.Contains(t, out, "CREATE TABLE users (id int)")
	assert.Contains(t, out, "- table not found in the live database")
	assert.Contains(t, out, "deltas (1):")
	assert.Contains(t, out, "dbo.users (table, primary) [non-destructive]")
	assert.Contains(t, out, "apply: confirm this plan? [y/N]")
}

func TestApplyInteractiveConfirmation(t *testing.T) {
	confirmed := map[string]bool{
		"y\n":    true,
		"yes\n":  true,
		"YES\n":  true,
		"Yes\n":  true,
		"n\n":    false,
		"no\n":   false,
		"ok\n":   false,
		"\n":     false,
		"\n\n\n": false,
	}
	for answer, want := range confirmed {
		t.Run(strings.TrimSpace(answer), func(t *testing.T) {
			dir, eng, _, _ := eligibleFixture(t, "localhost")
			stubStdin(t, strings.NewReader(answer))

			code, out, errOut := applyIn(t, dir, "localhost")
			if want {
				assert.Equal(t, 0, code)
				assert.Equal(t, "", errOut)
				assert.Contains(t, out, "applied 1 step(s)")
				assert.Equal(t, 1, len(eng.executed))
			} else {
				assert.Equal(t, 2, code)
				assert.Contains(t, errOut, "not confirmed")
				assert.Equal(t, 0, len(eng.executed))
			}
		})
	}
}

func TestApplyYesFlagAttestsWithoutReadingStdin(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	stubStdin(t, unreadableReader{t: t})

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Contains(t, out, "applied 1 step(s)")
	assert.Equal(t, 1, len(eng.executed))
}

func TestApplyYesFlagBeforeTargetIsAccepted(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")

	code, out, _ := applyIn(t, dir, "--yes", "localhost")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "applied 1 step(s)")
	assert.Equal(t, 1, len(eng.executed))
}

func TestApplyExtraPositionalWithYesIsRefused(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	code, _, errOut := applyIn(t, dir, "localhost", "--yes", "extra")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unexpected arguments")
}

// emptyPlanFixture builds the shape an empty plan actually produces: an
// empty payload, an empty summary, and no steps — the review gate must still
// print the artifact and refuse without confirmation.
func emptyPlanFixture(t *testing.T) (dir string, eng *fakeEngine) {
	t.Helper()
	dir = t.TempDir()
	writeFile(t, dir, validStrataHcl)

	snap := snapshotWithTarget("localhost", nil)
	eng = &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	nonce, err := publish.FreshNonce()
	require.NoError(t, err)
	art := publish.Build(
		"SQL Server", "localhost",
		publish.HashBytes(fileBytes), snap.Hash,
		"", publish.ClassificationNonDestructive,
		nil, "", nonce,
	)
	artifactBytes := writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)
	return dir, eng
}

func TestApplyEmptyPlanRequiresConfirmation(t *testing.T) {
	dir, eng := emptyPlanFixture(t)
	stubStdin(t, bytes.NewReader([]byte{}))

	code, out, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "not confirmed")
	assert.Contains(t, out, "(empty plan)")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyYesDoesNotBypassHashGates(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// The live snapshot no longer matches the recorded hash — --yes is an
	// attestation, not a bypass: the hash gate refuses first, before the
	// review block is printed.
	eng.snapshot = snapshotWithTarget("localhost", func(s *engine.Snapshot) {
		s.Tables = []engine.TableRecord{{Schema: "dbo", Name: "unexpected"}}
	})

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "snapshot hash mismatch")
	assert.NotContains(t, out, "reviewing exact artifact")
	assert.Equal(t, 0, len(eng.executed))
}

// blockedReader never answers — the gate must refuse on its own bound, not
// wait forever.
type blockedReader struct{}

func (r *blockedReader) Read([]byte) (int, error) {
	select {}
}

// mutatingReader refuses nothing: it mutates the world on first read and
// then confirms, so tests can simulate the file or database moving while
// the human is reading the payload.
type mutatingReader struct{ mutate func() }

func (r *mutatingReader) Read(p []byte) (int, error) {
	r.mutate()
	return copy(p, "y\n"), nil
}

func stubReviewBound(t *testing.T, d time.Duration) {
	t.Helper()
	old := reviewBound
	reviewBound = d
	t.Cleanup(func() { reviewBound = old })
}

func TestApplyRefusesOnPromptTimeout(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	stubReviewBound(t, 20*time.Millisecond)
	stubStdin(t, &blockedReader{})

	code, out, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "not confirmed")
	assert.Contains(t, out, "reviewing exact artifact")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyInteractiveAcceptsVerbatimPayload(t *testing.T) {
	steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
	payload := "BATCH ONE\nGO\nBATCH TWO\nGO\nBATCH THREE"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	stubStdin(t, strings.NewReader("y\n"))

	code, out, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Equal(t, []string{"BATCH ONE", "BATCH TWO", "BATCH THREE"}, eng.executed)
	assert.Contains(t, out, "applied 3 step(s)")
}

func TestApplyEmptyPlanInteractiveAcceptance(t *testing.T) {
	dir, eng := emptyPlanFixture(t)
	stubStdin(t, strings.NewReader("y\n"))

	code, out, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Contains(t, out, "empty plan")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyRefusesWhenDesiredStateChangesAfterConfirmation(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	desired := filepath.Join(dir, "strata.hcl")
	stubStdin(t, &mutatingReader{mutate: func() {
		// The file moves while the human considers the review — the gate
		// must refuse, not execute against the stale baseline.
		require.NoError(t, os.WriteFile(desired, []byte("default_schema = \"dbo\"\n\nschema \"dbo\"\n"), 0o644))
	}})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "desired-state hash mismatch")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyRefusesWhenSnapshotChangesAfterConfirmation(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	stubStdin(t, &mutatingReader{mutate: func() {
		// The live database moves while the human considers the review.
		eng.snapshot = snapshotWithTarget("localhost", func(s *engine.Snapshot) {
			s.Tables = []engine.TableRecord{{Schema: "dbo", Name: "moved"}}
		})
	}})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "snapshot hash mismatch")
	assert.Equal(t, 0, len(eng.executed))
}

// TestApplyReviewBlockNamesMissingSummary covers a hand-built artifact that
// carries steps with an empty summary: the review block must name the
// absence, not claim an empty plan.
func TestApplyReviewBlockNamesMissingSummary(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)
	snap := snapshotWithTarget("localhost", nil)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)
	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	nonce, err := publish.FreshNonce()
	require.NoError(t, err)
	art := publish.Build(
		"SQL Server", "localhost",
		publish.HashBytes(fileBytes), snap.Hash,
		"CREATE TABLE users (id int)\nGO\nCREATE TABLE roles (id int)",
		publish.ClassificationNonDestructive,
		multiStepSteps("dbo.users", "dbo.roles"),
		"", nonce,
	)
	artifactBytes := writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Contains(t, out, "(no change summary)")
	assert.NotContains(t, out, "(empty plan)")
	assert.Contains(t, out, "deltas (2):")
}

// TestApplyRefusesWhenArtifactChangesAfterConfirmation — the exact-artifact
// lock is re-verified post-gate.
func TestApplyRefusesWhenArtifactChangesAfterConfirmation(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	artifactPath := filepath.Join(dir, publish.ArtifactFileName)
	stubStdin(t, &mutatingReader{mutate: func() {
		require.NoError(t, os.WriteFile(artifactPath, []byte(`{"version": 1}`), 0o644))
	}})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "artifact hash mismatch")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyRefusesWhenArtifactUnreadableAfterConfirmation(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	artifactPath := filepath.Join(dir, publish.ArtifactFileName)
	stubStdin(t, &mutatingReader{mutate: func() {
		require.NoError(t, os.Remove(artifactPath))
		require.NoError(t, os.Mkdir(artifactPath, 0o755))
	}})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot read artifact")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyRefusesWhenDesiredFileUnreadableAfterConfirmation(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	desired := filepath.Join(dir, "strata.hcl")
	stubStdin(t, &mutatingReader{mutate: func() {
		require.NoError(t, os.Remove(desired))
	}})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot read")
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyRefusesWhenSnapshotFailsAfterConfirmation(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	stubStdin(t, &mutatingReader{mutate: func() {
		eng.err = errors.New("connection lost after review")
	}})

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "snapshot")
	assert.Equal(t, 0, len(eng.executed))
}

// TestApplyEmptyPlanSkipsPostGateVerification — for an empty plan the
// preflight ends when the confirmation is received: nothing follows the
// gate, so a moved desired file or a broken snapshot must not block the
// no-op.
func TestApplyEmptyPlanSkipsPostGateVerification(t *testing.T) {
	dir, eng := emptyPlanFixture(t)
	stubStdin(t, &mutatingReader{mutate: func() {
		require.NoError(t, os.WriteFile(filepath.Join(dir, "strata.hcl"), []byte("default_schema = \"dbo\"\n"), 0o644))
		eng.err = errors.New("should never be consulted")
	}})

	code, out, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Contains(t, out, "empty plan")
	assert.Equal(t, 0, len(eng.executed))
	// One snapshot call: the pre-gate check. The post-gate re-verification
	// is skipped for empty plans — preflight ends at the confirmation.
	assert.Equal(t, 1, eng.calls)
}

// TestApplyUnknownFlagIsRefused covers the short and long unknown-flag
// forms identically.
func TestApplyUnknownFlagIsRefused(t *testing.T) {
	for _, flag := range []string{"--bogus", "-y"} {
		t.Run(flag, func(t *testing.T) {
			dir, _, _, _ := eligibleFixture(t, "localhost")

			code, _, errOut := applyIn(t, dir, flag, "localhost")
			assert.Equal(t, 2, code)
			assert.Contains(t, errOut, "unexpected argument")
		})
	}
}

type errorReader struct{}

func (r *errorReader) Read([]byte) (int, error) {
	return 0, errors.New("boom")
}

func TestConfirmInteractiveRefusesOnReadError(t *testing.T) {
	assert.False(t, confirmInteractive(&errorReader{}, time.Second))
}

func TestConfirmInteractiveRefusesOnSignal(t *testing.T) {
	signals := make(chan os.Signal, 1)
	signals <- syscall.SIGINT
	// The blocked reader keeps the confirmation channel pending, so the
	// signal case is the only ready branch in the select.
	assert.False(t, confirmInteractiveWithSignals(&blockedReader{}, time.Second, signals))
}

// TestApplyReviewBlockKeepsSummaryForEmptyPlan covers a hand-built artifact
// with zero steps but a non-empty summary: the block must not hide the
// summary behind "(empty plan)".
func TestApplyReviewBlockKeepsSummaryForEmptyPlan(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)
	snap := snapshotWithTarget("localhost", nil)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)
	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	nonce, err := publish.FreshNonce()
	require.NoError(t, err)
	art := publish.Build(
		"SQL Server", "localhost",
		publish.HashBytes(fileBytes), snap.Hash,
		"", publish.ClassificationNonDestructive,
		nil, "- hand-assembled change", nonce,
	)
	artifactBytes := writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Equal(t, "", errOut)
	assert.Contains(t, out, "- hand-assembled change")
	assert.NotContains(t, out, "(empty plan)")
	assert.Equal(t, 0, len(eng.executed))
}
