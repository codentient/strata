package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/publish"
)

func applyIn(t *testing.T, dir string, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code := applyCmd(dir, args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func writeArtifact(t *testing.T, dir string, art *publish.Artifact) []byte {
	t.Helper()
	b, err := art.Marshal()
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.ArtifactFileName), b, 0o644))
	return b
}

// writeHistoryRecord appends a single record carrying the artifact's nonce
// and hash — the publication record that makes an artifact eligible, or an
// apply outcome record that makes it consumed.
func writeHistoryRecord(t *testing.T, dir string, art *publish.Artifact, b []byte, outcome publish.Outcome) {
	t.Helper()
	rec := &publish.HistoryRecord{
		ArtifactHash:   new(publish.HashBytes(b)),
		PublishedNonce: new(art.PublishedNonce),
		Target:         new(art.Target),
		Outcome:        outcome,
		Objects:        []string{},
		LastBatch:      nil,
		CommitState:    nil,
		Timestamp:      time.Now().UTC().Format(time.RFC3339Nano),
	}
	require.NoError(t, appendHistory(filepath.Join(dir, publish.HistoryFileName), rec))
}

// eligibleFixture builds a complete, eligible apply fixture: a valid
// desired-state file, an artifact matching it, a live snapshot, and the
// publication record. Every refusal test mutates exactly one fact away from
// this baseline.
func eligibleFixture(t *testing.T, target string) (dir string, eng *fakeEngine, art *publish.Artifact, artifactBytes []byte) {
	t.Helper()
	dir = t.TempDir()
	writeFile(t, dir, validStrataHcl)

	snap := snapshotWithTarget(target, nil)
	eng = &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	payload := "CREATE TABLE users (id int)"
	targetNonce, err := publish.FreshNonce()
	require.NoError(t, err)
	art = publish.Build(
		"SQL Server",
		target,
		publish.HashBytes(fileBytes),
		snap.Hash,
		payload,
		publish.ClassificationNonDestructive,
		[]publish.Step{{Object: "dbo.users", Kind: "table", Phase: "primary", Destructive: false, Reason: "table not found in the live database"}},
		"- table not found in the live database",
		targetNonce,
	)
	artifactBytes = writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)
	return dir, eng, art, artifactBytes
}

// eligibleFixtureSteps builds a complete, eligible apply fixture with an
// explicit per-step payload — one GO-separated batch per recorded step —
// for multi-batch execution tests.
func eligibleFixtureSteps(t *testing.T, target string, steps []publish.Step, payload string) (dir string, eng *fakeEngine, art *publish.Artifact, artifactBytes []byte) {
	t.Helper()
	dir = t.TempDir()
	writeFile(t, dir, validStrataHcl)

	snap := snapshotWithTarget(target, nil)
	eng = &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	targetNonce, err := publish.FreshNonce()
	require.NoError(t, err)
	art = publish.Build(
		"SQL Server",
		target,
		publish.HashBytes(fileBytes),
		snap.Hash,
		payload,
		publish.ClassificationNonDestructive,
		steps,
		"- steps",
		targetNonce,
	)
	artifactBytes = writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)
	return dir, eng, art, artifactBytes
}

func TestApplyRefusesMissingArtifact(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)
	eng := &fakeEngine{name: "SQL Server"}
	stubEngine(t, eng)

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "missing artifact")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesMalformedArtifact(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.ArtifactFileName), []byte("{not json"), 0o644))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "malformed artifact")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesArtifactWithMissingFields(t *testing.T) {
	dir, eng, art, _ := eligibleFixture(t, "localhost")

	b, err := art.Marshal()
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(b, &raw))
	delete(raw, "published_nonce")
	raw["plan_classification"] = "suspiciously-invented"
	rawBytes, err := json.Marshal(raw)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.ArtifactFileName), rawBytes, 0o644))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "malformed artifact")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesUnsupportedEngineInArtifact(t *testing.T) {
	dir, eng, art, _ := eligibleFixture(t, "localhost")
	// The shape refusal fires before the history/publication gates — the
	// stale publication record (hash of the original artifact) is irrelevant.
	art.Engine = "PostgreSQL"
	writeArtifact(t, dir, art)

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unsupported engine")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesSymlinkedArtifact(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// Point the artifact at an unrelated file via a symlink.
	realDir := t.TempDir()
	target := filepath.Join(realDir, "artifact")
	content, err := os.ReadFile(filepath.Join(dir, publish.ArtifactFileName))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(target, content, 0o644))
	require.NoError(t, os.Remove(filepath.Join(dir, publish.ArtifactFileName)))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, publish.ArtifactFileName)))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot read artifact")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesMissingDesiredFile(t *testing.T) {
	dir := t.TempDir()
	eng := &fakeEngine{name: "SQL Server"}
	stubEngine(t, eng)
	target := "localhost"
	snap := snapshotWithTarget(target, nil)
	art := publish.Build(
		"SQL Server", target,
		publish.HashBytes([]byte("missing")), snap.Hash,
		"payload", publish.ClassificationNonDestructive,
		nil, "", "nonce-missing-file",
	)
	b := writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, b, publish.OutcomePublished)

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot read")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesInvalidDesiredFile(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// Same-name duplicate declared tables must be rejected by the validator.
	writeFile(t, dir, "default_schema = \"dbo\"\n\nschema \"dbo\" {}\n\ntable \"users\" {\n  column \"id\" {\n    type = \"int\"\n  }\n}\n\ntable \"users\" {\n  column \"id\" {\n    type = \"int\"\n  }\n}\n")

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "diagnostic(s)")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesStaleDesiredFile(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// A different but still valid declaration: the file no longer matches
	// the hash recorded in the artifact.
	writeFile(t, dir, "default_schema = \"dbo\"\n\nschema \"dbo\" {}\n\ntable \"accounts\" {\n  column \"id\" {\n    type = \"int\"\n  }\n}\n")

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "desired-state hash mismatch")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesTamperedPayload(t *testing.T) {
	dir, eng, art, _ := eligibleFixture(t, "localhost")
	b, err := art.Marshal()
	require.NoError(t, err)
	var raw map[string]any
	require.NoError(t, json.Unmarshal(b, &raw))
	raw["payload"] = "CREATE TABLE tampered (id int)\nGO\n"
	rawBytes, err := json.Marshal(raw)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.ArtifactFileName), rawBytes, 0o644))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "payload hash mismatch")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesWrongTarget(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "prod")

	code, _, errOut := applyIn(t, dir, "dev")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "wrong target")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesMissingTarget(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	code, _, errOut := applyIn(t, dir)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "usage")
}

func TestApplyRefusesUnpublishedArtifact(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	require.NoError(t, os.Remove(filepath.Join(dir, publish.HistoryFileName)))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unpublished")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesUnpublishedWhenRecordHashMismatch(t *testing.T) {
	dir, eng, art, _ := eligibleFixture(t, "localhost")
	// A publication record carrying a different artifact hash than the
	// artifact's actual content — content was changed after publication.
	require.NoError(t, os.Remove(filepath.Join(dir, publish.HistoryFileName)))
	rec := &publish.HistoryRecord{
		ArtifactHash:   new("deadbeef"),
		PublishedNonce: new(art.PublishedNonce),
		Target:         new(art.Target),
		Outcome:        publish.OutcomePublished,
		Objects:        []string{},
		Timestamp:      time.Now().UTC().Format(time.RFC3339Nano),
	}
	require.NoError(t, appendHistory(filepath.Join(dir, publish.HistoryFileName), rec))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unpublished")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesConsumedArtifact(t *testing.T) {
	for _, outcome := range []publish.Outcome{publish.OutcomeSuccess, publish.OutcomeFailure, publish.OutcomeInterrupted} {
		t.Run(string(outcome), func(t *testing.T) {
			dir, eng, art, artifactBytes := eligibleFixture(t, "localhost")
			writeHistoryRecord(t, dir, art, artifactBytes, outcome)

			code, _, errOut := applyIn(t, dir, "localhost")
			assert.Equal(t, 2, code)
			assert.Contains(t, errOut, "consumed artifact")
			assert.Equal(t, 0, eng.calls)
		})
	}
}

func TestApplyRefusesDriftedSnapshot(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// The live snapshot no longer matches the hash recorded in the artifact.
	different := snapshotWithTarget("localhost", func(s *engine.Snapshot) {
		s.Tables = []engine.TableRecord{{Schema: "dbo", Name: "unexpected"}}
	})
	eng.snapshot = different

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "snapshot hash mismatch")
	assert.Equal(t, 1, eng.calls)
}

func TestApplyRefusesMalformedHistory(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	require.NoError(t, os.WriteFile(filepath.Join(dir, publish.HistoryFileName), []byte("not json\n"), 0o644))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "history")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesDirectoryHistory(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	require.NoError(t, os.Remove(filepath.Join(dir, publish.HistoryFileName)))
	require.NoError(t, os.Mkdir(filepath.Join(dir, publish.HistoryFileName), 0o755))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "history")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyRefusesWhileAnotherApplyIsInFlight(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")

	lockPath := applyLockPath(dir, "localhost")
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "in flight")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyGatePassesAndReleasesTheLock(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "applied 1 step(s)")
	assert.Equal(t, "", errOut)
	assert.Equal(t, 2, eng.calls)
	assert.Equal(t, 1, len(eng.executed))

	// The lock is released by the command — the second run is not refused
	// by the lock. It is refused by the consumption gate instead: the
	// approved payload was executed and recorded as success.
	code, out, errOut = applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "consumed artifact")
	assert.NotContains(t, errOut, "in flight")
	assert.Equal(t, 2, eng.calls) // the second run never reaches the snapshot
}

func TestApplyDistinctTargetDoesNotRefuseInFlightOtherTarget(t *testing.T) {
	dir := t.TempDir()
	target := "localhost"
	snap := snapshotWithTarget(target, nil)
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)
	writeFile(t, dir, validStrataHcl)
	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	art := publish.Build(
		"SQL Server", target, publish.HashBytes(fileBytes), snap.Hash,
		"CREATE TABLE users (id int)", publish.ClassificationNonDestructive,
		[]publish.Step{{Object: "dbo.users", Kind: "table", Phase: "primary", Destructive: false, Reason: "test"}},
		"", "nonce-distinct-target",
	)
	artifactBytes := writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)

	// Hold the lock for a *different* target.
	other := "some-other-target"
	otherLock := applyLockPath(dir, other)
	f, err := os.OpenFile(otherLock, os.O_CREATE|os.O_RDWR, 0o600)
	require.NoError(t, err)
	require.NoError(t, syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB))
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}()

	// The same-project/different-target lock must not block this apply.
	code, out, _ := applyIn(t, dir, target, "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "applied 1 step(s)")
}

func TestApplyFailsNamedSnapshotError(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	eng.err = fmt.Errorf("engine: snapshot: no live adapter wired")

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "snapshot")
	assert.Equal(t, 1, eng.calls)
}

func TestApplyRefusesUnexpectedArguments(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	code, _, errOut := applyIn(t, dir, "localhost", "extra")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unexpected arguments")
}

func TestApplyRefusesEmptyTarget(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	code, _, errOut := applyIn(t, dir, "   ")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "missing target")
}

func TestApplyRefusesLockPathNotOpenable(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	require.NoError(t, os.Mkdir(applyLockPath(dir, "localhost"), 0o755))

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot open apply lock")
	assert.Equal(t, 0, eng.calls)
}

func TestValidateArtifactShapeRejectedBranches(t *testing.T) {
	base := &publish.Artifact{
		Version:            publish.Version,
		Engine:             "SQL Server",
		Target:             "localhost",
		DesiredStateSHA256: "aa",
		SnapshotSHA256:     "bb",
		PayloadSHA256:      "cc",
		PlanClassification: publish.ClassificationNonDestructive,
		PublishedNonce:     "nonce",
	}
	cases := []struct {
		name   string
		mutate func(*publish.Artifact)
		want   string
	}{
		{"wrong version", func(a *publish.Artifact) { a.Version = 99 }, "unsupported artifact version"},
		{"missing engine", func(a *publish.Artifact) { a.Engine = "" }, "missing engine"},
		{"unsupported engine", func(a *publish.Artifact) { a.Engine = "PostgreSQL" }, "unsupported engine"},
		{"missing target", func(a *publish.Artifact) { a.Target = "" }, "missing target"},
		{"missing desired state hash", func(a *publish.Artifact) { a.DesiredStateSHA256 = "" }, "missing desired_state_sha256"},
		{"missing snapshot hash", func(a *publish.Artifact) { a.SnapshotSHA256 = "" }, "missing snapshot_sha256"},
		{"missing payload hash", func(a *publish.Artifact) { a.PayloadSHA256 = "" }, "missing payload_sha256"},
		{"missing published nonce", func(a *publish.Artifact) { a.PublishedNonce = "" }, "missing published_nonce"},
		{"unknown classification", func(a *publish.Artifact) { a.PlanClassification = "bogus" }, "unknown plan classification"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a := *base
			tc.mutate(&a)
			err := validateArtifactShape(&a)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}
	assert.NoError(t, validateArtifactShape(base))
}

func TestApplyRefusesDesiredSyntaxError(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	writeFile(t, dir, "default_schema = \"dbo\"\n\nschema \"dbo\" {\n")

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "apply")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyEligibleSkipsUnrelatedRecords(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// A trailing blank line and a record carrying a different nonce must not
	// change the gate: the artifact is still published and unconsumed.
	other := &publish.HistoryRecord{
		ArtifactHash:   new("beef"),
		PublishedNonce: new("someone-else-nonce"),
		Target:         new("other"),
		Outcome:        publish.OutcomeSuccess,
		Objects:        []string{},
		Timestamp:      time.Now().UTC().Format(time.RFC3339Nano),
	}
	require.NoError(t, appendHistory(filepath.Join(dir, publish.HistoryFileName), other))

	code, out, _ := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "applied 1 step(s)")
	assert.Equal(t, 2, eng.calls)
	assert.Equal(t, 1, len(eng.executed))
}

func TestApplyRefusesUnsupportedEngineLookup(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")
	old := lookupEngine
	lookupEngine = func(name string) (engine.Engine, error) {
		return nil, fmt.Errorf("unsupported engine: %s", name)
	}
	t.Cleanup(func() { lookupEngine = old })

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "unsupported engine")
}

func TestApplyRefusesUnreadableHistory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not block root")
	}
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	histPath := filepath.Join(dir, publish.HistoryFileName)
	require.NoError(t, os.Chmod(histPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(histPath, 0o644) })

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "could not read history")
	assert.Equal(t, 0, eng.calls)
}

func TestApplyEligiblePreflightRefusalDoesNotConsume(t *testing.T) {
	// A refused record with the artifact's nonce is expected at preflight
	// refusals: it must not consume the artifact ("Rerun after preflight
	// refusal is eligibility-preserving").
	dir, eng, art, artifactBytes := eligibleFixture(t, "localhost")
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomeRefused)

	code, out, _ := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "applied 1 step(s)")
	assert.Equal(t, 2, eng.calls)
	assert.Equal(t, 1, len(eng.executed))
}

func TestApplyRefusesUnreadableDesiredFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits do not block root")
	}
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	desiredPath := filepath.Join(dir, "strata.hcl")
	require.NoError(t, os.Chmod(desiredPath, 0o000))
	t.Cleanup(func() { _ = os.Chmod(desiredPath, 0o644) })

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "cannot read")
	assert.Equal(t, 0, eng.calls)
}

// multiStepSteps builds publish steps for the multi-batch execution fixture.
func multiStepSteps(objects ...string) []publish.Step {
	steps := make([]publish.Step, 0, len(objects))
	for _, obj := range objects {
		steps = append(steps, publish.Step{Object: obj, Kind: "table", Phase: "primary", Destructive: false, Reason: "test"})
	}
	return steps
}

func TestApplyExecutesApprovedPayloadInRecordedOrder(t *testing.T) {
	steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
	payload := "BATCH ONE\nGO\nBATCH TWO\nGO\nBATCH THREE"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "applied 3 step(s): dbo.first, dbo.second, dbo.third")
	assert.Equal(t, "", errOut)
	assert.Equal(t, []string{"BATCH ONE", "BATCH TWO", "BATCH THREE"}, eng.executed)
}

func TestApplyStopsAtMidBatchFailure(t *testing.T) {
	steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
	payload := "BATCH ONE\nGO\nBATCH TWO\nGO\nBATCH THREE"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH TWO" {
			return engine.BatchNone, fmt.Errorf("boom")
		}
		return engine.BatchConfirmed, nil
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 2/3 failed: dbo.second (none) — boom")
	assert.Contains(t, out, "committed 1 batch(es): dbo.first")
	assert.Contains(t, out, "1 batch(es) not attempted")
	assert.Equal(t, []string{"BATCH ONE", "BATCH TWO"}, eng.executed)
}

func TestApplyRecordsUnknownStateForInterruptedBatch(t *testing.T) {
	steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
	payload := "BATCH ONE\nGO\nBATCH TWO\nGO\nBATCH THREE"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		if batch == "BATCH TWO" {
			// The connection was lost mid-batch: the batch's commit state
			// cannot be determined — it must record unknown, never confirmed.
			return engine.BatchUnknown, fmt.Errorf("connection lost")
		}
		return engine.BatchConfirmed, nil
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 2/3 interrupted: dbo.second (unknown) — connection lost")
	assert.Contains(t, out, "committed 1 batch(es): dbo.first")
	assert.Equal(t, []string{"BATCH ONE", "BATCH TWO"}, eng.executed)
}

func TestApplyFailureOnFirstBatchReportsNoCommits(t *testing.T) {
	steps := multiStepSteps("dbo.first", "dbo.second")
	payload := "BATCH ONE\nGO\nBATCH TWO"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		return engine.BatchNone, fmt.Errorf("boom")
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 1/2 failed: dbo.first (none) — boom")
	assert.Contains(t, out, "no batches committed")
	assert.Contains(t, out, "1 batch(es) not attempted")
	assert.Equal(t, []string{"BATCH ONE"}, eng.executed)
}

func TestApplyEmptyPlanIsANoOp(t *testing.T) {
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", nil, "")

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 0, code)
	assert.Contains(t, out, "empty plan")
	assert.Equal(t, "", errOut)
	assert.Equal(t, 0, len(eng.executed))
}

func TestApplyRefusesInconsistentPayload(t *testing.T) {
	t.Run("payload with fewer batches than recorded steps", func(t *testing.T) {
		steps := multiStepSteps("dbo.first", "dbo.second")
		dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, "BATCH ONE")

		code, _, errOut := applyIn(t, dir, "localhost", "--yes")
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "inconsistent")
		assert.Equal(t, 0, len(eng.executed))
	})

	t.Run("payload with more batches than recorded steps", func(t *testing.T) {
		steps := multiStepSteps("dbo.first")
		dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, "BATCH ONE\nGO\nBATCH TWO")

		code, _, errOut := applyIn(t, dir, "localhost", "--yes")
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "inconsistent")
		assert.Equal(t, 0, len(eng.executed))
	})

	t.Run("empty payload with recorded steps", func(t *testing.T) {
		steps := multiStepSteps("dbo.first")
		dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, "")

		code, _, errOut := applyIn(t, dir, "localhost", "--yes")
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "inconsistent")
		assert.Equal(t, 0, len(eng.executed))
	})
}

func TestApplyNeverRecordsConfirmedForAFailedBatch(t *testing.T) {
	// An engine that misreports its commit state — an error alongside a
	// non-confirmed state — must never be recorded as committed.
	steps := multiStepSteps("dbo.first", "dbo.second")
	payload := "BATCH ONE\nGO\nBATCH TWO"
	dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, payload)
	eng.execBatch = func(ctx context.Context, batch string) (engine.BatchCommit, error) {
		return engine.BatchConfirmed, fmt.Errorf("misreported")
	}

	code, out, errOut := applyIn(t, dir, "localhost", "--yes")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "batch 1/2 interrupted: dbo.first (unknown)")
	assert.Contains(t, out, "no batches committed")
	assert.Equal(t, []string{"BATCH ONE"}, eng.executed)
}

func TestApplyRefusesEmptyBatchFragments(t *testing.T) {
	t.Run("trailing separator yields a trailing empty fragment", func(t *testing.T) {
		steps := multiStepSteps("dbo.first", "dbo.second")
		dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, "BATCH ONE\nGO\n")

		code, _, errOut := applyIn(t, dir, "localhost", "--yes")
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "inconsistent")
		assert.Contains(t, errOut, "batch 2 is empty")
		assert.Equal(t, 0, len(eng.executed))
	})

	t.Run("interior empty fragment", func(t *testing.T) {
		steps := multiStepSteps("dbo.first", "dbo.second", "dbo.third")
		dir, eng, _, _ := eligibleFixtureSteps(t, "localhost", steps, "BATCH ONE\nGO\n\nGO\nBATCH THREE")

		code, _, errOut := applyIn(t, dir, "localhost", "--yes")
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "inconsistent")
		assert.Contains(t, errOut, "batch 2 is empty")
		assert.Equal(t, 0, len(eng.executed))
	})
}

// assertPreflightRefusal checks the refusal contract: a refused history
// record is appended and the artifact is not consumed by the refusal.
func assertPreflightRefusal(t *testing.T, dir string, errOut, want string) {
	t.Helper()
	assert.Contains(t, errOut, want)
	b, err := os.ReadFile(filepath.Join(dir, publish.HistoryFileName))
	require.NoError(t, err)
	records, err := publish.ParseHistoryRecords(b)
	require.NoError(t, err)
	var refused, consumed int
	for _, r := range records {
		if r.Outcome == publish.OutcomeRefused {
			refused++
		}
		if r.Outcome == publish.OutcomeSuccess || r.Outcome == publish.OutcomeFailure || r.Outcome == publish.OutcomeInterrupted {
			consumed++
		}
	}
	assert.GreaterOrEqual(t, refused, 1, "a refused history record is appended")
	assert.Zero(t, consumed, "the artifact is not consumed by a refusal")
}

func TestApplyRefusesChangedIndexFilter(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, validStrataHcl)

	// The planned snapshot already carries the filtered index, so the
	// apply-time mutation below moves the filter on the SAME record:
	// every other fact of that record — and the whole rest of the
	// snapshot — stays constant, so only the filter fact can flip the
	// hash the preflight compares.
	snap := snapshotWithTarget("localhost", func(s *engine.Snapshot) {
		s.Indexes = []engine.IndexRecord{{Schema: "dbo", Table: "users", Name: "ix_users_active", Kind: "nonclustered", Keys: []string{"id"}, FilterExpression: "[active] = 1"}}
	})
	eng := &fakeEngine{name: "SQL Server", snapshot: snap}
	stubEngine(t, eng)

	fileBytes, err := os.ReadFile(filepath.Join(dir, "strata.hcl"))
	require.NoError(t, err)
	targetNonce, err := publish.FreshNonce()
	require.NoError(t, err)
	art := publish.Build(
		"SQL Server",
		"localhost",
		publish.HashBytes(fileBytes),
		snap.Hash,
		"CREATE TABLE users (id int)",
		publish.ClassificationNonDestructive,
		[]publish.Step{{Object: "dbo.users", Kind: "table", Phase: "primary", Destructive: false, Reason: "table not found in the live database"}},
		"- table not found in the live database",
		targetNonce,
	)
	artifactBytes := writeArtifact(t, dir, art)
	writeHistoryRecord(t, dir, art, artifactBytes, publish.OutcomePublished)

	eng.snapshot.Indexes[0].FilterExpression = "[active] = 1 AND [id] > 5"

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assertPreflightRefusal(t, dir, errOut, "snapshot hash mismatch")
}

func TestApplyRefusesInaccessibleDefinition(t *testing.T) {
	dir, eng, _, _ := eligibleFixture(t, "localhost")
	// A definition the login cannot read aborts the preflight read: the
	// refusal names the qualified object and nothing is consumed.
	eng.err = fmt.Errorf("view [audit].[v_events]: definition not readable — the object is encrypted or the login lacks metadata visibility")

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assertPreflightRefusal(t, dir, errOut, "[audit].[v_events]")
}

// stallingEngine never returns a snapshot: its read blocks until the caller's
// context is cancelled — a preflight read stalled past the bound.
type stallingEngine struct{}

func (stallingEngine) Name() string { return "SQL Server" }

func (stallingEngine) Snapshot(ctx context.Context, _ string) (*engine.Snapshot, error) {
	<-ctx.Done()
	return nil, fmt.Errorf("stalled read (schemas): %v", ctx.Err())
}

func (stallingEngine) ExecuteBatch(context.Context, string, string) (engine.BatchCommit, error) {
	return engine.BatchConfirmed, nil
}

func (stallingEngine) Compare(*desired.Document, *engine.Snapshot) engine.Comparison {
	return engine.Comparison{}
}

func TestApplyStalledPreflightAbortsAndReleasesLock(t *testing.T) {
	dir, _, _, _ := eligibleFixture(t, "localhost")

	oldBound := planReadBound
	planReadBound = 5 * time.Millisecond
	t.Cleanup(func() { planReadBound = oldBound })

	// The fixture already stubbed the registry; capture that stub so the
	// rerun below returns to the hermetic fake (no database), not the
	// production registry — the rerun proves the lock released and
	// preflight ran again, not that a real engine was consulted.
	fixtureLookup := lookupEngine
	lookupEngine = func(name string) (engine.Engine, error) {
		if name != "SQL Server" {
			return nil, fmt.Errorf("unsupported engine: %s", name)
		}
		return stallingEngine{}, nil
	}
	t.Cleanup(func() { lookupEngine = fixtureLookup })

	code, _, errOut := applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assertPreflightRefusal(t, dir, errOut, "stalled read")

	// The exclusive project apply lock is released on the refusal: the next
	// apply for the same target acquires it again and reaches preflight.
	lock, lockErr := acquireApplyLock(dir, "localhost")
	require.NoError(t, lockErr, "the stalled refusal released the apply lock")
	lock.release()

	lookupEngine = fixtureLookup
	code, _, errOut = applyIn(t, dir, "localhost")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "not confirmed", "the rerun passes the released lock and preflight, reaching the review gate")
}
