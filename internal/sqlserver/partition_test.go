package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func partitionFixture(t *testing.T) (*desired.Document, *engine.Snapshot) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
  column "name" {
    type = "nvarchar"
    length = 50
  }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (5)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	return doc, snap
}

func TestPartitionDerivationEmitsFunctionSchemeAndTableAttach(t *testing.T) {
	doc, snap := partitionFixture(t)
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	// The function is emitted verbatim — never altered.
	assert.Contains(t, d.SQL, "CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (5)")
	// The scheme is derived: deterministic name, PRIMARY filegroup, one
	// filegroup per partition (two partitions for one boundary).
	assert.Contains(t, d.SQL, "CREATE PARTITION SCHEME [pf_users_scheme] AS PARTITION [pf_users] TO ([PRIMARY], [PRIMARY])")
	// The table attaches to the derived scheme via its first column.
	assert.Contains(t, d.SQL, "ON [pf_users_scheme] ([id])")
	// The function is created BEFORE the table that uses it.
	fnIdx := strings.Index(d.SQL, "CREATE PARTITION FUNCTION")
	tblIdx := strings.Index(d.SQL, "CREATE TABLE")
	assert.True(t, fnIdx >= 0 && tblIdx >= 0 && fnIdx < tblIdx)
}

func TestPartitionFunctionIsReusedOnMatch(t *testing.T) {
	doc, snap := partitionFixture(t)
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "dbo", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (5)"},
	}
	snap.PartitionSchemes = []engine.PartitionSchemeRecord{
		{Schema: "dbo", Name: "pf_users_scheme", Definition: "PARTITION pf_users", NextUsedFilegroup: "PRIMARY"},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	// Reused: no function recreation.
	assert.NotContains(t, d.SQL, "CREATE PARTITION FUNCTION")
	// Reused: no scheme recreation.
	assert.NotContains(t, d.SQL, "CREATE PARTITION SCHEME")
	// The table is still attached.
	assert.Contains(t, d.SQL, "ON [pf_users_scheme]")
}

func TestPartitionFunctionReuseIsNotAppliedAcrossFunctions(t *testing.T) {
	doc, snap := partitionFixture(t)
	// A live function with the same name but a DIFFERENT definition is not reused.
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "dbo", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (10)"},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "CREATE PARTITION FUNCTION")
}

func TestPartitionDerivationRefusesInvalidDefinition(t *testing.T) {
	doc, snap := partitionFixture(t)
	doc.Tables[0].Partitioning = "range"
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "not a CREATE PARTITION FUNCTION statement")
	assert.NotContains(t, d.SQL, "CREATE TABLE")
}

func TestPartitionConsumerViolationIsRefusedWithNamedDiagnosis(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "parent" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_shared](int) AS RANGE LEFT FOR VALUES (5)"
}

table "consumer" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_shared](int) AS RANGE LEFT FOR VALUES (10)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	// The parent's change violates the consumer's declared partitioning.
	parentDelta := deltas[0]
	assert.Equal(t, OpAlter, parentDelta.Op)
	assert.Contains(t, parentDelta.Reason, "shared function")
	assert.Contains(t, parentDelta.Reason, "consumer")
}

func TestPartitionLiveConsumerWithoutDeclaredPartitioningIsExcluded(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "parent" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_shared](int) AS RANGE LEFT FOR VALUES (5)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "parent", Partitioned: true, PartitionFunction: "pf_shared", PartitionScheme: "pf_shared_scheme"},
			{Schema: "dbo", Name: "live_only", Partitioned: true, PartitionFunction: "pf_shared", PartitionScheme: "pf_shared_scheme"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "live consumer live_only has no declared partitioning")
}

func TestPartitionParseHandlesSchemaQualifiers(t *testing.T) {
	schema, name, body, ok := parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (5)")
	assert.True(t, ok)
	assert.Equal(t, "dbo", schema)
	assert.Equal(t, "pf_users", name)
	assert.True(t, strings.Contains(body, "RANGE LEFT"))

	// Unbracketed schema qualifier.
	schema, name, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION dbo.pf_users(int) AS HASH RANGE LEFT FOR VALUES (5)")
	assert.True(t, ok)
	assert.Equal(t, "dbo", schema)
	assert.Equal(t, "pf_users", name)

	// No qualifier.
	schema, name, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION pf_users(int) AS RANGE LEFT FOR VALUES (5)")
	assert.True(t, ok)
	assert.Equal(t, "dbo", schema)
	assert.Equal(t, "pf_users", name)
}

func TestPartitionParseRefusesNonFunctionStatements(t *testing.T) {
	_, _, _, ok := parsePartitionFunction("range")
	assert.False(t, ok)
	_, _, _, ok = parsePartitionFunction("")
	assert.False(t, ok)
}

func TestNextUsedStatementIsHonest(t *testing.T) {
	assert.Equal(t, "", nextUsedStatement("ps_users", ""))
	assert.Equal(t, "ALTER PARTITION SCHEME [ps_users] NEXT USED [PRIMARY]", nextUsedStatement("ps_users", "PRIMARY"))
}

func TestMatchingLiveFunctionEdgeCases(t *testing.T) {
	// Nil snapshot.
	assert.Nil(t, matchingLiveFunction(nil, "pf_users", "as range left for values (5)"))
	snap := &engine.Snapshot{Target: "localhost"}
	// Empty snapshot.
	assert.Nil(t, matchingLiveFunction(snap, "pf_users", "as range left for values (5)"))
	// Wrong function name.
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "dbo", Name: "pf_other", Definition: "AS RANGE LEFT FOR VALUES (5)"},
	}
	assert.Nil(t, matchingLiveFunction(snap, "pf_users", "as range left for values (5)"))
	// A record whose consumer-derived schema differs from the declared schema
	// still matches on name + definition — the catalog records no schema for a
	// partition function, so the record's Schema field is never a reuse key.
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "staging", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (5)"},
	}
	assert.NotNil(t, matchingLiveFunction(snap, "pf_users", "as range left for values (5)"))
	// An empty consumer-derived schema still matches on name + definition.
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (5)"},
	}
	assert.NotNil(t, matchingLiveFunction(snap, "pf_users", "as range left for values (5)"))
	// Wrong definition.
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "dbo", Name: "pf_users", Definition: "AS HASH FOR VALUES (5)"},
	}
	assert.Nil(t, matchingLiveFunction(snap, "pf_users", "as range left for values (5)"))
}

func TestMatchingLiveSchemeEdgeCases(t *testing.T) {
	assert.Nil(t, matchingLiveScheme(nil, "ps_users", "pf_users"))
	snap := &engine.Snapshot{Target: "localhost"}
	assert.Nil(t, matchingLiveScheme(snap, "ps_users", "pf_users"))
	snap.PartitionSchemes = []engine.PartitionSchemeRecord{
		{Name: "ps_users", Definition: "PARTITION pf_users"},
	}
	assert.NotNil(t, matchingLiveScheme(snap, "ps_users", "pf_users"), "schema is never attested — name + function reference is the identity")
}

func TestPartitionAttachEdgeCases(t *testing.T) {
	doc, _ := partitionFixture(t)
	// A table with no columns has no attach.
	doc.Tables[0].Columns = nil
	assert.Equal(t, "", partitionTableAttach(doc.Tables[0]))
	// A table whose first column is empty has no attach.
	doc2, _ := partitionFixture(t)
	doc2.Tables[0].Columns = []*desired.Column{{Name: ""}, {Name: "name", Type: "nvarchar"}}
	// The first non-empty column is the attach column.
	assert.Equal(t, " ON [pf_users_scheme] ([name])", partitionTableAttach(doc2.Tables[0]))
	// An invalid definition has no attach.
	doc3, _ := partitionFixture(t)
	doc3.Tables[0].Partitioning = "garbage"
	assert.Equal(t, "", partitionTableAttach(doc3.Tables[0]))
}

func TestFirstColumnNameEdgeCases(t *testing.T) {
	doc, _ := partitionFixture(t)
	assert.Equal(t, "id", firstColumnName(doc.Tables[0]))
	doc.Tables[0].Columns = nil
	assert.Equal(t, "", firstColumnName(doc.Tables[0]))
	doc.Tables[0].Columns = []*desired.Column{nil, nil}
	assert.Equal(t, "", firstColumnName(doc.Tables[0]))
}

func TestPartitionConsumerExclusionsEdgeCases(t *testing.T) {
	// Nil doc / nil parent.
	assert.Nil(t, partitionConsumerExclusions(nil, nil, nil))
	doc, _ := partitionFixture(t)
	// A parent with a non-parseable definition contributes no exclusions.
	doc.Tables[0].Partitioning = "garbage"
	assert.Nil(t, partitionConsumerExclusions(doc, &engine.Snapshot{Target: "localhost"}, doc.Tables[0]))
	// Nil snapshot with no tables in the document.
	doc2, _ := partitionFixture(t)
	doc2.Tables = doc2.Tables[:1]
	assert.Nil(t, partitionConsumerExclusions(doc2, nil, doc2.Tables[0]))
}

func TestPartitionExclusionsSkipDeclaredLiveConsumers(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "parent" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_shared](int) AS RANGE LEFT FOR VALUES (5)"
}

table "consumer" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_shared](int) AS RANGE LEFT FOR VALUES (5)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "consumer", Partitioned: true, PartitionFunction: "pf_shared", PartitionScheme: "pf_shared_scheme"}},
	}
	exclusions := partitionConsumerExclusions(doc, snap, doc.Tables[0])
	assert.Nil(t, exclusions)
}

func TestPartitionParseRefusesMalformedInput(t *testing.T) {
	// Bracketed schema with no closing bracket.
	_, _, _, ok := parsePartitionFunction("CREATE PARTITION FUNCTION [dbo(int) AS RANGE LEFT FOR VALUES (5)")
	assert.False(t, ok)
	// Bracketed name with no closing bracket.
	_, _, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION dbo.[pf_users(int) AS RANGE LEFT FOR VALUES (5)")
	assert.False(t, ok)
	// Unbracketed name with no argument list or space.
	_, _, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION pf_users")
	assert.False(t, ok)
	// Empty name: only a qualifier with no name.
	_, _, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION dbo.")
	assert.False(t, ok)
}

func TestPartitionExclusionsSkipUnparseableConsumers(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "parent" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_shared](int) AS RANGE LEFT FOR VALUES (5)"
}

table "consumer" {
  column "id" { type = "int" }
  partitioning = "garbage"
}
`))
	require.NoError(t, err)
	// The garbage-declared consumer cannot be read - it is excluded honestly.
	exclusions := partitionConsumerExclusions(doc, &engine.Snapshot{Target: "localhost"}, doc.Tables[0])
	require.NotEmpty(t, exclusions)
	assert.Contains(t, exclusions[0], "cannot be read")
}

func TestPartitionExclusionsSkipDifferentFunctionConsumers(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "parent" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_parent](int) AS RANGE LEFT FOR VALUES (5)"
}

table "consumer" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_other](int) AS RANGE LEFT FOR VALUES (5)"
}
`))
	require.NoError(t, err)
	assert.Nil(t, partitionConsumerExclusions(doc, &engine.Snapshot{Target: "localhost"}, doc.Tables[0]))
}

func TestPartitionFunctionChangeEmitsNextUsedFragments(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (10)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users", Partitioned: true, PartitionFunction: "pf_users", PartitionScheme: "pf_users_scheme"}},
		PartitionFunctions: []engine.PartitionFunctionRecord{
			{Schema: "dbo", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (5)"},
		},
		PartitionSchemes: []engine.PartitionSchemeRecord{
			{Schema: "dbo", Name: "pf_users_scheme", Definition: "PARTITION pf_users", NextUsedFilegroup: "PRIMARY"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "must change")
	assert.Contains(t, d.SQL, "ALTER PARTITION SCHEME [pf_users_scheme] NEXT USED [PRIMARY]")
}

func TestPartitionFunctionChangeRefusesSchemeWithNoNextUsed(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" { type = "int" }
  partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (10)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users", Partitioned: true, PartitionFunction: "pf_users", PartitionScheme: "pf_users_scheme"}},
		PartitionFunctions: []engine.PartitionFunctionRecord{
			{Schema: "dbo", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (5)"},
		},
		PartitionSchemes: []engine.PartitionSchemeRecord{
			{Schema: "dbo", Name: "pf_users_scheme", Definition: "PARTITION pf_users"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "has no NEXT USED")
	assert.Contains(t, d.SQL, "refused")
}

func TestPartitionParseHandlesNestedParenArgumentTypes(t *testing.T) {
	schema, name, body, ok := parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](decimal(18,2)) AS RANGE LEFT FOR VALUES (5)")
	assert.True(t, ok)
	assert.Equal(t, "dbo", schema)
	assert.Equal(t, "pf_users", name)
	assert.Equal(t, "AS RANGE LEFT FOR VALUES (5)", body)
}

func TestPartitionParseRefusesEmptyBodyAndUnbalancedParens(t *testing.T) {
	// No AS clause.
	_, _, _, ok := parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](int)")
	assert.False(t, ok)
	// Unbalanced parens.
	_, _, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](decimal(18,2) AS RANGE LEFT FOR VALUES (5)")
	assert.False(t, ok)
}

func TestSchemeReuseRequiresFunctionReference(t *testing.T) {
	// A same-derived-name scheme bound to a DIFFERENT function is not reused.
	snap := &engine.Snapshot{
		Target: "localhost",
		PartitionSchemes: []engine.PartitionSchemeRecord{
			{Schema: "dbo", Name: "pf_users_scheme", Definition: "PARTITION pf_other", NextUsedFilegroup: "PRIMARY"},
		},
	}
	assert.Nil(t, matchingLiveScheme(snap, "pf_users_scheme", "pf_users"))
}

func TestNextUsedFragmentsEdgeCases(t *testing.T) {
	fragments0, refused0 := nextUsedFragments(nil, "pf_users")
	assert.Nil(t, fragments0)
	assert.Equal(t, "", refused0)
	// No attached schemes.
	snap := &engine.Snapshot{Target: "localhost"}
	fragments, refused := nextUsedFragments(snap, "pf_users")
	assert.Nil(t, fragments)
	assert.Equal(t, "", refused)
	// A scheme attached to a different function is ignored.
	snap.PartitionSchemes = []engine.PartitionSchemeRecord{
		{Schema: "dbo", Name: "other_scheme", Definition: "PARTITION pf_other", NextUsedFilegroup: "PRIMARY"},
	}
	fragments, refused = nextUsedFragments(snap, "pf_users")
	assert.Nil(t, fragments)
	assert.Equal(t, "", refused)
}

func TestSchemeReuseDoesNotOverMatchSubstringFunctionNames(t *testing.T) {
	// "PARTITION pf_users_extra" references a function that merely contains
	// the derived name as a substring - it must NOT be reused.
	snap := &engine.Snapshot{
		Target: "localhost",
		PartitionSchemes: []engine.PartitionSchemeRecord{
			{Schema: "dbo", Name: "pf_users_scheme", Definition: "PARTITION pf_users_extra", NextUsedFilegroup: "PRIMARY"},
		},
	}
	assert.Nil(t, matchingLiveScheme(snap, "pf_users_scheme", "pf_users"))
	// The non-overlapping match still works.
	snap.PartitionSchemes[0].Definition = "PARTITION pf_users"
	assert.NotNil(t, matchingLiveScheme(snap, "pf_users_scheme", "pf_users"))
}

func TestReuseIsScopedToWhatTheSnapshotAttests(t *testing.T) {
	// The snapshot attests name + normalized body, NOT the input type.
	// A live function with the same name and body but a different input
	// type is reused - the reuse guarantee is scoped to the record.
	doc, snap := partitionFixture(t)
	snap.PartitionFunctions = []engine.PartitionFunctionRecord{
		{Schema: "dbo", Name: "pf_users", Definition: "AS RANGE LEFT FOR VALUES (5)"},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.NotContains(t, deltas[0].SQL, "CREATE PARTITION FUNCTION")
}

func TestPartitionParseRefusesEmptyNameAndBadBody(t *testing.T) {
	// Empty name after the qualifier.
	_, _, _, ok := parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[] AS RANGE LEFT FOR VALUES (5)")
	assert.False(t, ok)
	// Body that does not open with AS.
	_, _, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](int) GARBAGE FOR VALUES (5)")
	assert.False(t, ok)
}

func TestPartitionTableStatementsRefusesUncountableFunction(t *testing.T) {
	// A body carrying no FOR VALUES list (e.g. a HASH definition) cannot be
	// split into a scheme honestly — the derived scheme needs one filegroup
	// per partition, so the planner refuses rather than emit an invalid one.
	doc, _ := partitionFixture(t)
	doc.Tables[0].Partitioning = "CREATE PARTITION FUNCTION pf_users(int) AS HASH WITH (BUCKET_COUNT = 8)"
	stmts, reason := partitionTableStatements(doc.Tables[0], &engine.Snapshot{Target: "localhost"})
	assert.Nil(t, stmts)
	assert.Contains(t, reason, "cannot derive the partition count")
	assert.Contains(t, reason, "pf_users")
}

func TestPartitionTableStatementsRefusesInvalidDefinition(t *testing.T) {
	doc, _ := partitionFixture(t)
	doc.Tables[0].Partitioning = "range"
	stmts, reason := partitionTableStatements(doc.Tables[0], &engine.Snapshot{Target: "localhost"})
	assert.Nil(t, stmts)
	assert.Contains(t, reason, "not a CREATE PARTITION FUNCTION statement")
}

func TestPartitionExclusionsSkipUndeclaredOtherTables(t *testing.T) {
	// The parent is compared against tables without partitioning: skipped.
	doc, _ := partitionFixture(t)
	other, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "other" {
  column "id" { type = "int" }
}
`))
	require.NoError(t, err)
	doc.Tables = append(doc.Tables, other.Tables[0])
	assert.Nil(t, partitionConsumerExclusions(doc, &engine.Snapshot{Target: "localhost"}, doc.Tables[0]))
}

func TestNextUsedFragmentsMatchesSchemesByFunctionReference(t *testing.T) {
	// The schema of a scheme is not attestable — a live record carries an
	// empty schema and must still match by name + function reference.
	// Schemes of other functions are ignored entirely.
	snap := &engine.Snapshot{
		Target: "localhost",
		PartitionSchemes: []engine.PartitionSchemeRecord{
			{Name: "pf_users_scheme", Definition: "PARTITION pf_users", NextUsedFilegroup: "PRIMARY"},
			{Name: "pf_users_scheme", Definition: "PARTITION pf_other", NextUsedFilegroup: "PRIMARY"},
			{Schema: "dbo", Name: "pf_users_scheme", Definition: "PARTITION pf_users", NextUsedFilegroup: "PRIMARY"},
		},
	}
	fragments, refused := nextUsedFragments(snap, "pf_users")
	assert.Equal(t, "", refused)
	require.Len(t, fragments, 2)
	assert.Contains(t, fragments[0], "NEXT USED [PRIMARY]")
	assert.Contains(t, fragments[1], "NEXT USED [PRIMARY]")
}

func TestPartitionParseAcceptsTabSeparatedAS(t *testing.T) {
	// AS followed by a tab is valid whitespace — accepted.
	_, _, body, ok := parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS\tRANGE LEFT FOR VALUES (5)")
	assert.True(t, ok)
	assert.Contains(t, body, "RANGE LEFT")
	// AS followed by a non-space character is refused.
	_, _, _, ok = parsePartitionFunction("CREATE PARTITION FUNCTION [dbo].[pf_users](int) ASX RANGE LEFT FOR VALUES (5)")
	assert.False(t, ok)
}

func TestPartitionEmissionEscapesBracketColumnName(t *testing.T) {
	doc, snap := partitionFixture(t)
	doc.Tables[0].Columns = []*desired.Column{{Name: "id]x", Type: "int"}}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	// The scheme and the attach suffix both escape ].
	assert.Contains(t, d.SQL, "([id]]x])")
	assert.NotContains(t, d.SQL, "([id]x])")
}

func TestNextUsedStatementEscapesBracketFilegroup(t *testing.T) {
	assert.Equal(t, "ALTER PARTITION SCHEME [ps_users] NEXT USED [my]]group]", nextUsedStatement("ps_users", "my]group"))
}

func TestPartitionCountHashDerivation(t *testing.T) {
	// A HASH body carries its bucket count in WITH (NUMBER = N) — the partition
	// count is the bucket count, not boundaries + 1.
	count, err := partitionCount("AS HASH WITH (NUMBER = 4)")
	require.NoError(t, err)
	assert.Equal(t, 4, count)
	// The same count drives the derived scheme: one filegroup per partition.
	doc, _ := partitionFixture(t)
	doc.Tables[0].Partitioning = "CREATE PARTITION FUNCTION pf_hash(int) AS HASH WITH (NUMBER = 4)"
	stmts, reason := partitionTableStatements(doc.Tables[0], &engine.Snapshot{Target: "localhost"})
	require.Empty(t, reason)
	require.Len(t, stmts, 2)
	assert.Contains(t, stmts[1], "CREATE PARTITION SCHEME [pf_hash_scheme] AS PARTITION [pf_hash] TO ([PRIMARY], [PRIMARY], [PRIMARY], [PRIMARY])")
}

func TestPartitionCountRefusesUnreadableHashCount(t *testing.T) {
	_, err := partitionCount("CREATE PARTITION FUNCTION pf(int) AS HASH WITH (NUMBER = x)")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unreadable bucket count")
	// A HASH body without a NUMBER clause is refused, not silently defaulted.
	_, err = partitionCount("CREATE PARTITION FUNCTION pf(int) AS HASH WITH (BUCKET_COUNT = 8)")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no WITH (NUMBER")
}

func TestPartitionCountIsQuoteAware(t *testing.T) {
	// Commas inside string literals must not count as separators.
	count, err := partitionCount("AS RANGE LEFT FOR VALUES ('abc, def', '2024-01-01, 12:00:00', 20)")
	require.NoError(t, err)
	assert.Equal(t, 4, count)
	// A literal containing a paren is still one boundary.
	count, err = partitionCount("AS RANGE LEFT FOR VALUES ('(a)', 2)")
	require.NoError(t, err)
	assert.Equal(t, 3, count)
	// An escaped quote inside a literal is still one boundary.
	count, err = partitionCount("AS RANGE LEFT FOR VALUES ('a''b', 2)")
	require.NoError(t, err)
	assert.Equal(t, 3, count)
	// Empty list.
	_, err = partitionCount("AS RANGE LEFT FOR VALUES ()")
	require.Error(t, err)
	// Never closed.
	_, err = partitionCount("AS RANGE LEFT FOR VALUES (1, ")
	require.Error(t, err)
}

func TestPartitionCountFallsThroughHashToRange(t *testing.T) {
	// A non-HASH body with no VALUES list is refused rather than mistaken for HASH.
	_, err := partitionCount("AS RANGE LEFT")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no FOR VALUES list")
	// A non-HASH body goes down the RANGE path even though it mentions "number".
	count, err := partitionCount("AS RANGE LEFT FOR VALUES (10, 20)")
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}

func TestHashPartitionCountFallThrough(t *testing.T) {
	count, ok, err := hashPartitionCount("AS RANGE LEFT FOR VALUES (1, 2)")
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, 0, count)
}

func TestPartitionBoundaryLiteralRenders(t *testing.T) {
	// Numeric-looking boundaries render bare — the declared DDL carries them bare.
	assert.Equal(t, "10", partitionBoundaryLiteral("10"))
	assert.Equal(t, "1.5", partitionBoundaryLiteral("1.5"))
	assert.Equal(t, "-2", partitionBoundaryLiteral("-2"))
	// Everything else renders as a quoted SQL string literal.
	assert.Equal(t, "'abc'", partitionBoundaryLiteral("abc"))
	assert.Equal(t, "'2024-01-01 00:00:00.00'", partitionBoundaryLiteral("2024-01-01 00:00:00.00"))
	// Embedded quotes are doubled.
	assert.Equal(t, "'a''b'", partitionBoundaryLiteral("a'b"))
	// Empty renders bare — the caller takes over before emitting anything.
	assert.Equal(t, "''", partitionBoundaryLiteral(""))
	// Boundary detection is strict: a name is not a number.
	assert.False(t, isNumericBoundary("2024-01-01"))
	assert.True(t, isNumericBoundary("-1.5"))
	assert.False(t, isNumericBoundary("1.2.3"))
}

func TestPartitionCountRangeBodyWithHashLiteral(t *testing.T) {
	// A RANGE body whose VALUES list carries "hash" inside a string literal is
	// not an HASH body — the count must come from the RANGE path, not the
	// mis-routed HASH refusal.
	count, err := partitionCount("CREATE PARTITION FUNCTION pf(int) AS RANGE LEFT FOR VALUES ('hash', 2)")
	require.NoError(t, err)
	assert.Equal(t, 3, count)
}
