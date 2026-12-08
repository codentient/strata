package publish

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFreshNonceIsFresh32HexChars(t *testing.T) {
	a, err := FreshNonce()
	require.NoError(t, err)
	b, err := FreshNonce()
	require.NoError(t, err)
	assert.Len(t, a, 32)
	assert.Len(t, b, 32)
	assert.NotEqual(t, a, b)
	for _, c := range a {
		assert.True(t, (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'), "non-hex char %q", c)
	}
}

func TestHashBytesMatchesKnownDigest(t *testing.T) {
	// RFC 4648-era known digest: sha256("hello").
	assert.Equal(t, "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824", HashBytes([]byte("hello")))
}

func TestPayloadSHA256MatchesHashBytes(t *testing.T) {
	assert.Equal(t, HashBytes([]byte("SELECT 1\nGO\nSELECT 2")), PayloadSHA256("SELECT 1\nGO\nSELECT 2"))
}

func TestStepClassification(t *testing.T) {
	assert.Equal(t, ClassificationNonDestructive, Step{Destructive: false}.Classification())
	assert.Equal(t, ClassificationDestructive, Step{Destructive: true}.Classification())
}

func TestArtifactClassificationDefaultsNonDestructive(t *testing.T) {
	assert.Equal(t, ClassificationNonDestructive, (*Artifact)(nil).Classification())
	assert.Equal(t, ClassificationNonDestructive, (&Artifact{}).Classification())
	assert.Equal(t, ClassificationDestructive, (&Artifact{PlanClassification: ClassificationDestructive}).Classification())
}

func TestBuildRecomputesPayloadHashAndCarriesFacts(t *testing.T) {
	steps := []Step{{Object: "dbo.users", Kind: "table", Phase: "primary", Destructive: false, Reason: "add column"}}
	a := Build("SQL Server", "localhost", "deadbeef", "cafe", "SELECT 1\nGO\nSELECT 2", ClassificationNonDestructive, steps, "- add column", "nonce123")
	assert.Equal(t, 1, a.Version)
	assert.Equal(t, "SQL Server", a.Engine)
	assert.Equal(t, "localhost", a.Target)
	assert.Equal(t, "deadbeef", a.DesiredStateSHA256)
	assert.Equal(t, "cafe", a.SnapshotSHA256)
	assert.Equal(t, "SELECT 1\nGO\nSELECT 2", a.Payload)
	assert.Equal(t, HashBytes([]byte("SELECT 1\nGO\nSELECT 2")), a.PayloadSHA256)
	assert.Equal(t, ClassificationNonDestructive, a.PlanClassification)
	assert.Equal(t, steps, a.Steps)
	assert.Equal(t, "- add column", a.Summary)
	assert.Equal(t, "nonce123", a.PublishedNonce)
}

func TestMarshalNilArtifact(t *testing.T) {
	_, err := (*Artifact)(nil).Marshal()
	assert.Error(t, err)
}

func TestMarshalRoundTrip(t *testing.T) {
	steps := []Step{{Object: "dbo.users", Kind: "table", Phase: "primary", Destructive: false, Reason: "add column"}}
	a := Build("SQL Server", "localhost", "deadbeef", "cafe", "SELECT 1", ClassificationNonDestructive, steps, "- add column", "nonce123")
	b, err := a.Marshal()
	require.NoError(t, err)

	var decoded Artifact
	require.NoError(t, json.Unmarshal(b, &decoded))
	assert.Equal(t, a.Target, decoded.Target)
	assert.Equal(t, a.PublishedNonce, decoded.PublishedNonce)
	assert.Equal(t, a.PlanClassification, decoded.PlanClassification)
	assert.Equal(t, a.Payload, decoded.Payload)
	assert.Equal(t, a.PayloadSHA256, decoded.PayloadSHA256)
	assert.Equal(t, a.Version, decoded.Version)
	assert.Equal(t, a.Steps, decoded.Steps)
	assert.Equal(t, a.Summary, decoded.Summary)
}

func TestComposeSummaryEmptyPlan(t *testing.T) {
	assert.Equal(t, "", ComposeSummary(nil))
	assert.Equal(t, "", ComposeSummary([]Step{}))
}

func TestComposeSummaryOneLinePerStep(t *testing.T) {
	steps := []Step{{Reason: "a"}, {Reason: "b"}, {Reason: "c"}}
	assert.Equal(t, "- a\n- b\n- c", ComposeSummary(steps))
}

func TestPublicationRecordCarriesContract(t *testing.T) {
	b := []byte(`{"version":1}`)
	a := Build("SQL Server", "localhost", "deadbeef", "cafe", "SELECT 1", ClassificationNonDestructive, nil, "", "nonce123")
	ts := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r := PublicationRecord(a, b, ts)

	assert.NotNil(t, r.ArtifactHash)
	assert.Equal(t, HashBytes(b), *r.ArtifactHash)
	assert.NotNil(t, r.PublishedNonce)
	assert.Equal(t, "nonce123", *r.PublishedNonce)
	assert.NotNil(t, r.Target)
	assert.Equal(t, "localhost", *r.Target)
	assert.Equal(t, OutcomePublished, r.Outcome)
	assert.Equal(t, []string{}, r.Objects)
	assert.Nil(t, r.LastBatch)
	assert.Nil(t, r.CommitState)
	assert.Equal(t, ts.UTC().Format(time.RFC3339Nano), r.Timestamp)
}

func TestApplyRecordCarriesContract(t *testing.T) {
	hash := "sha256"
	nonce := "nonce123"
	target := "localhost"
	lastBatch := "dbo.users"
	ts := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	r := ApplyRecord(&hash, &nonce, &target, OutcomeInterrupted, []string{"dbo.users"}, &lastBatch, "unknown", ts)

	assert.Equal(t, "sha256", *r.ArtifactHash)
	assert.Equal(t, "nonce123", *r.PublishedNonce)
	assert.Equal(t, "localhost", *r.Target)
	assert.Equal(t, OutcomeInterrupted, r.Outcome)
	assert.Equal(t, []string{"dbo.users"}, r.Objects)
	assert.Equal(t, "dbo.users", *r.LastBatch)
	assert.Equal(t, "unknown", *r.CommitState)
	assert.Equal(t, ts.UTC().Format(time.RFC3339Nano), r.Timestamp)
}

func TestApplyRecordNullableContract(t *testing.T) {
	ts := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

	// A preflight refusal before the artifact was read carries nulls and
	// no last attempted batch — never an empty string or a guessed hash.
	r := ApplyRecord(nil, nil, nil, OutcomeRefused, nil, nil, "none", ts)
	assert.Nil(t, r.ArtifactHash)
	assert.Nil(t, r.PublishedNonce)
	assert.Nil(t, r.Target)
	assert.Equal(t, OutcomeRefused, r.Outcome)
	assert.Equal(t, []string{}, r.Objects)
	assert.Nil(t, r.LastBatch)
	assert.Equal(t, "none", *r.CommitState)
}

func TestValidateHistoryBytesAcceptsEmptyAndBlankFiles(t *testing.T) {
	assert.NoError(t, ValidateHistoryBytes(nil))
	assert.NoError(t, ValidateHistoryBytes([]byte{}))
	assert.NoError(t, ValidateHistoryBytes([]byte("\n\n")))
	assert.NoError(t, ValidateHistoryBytes([]byte("\n\n\n")))
}

func TestValidateHistoryBytesValidRecords(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	one := `{"artifact_hash":null,"published_nonce":null,"target":null,"outcome":"published","objects":[],"last_attempted_batch":null,"commit_state":null,"timestamp":"` + ts + `"}`
	two := `{"artifact_hash":"abc","published_nonce":"nonce","target":"localhost","outcome":"success","objects":["dbo.users"],"last_attempted_batch":"batch 1","commit_state":"confirmed","timestamp":"` + ts + `"}`
	assert.NoError(t, ValidateHistoryBytes([]byte(one+"\n"+two+"\n")))
}

func TestValidateHistoryBytesNamesDamagedLine(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	good := `{"artifact_hash":null,"published_nonce":null,"target":null,"outcome":"published","objects":[],"last_attempted_batch":null,"commit_state":null,"timestamp":"` + ts + `"}`
	err := ValidateHistoryBytes([]byte(good + "\nnot-json\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "line 2")
}

func TestValidateHistoryBytesUnknownOutcome(t *testing.T) {
	ts := time.Now().UTC().Format(time.RFC3339Nano)
	bad := `{"artifact_hash":null,"published_nonce":null,"target":null,"outcome":"teleported","objects":[],"last_attempted_batch":null,"commit_state":null,"timestamp":"` + ts + `"}`
	err := ValidateHistoryBytes([]byte(bad))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown outcome")
	assert.Contains(t, err.Error(), "teleported")
}

func TestValidateHistoryBytesUnparseableTimestamp(t *testing.T) {
	bad := `{"artifact_hash":null,"published_nonce":null,"target":null,"outcome":"published","objects":[],"last_attempted_batch":null,"commit_state":null,"timestamp":"yesterday"}`
	err := ValidateHistoryBytes([]byte(bad))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unparseable timestamp")
}

func TestComposeSummaryKeepsReasonsAsLines(t *testing.T) {
	steps := []Step{{Reason: "dependency teardown: procedure dbo.do_stuff"}, {Reason: "add column dbo.users.name"}}
	assert.Equal(t, "- dependency teardown: procedure dbo.do_stuff\n- add column dbo.users.name", ComposeSummary(steps))
}
