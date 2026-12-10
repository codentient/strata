package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func synonymFixture(t *testing.T) (*desired.Document, *engine.Snapshot) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
schema "other" {}
table "users" {
  column "id" { type = "int" }
}

table "orgs" {
  column "id" { type = "int" }
}

view "v_users" {
  body = <<BODY_END

SELECT id FROM dbo.users
BODY_END
}

synonym "s_users" {
  target = "dbo.users"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Synonyms: []engine.SynonymRecord{
			{Schema: "dbo", Name: "s_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
		},
	}
	return doc, snap
}

// An aligned declared synonym produces no delta.
func TestCompareSynonymsAlignedIsSilent(t *testing.T) {
	doc, snap := synonymFixture(t)
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Deltas)
	assert.Empty(t, result.Skipped)
	assert.Nil(t, result.Blocker)
}

// A declared synonym with no live record produces a create delta.
func TestCompareSynonymsMissingLiveProducesCreateDelta(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = nil
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	d := result.Deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Contains(t, d.Reason, "not present")
	assert.Contains(t, d.SQL, "CREATE SYNONYM [dbo].[s_users] FOR [dbo].[users]")
}

// Drift in the base object retargets the synonym as drop+create.
func TestCompareSynonymsBaseObjectDriftRetargets(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms[0].BaseObject = "orgs" // drifted
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	d := result.Deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "base object")
	assert.Contains(t, d.SQL, "DROP SYNONYM [dbo].[s_users]")
	assert.Contains(t, d.SQL, "CREATE SYNONYM [dbo].[s_users] FOR [dbo].[users]")
}

// Drift in the base schema retargets the synonym as drop+create.
func TestCompareSynonymsBaseSchemaDriftRetargets(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms[0].BaseSchema = "other" // drifted
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	d := result.Deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "base schema")
}

// A declared target in another declared schema resolves and compares against
// the live record's base schema — an aligned cross-schema target produces no delta.
func TestCompareSynonymsCrossSchemaTargetIsAligned(t *testing.T) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
schema "other" {}
table "users" {
  column "id" { type = "int" }
}

table "orgs" {
  column "id" { type = "int" }
}

synonym "s_users" {
  target = "other.orgs"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:   "localhost",
		Synonyms: []engine.SynonymRecord{{Schema: "dbo", Name: "s_users", BaseSchema: "other", BaseObject: "orgs", TargetForm: "two-part"}},
	}
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Deltas) // aligned
}

// A declared synonym targeting an unsupported three-part target is refused
// honestly before any live lookup.
func TestCompareSynonymsNonsensicalTargetIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			{Name: "s_bad", Target: "a.b.c.d"},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	assert.Contains(t, result.Deltas[0].Reason, "more than schema-qualified")
	assert.Contains(t, result.Deltas[0].SQL, "not realized")
	assert.NotContains(t, result.Deltas[0].SQL, "CREATE SYNONYM")
}

// An empty target is refused before any live lookup.
func TestCompareSynonymsEmptyTargetIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			{Name: "s_empty", Target: ""},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	assert.Contains(t, result.Deltas[0].Reason, "missing synonym target")
}

// A target containing "*/" is refused and neutralized — the reason never
// closes the comment early.
func TestCompareSynonymsRefusalNeutralizesCommentBreak(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			{Name: "s_evil", Target: "a*/b.c.d"},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	assert.Contains(t, result.Deltas[0].Reason, "a*/b.c.d")
	body := strings.TrimSuffix(strings.TrimPrefix(result.Deltas[0].SQL, "/* not realized: "), " */")
	assert.NotContains(t, body, "*/")
}

// A four-part live synonym whose name matches a declaration is a blocker —
// the plan fails naming it and no delta is rendered for it.
func TestCompareSynonymsFourPartMatchingDeclarationIsBlocked(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = []engine.SynonymRecord{
		{Schema: "dbo", Name: "s_users", BaseSchema: "other", BaseObject: "users", TargetForm: "four-part"},
	}
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Deltas)
	assert.NotNil(t, result.Blocker)
	assert.Contains(t, result.Blocker.Reason, "four-part")
	assert.Contains(t, result.Blocker.Reason, "s_users")
}

// A three-part live synonym whose name matches a declaration is ALSO a
// blocker.
func TestCompareSynonymsThreePartMatchingDeclarationIsBlocked(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = []engine.SynonymRecord{
		{Schema: "dbo", Name: "s_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "three-part"},
	}
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Deltas)
	assert.NotNil(t, result.Blocker)
	assert.Equal(t, "three-part", result.Blocker.TargetForm)
}

// A four-part live synonym whose name matches NO declaration is skipped —
// named, never retargeted, never dropped.
func TestCompareSynonymsFourPartUnmatchedIsSkipped(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = append(snap.Synonyms,
		engine.SynonymRecord{Schema: "dbo", Name: "s_foreign", BaseSchema: "otherserver", BaseObject: "users", TargetForm: "four-part"},
	)
	result := CompareSynonyms(doc, snap)
	assert.Len(t, result.Skipped, 1)
	assert.Equal(t, "s_foreign", result.Skipped[0].Name)
	assert.Equal(t, "four-part", result.Skipped[0].TargetForm)
	assert.Nil(t, result.Blocker)
	assert.Empty(t, result.Deltas)
}

// A skipped record in a different schema that shares the declared name is
// a blocker, not a skip.
func TestCompareSynonymsNameMatchedDifferentSchemaIsBlocked(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = []engine.SynonymRecord{
		{Schema: "other", Name: "s_users", BaseSchema: "other", BaseObject: "users", TargetForm: "four-part"},
	}
	result := CompareSynonyms(doc, snap)
	assert.NotNil(t, result.Blocker)
	assert.Empty(t, result.Skipped)
}

// A supported record followed by an unsupported record with the SAME name
// (different schema) still blocks — the first-match path must not hide the
// unsupported record.
func TestCompareSynonymsSameNameUnsupportedRecordIsBlocked(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = []engine.SynonymRecord{
		{Schema: "dbo", Name: "s_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
		{Schema: "other", Name: "s_users", BaseSchema: "other", BaseObject: "users", TargetForm: "four-part"},
	}
	result := CompareSynonyms(doc, snap)
	assert.NotNil(t, result.Blocker)
	assert.Equal(t, "other", result.Blocker.Schema)
	assert.Empty(t, result.Deltas)
	assert.Empty(t, result.Skipped)
}

// Deltas are emitted in declaration order, skipping the aligned.
func TestCompareSynonymsDeltasAreInDeclarationOrder(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			{Schema: "dbo", Name: "s_drift", Target: "dbo.users"},
			{Schema: "dbo", Name: "s_aligned", Target: "dbo.users"},
			{Schema: "dbo", Name: "s_missing", Target: "dbo.orgs"},
			{Schema: "dbo", Name: "s_refused", Target: "a.b.c.d"},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Synonyms: []engine.SynonymRecord{
			{Schema: "dbo", Name: "s_drift", BaseSchema: "dbo", BaseObject: "drifted", TargetForm: "two-part"},
			{Schema: "dbo", Name: "s_aligned", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
		},
	}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 3)
	assert.Equal(t, "s_drift", result.Deltas[0].Object.Name)
	assert.Equal(t, "s_missing", result.Deltas[1].Object.Name)
	assert.Equal(t, "s_refused", result.Deltas[2].Object.Name)
}

// A supported live synonym whose name matches no declaration is not
// rendered here — no delta, no skip — removals are the planner's concern.
func TestCompareSynonymsSupportedLiveOnlyIsNotRendered(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms = append(snap.Synonyms,
		engine.SynonymRecord{Schema: "dbo", Name: "s_only_live", BaseSchema: "dbo", BaseObject: "orgs", TargetForm: "two-part"},
	)
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Skipped)
	assert.Empty(t, result.Deltas)
}

// Nil entries and an empty name are refused honestly — never silently skipped.
func TestCompareSynonymsNilAndEmptyNameAreRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			nil,
			{Name: "", Target: "dbo.users"},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	assert.Contains(t, result.Deltas[0].Reason, "missing synonym name")
}

// An empty object part or empty schema part is refused before any live lookup.
func TestCompareSynonymsEmptyPartsAreRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			{Name: "s_empty_obj", Target: "dbo."},
			{Name: "s_empty_schema", Target: ".orgs"},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 2)
	assert.Contains(t, result.Deltas[0].Reason, "empty object part")
	assert.Contains(t, result.Deltas[1].Reason, "empty schema part")
}

// A one-part declared target resolves to the default schema — aligned with a
// two-part live record.
func TestCompareSynonymsOnePartTargetResolvesToDefaultSchema(t *testing.T) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" { type = "int" }
}

synonym "s_users" {
  target = "users"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Synonyms: []engine.SynonymRecord{
			{Schema: "dbo", Name: "s_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
		},
	}
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Deltas)
}

// Nil inputs produce an empty result, not a panic.
func TestCompareSynonymsNilInputs(t *testing.T) {
	assert.Empty(t, CompareSynonyms(nil, nil).Deltas)
	assert.Empty(t, CompareSynonyms(&desired.Document{DefaultSchema: "dbo"}, nil).Deltas)
}

// A drifting synonym in a drifting schema is still emitted under the
// declaration's default schema; the live record's drift never rewrites the
// declaration's schema.
func TestCompareSynonymsDriftIsDeclaredSchema(t *testing.T) {
	doc, snap := synonymFixture(t)
	snap.Synonyms[0].BaseObject = "orgs"
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	assert.Contains(t, result.Deltas[0].SQL, "CREATE SYNONYM [dbo].[s_users] FOR [dbo].[users]")
}

func TestCompareSynonymsEmptyDefaultSchemaIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "",
		Synonyms: []*desired.Synonym{
			{Name: "s", Target: "dbo.users"},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	result := CompareSynonyms(doc, snap)
	require.Len(t, result.Deltas, 1)
	assert.Contains(t, result.Deltas[0].Reason, "default_schema is required")
	assert.NotContains(t, result.Deltas[0].SQL, "CREATE SYNONYM")
}

func TestCompareSynonymsDegenerateUnmatchedIsSkipped(t *testing.T) {
	// A degenerate live record — fewer than two bracket-aware parts —
	// cannot attest a supported target and is skipped, never compared as
	// a two-part reference it is not.
	doc, snap := synonymFixture(t)
	snap.Synonyms = append(snap.Synonyms,
		engine.SynonymRecord{Schema: "dbo", Name: "s_degenerate", BaseSchema: "", BaseObject: "", TargetForm: "degenerate"},
	)
	result := CompareSynonyms(doc, snap)
	assert.Len(t, result.Skipped, 1)
	assert.Equal(t, "s_degenerate", result.Skipped[0].Name)
	assert.Equal(t, "degenerate", result.Skipped[0].TargetForm)
	assert.Nil(t, result.Blocker)
	assert.Empty(t, result.Deltas)
}

func TestCompareSynonymsDegenerateMatchedNameIsBlocked(t *testing.T) {
	// A degenerate live record whose name matches a declaration is a
	// blocker — the plan must fail naming it, never render a retarget.
	doc, snap := synonymFixture(t)
	snap.Synonyms = append(snap.Synonyms,
		engine.SynonymRecord{Schema: "dbo", Name: "s_users", BaseSchema: "", BaseObject: "", TargetForm: "degenerate"},
	)
	result := CompareSynonyms(doc, snap)
	assert.NotNil(t, result.Blocker)
	assert.Equal(t, "s_users", result.Blocker.Name)
	assert.Equal(t, "degenerate", result.Blocker.TargetForm)
	assert.Empty(t, result.Deltas)
}
