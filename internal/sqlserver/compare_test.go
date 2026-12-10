package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func tableFixture(t *testing.T) (*desired.Document, *engine.Snapshot) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
    identity = true
  }
  column "name" {
    type = "nvarchar"
    length = 50
    null = false
  }
  column "email" {
    type = "nvarchar"
    length = 255
  }
  index "IX_users_name" {
    kind = "nonclustered"
    unique = true
    columns = ["name"]
    include = ["email"]
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "users"},
		},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "users", Name: "id", Type: "int", IsIdentity: true, Nullable: false},
			{Schema: "dbo", Table: "users", Name: "name", Type: "nvarchar(50)", Nullable: false},
			{Schema: "dbo", Table: "users", Name: "email", Type: "nvarchar(255)", Nullable: true},
		},
		Indexes: []engine.IndexRecord{
			{Schema: "dbo", Table: "users", Name: "IX_users_name", Kind: "nonclustered", IsUnique: true, Keys: []string{"name"}, Included: []string{"email"}},
		},
	}
	return doc, snap
}

func TestCompareStructuralAlignedTableProducesNoDelta(t *testing.T) {
	doc, snap := tableFixture(t)
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralLiveOnlyColumnIsDropped(t *testing.T) {
	doc, snap := tableFixture(t)
	// A live-only column the declaration no longer carries.
	snap.Columns = append(snap.Columns, engine.ColumnRecord{Schema: "dbo", Table: "users", Name: "legacy", Type: "nvarchar(50)", Nullable: true})
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "DROP COLUMN [legacy]")
	assert.Contains(t, deltas[0].Reason, "column legacy removed")
}

func TestCompareStructuralMissingTableProducesCreateDelta(t *testing.T) {
	doc, _ := tableFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Equal(t, ObjectRef{Schema: "dbo", Name: "users", Kind: "table"}, d.Object)
	assert.Contains(t, d.SQL, "CREATE TABLE [dbo].[users]")
	assert.Contains(t, d.SQL, "[id] int IDENTITY")
	assert.Contains(t, d.SQL, "[name] nvarchar(50) NOT NULL")
	assert.Contains(t, d.SQL, "[email] nvarchar(255)")
	assert.Contains(t, d.SQL, "CREATE UNIQUE INDEX [IX_users_name] ON [dbo].[users]")
	assert.Contains(t, d.SQL, "INCLUDE")
	// Statements are semicolon-terminated — one leading CREATE TABLE, one
	// trailing terminator, and the index statement follows the terminator.
	assert.True(t, strings.HasSuffix(d.SQL, ";"), "delta must end with a statement terminator: %s", d.SQL)
	assert.Contains(t, d.SQL, ");\nCREATE UNIQUE INDEX")
}

func TestCompareStructuralColumnTypeDrift(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Columns[1].Type = "varchar(10)"

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "column name drifted")
	assert.Contains(t, d.Reason, "type nvarchar(50) vs live varchar(10)")
	assert.Contains(t, d.SQL, "ALTER TABLE [dbo].[users] ALTER COLUMN [name] nvarchar(50)")
}

func TestCompareStructuralColumnTypeNarrowingIsFlagged(t *testing.T) {
	// A declared int narrows the live bigint — the planner must classify this destructive.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "odds" {
  column "qty" {
    type = "int"
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "odds"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "odds", Name: "qty", Type: "bigint", Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "type narrowed")
	assert.Contains(t, deltas[0].Reason, "int vs live bigint")
}

func TestIsTypeNarrowing(t *testing.T) {
	cases := []struct {
		name     string
		declared string
		live     string
		expected bool
	}{
		{"integer narrowing", "int", "bigint", true},
		{"integer widening", "bigint", "int", false},
		{"smallint narrowing", "smallint", "int", true},
		{"character length narrowing", "varchar(20)", "varchar(50)", true},
		{"character length widening", "varchar(50)", "varchar(20)", false},
		{"decimal precision narrowing", "decimal(10,2)", "decimal(18,2)", true},
		{"decimal precision widening", "decimal(18,2)", "decimal(10,2)", false},
		{"datetime precision narrowing", "datetime2(3)", "datetime2(7)", true},
		{"datetime precision widening", "datetime2(7)", "datetime2(3)", false},
		{"character untyped widest vs typed narrowing", "varchar(20)", "varchar", true},
		{"character untyped widest vs typed widening", "varchar", "varchar(50)", false},
		{"decimal unparseable precision", "decimal(abc)", "decimal(10)", false},
		{"datetime unparseable precision", "datetime2(abc)", "datetime2(7)", false},
		{"cross-family", "int", "varchar(20)", false},
		{"unknown family", "money", "int", false},
		{"zero-precision character shrink", "varchar(0)", "varchar(50)", true},
		{"zero-precision datetime shrink", "datetime2(0)", "datetime2(7)", true},
		{"zero-precision decimal shrink", "decimal(0)", "decimal(10)", true},
		{"same type", "int", "int", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.expected, isTypeNarrowing(tc.declared, tc.live))
		})
	}
}

func TestCompareStructuralColumnNullabilityDrift(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Columns[1].Nullable = true

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "nullability false vs live true")
	assert.Contains(t, deltas[0].SQL, "ALTER TABLE [dbo].[users] ALTER COLUMN [name] nvarchar(50) NOT NULL")
}

func TestCompareStructuralColumnIdentityDrift(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Columns[0].IsIdentity = false

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "identity true vs live false")
}

func TestCompareStructuralColumnComputedDrift(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "odds" {
  column "normalized_name" {
    computed = "lower(name)"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "odds"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "odds", Name: "normalized_name", Type: "nvarchar(50)", ComputedExpression: "upper(name)"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "computed expression")
}

func TestCompareStructuralColumnSparseDrift(t *testing.T) {
	// A sparse-only column (computed columns cannot be sparse).
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "odds" {
  column "notes" {
    type = "nvarchar"
    length = 255
    sparse = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "odds"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "odds", Name: "notes", Type: "nvarchar(255)", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "sparse true vs live false")
}

func TestCompareStructuralMissingColumnProducesAddDelta(t *testing.T) {
	doc, snap := tableFixture(t)
	// remove the live column — the declared column is now missing
	snap.Columns = snap.Columns[:1]

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAdd, d.Op)
	assert.Contains(t, d.Reason, "column name missing")
	assert.Contains(t, d.Reason, "column email missing")
	assert.Contains(t, d.SQL, "ALTER TABLE [dbo].[users] ADD")
}

func TestCompareStructuralIndexMissingProducesCreateDelta(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Indexes = []engine.IndexRecord{}

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "index IX_users_name missing")
	assert.Contains(t, deltas[0].SQL, "CREATE UNIQUE INDEX [IX_users_name]")
}

func TestCompareStructuralIndexDriftProducesDropAndCreate(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Indexes[0].IsUnique = false
	snap.Indexes[0].Keys = []string{"id"}
	snap.Indexes[0].Included = nil

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "uniqueness true vs live false")
	assert.Contains(t, d.Reason, "key columns")
	assert.Contains(t, d.Reason, "included columns")
	assert.Contains(t, d.SQL, "DROP INDEX [IX_users_name] ON [dbo].[users]")
	assert.Contains(t, d.SQL, "CREATE UNIQUE INDEX [IX_users_name]")
}

func TestCompareStructuralTypeDriftProducesDropRecreate(t *testing.T) {
	doc2, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "Email" {
  base = "nvarchar"
  length = 255
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "Email", Base: "nvarchar(100)"}},
	}

	deltas := CompareStructural(doc2, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "base definition drifted")
	assert.Contains(t, d.SQL, "DROP TYPE [dbo].[Email]")
	assert.Contains(t, d.SQL, "CREATE TYPE [dbo].[Email] FROM nvarchar(255)")
}

func TestCompareStructuralMissingTypeProducesCreateDelta(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "Email" {
  base = "nvarchar"
  length = 255
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Contains(t, d.SQL, "CREATE TYPE [dbo].[Email] FROM nvarchar(255)")
}

func TestCompareStructuralAlignedTypeProducesNoDelta(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "Email" {
  base = "nvarchar"
  length = 255
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "Email", Base: "nvarchar(255)"}},
	}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralSequenceDriftRefusesUnpreservableRebuild(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_users" {
  start = 1
  minimum = 1
  maximum = 100000
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_users", Start: 100, Increment: 1, Min: 0, Max: 100000, Cycle: true},
		},
	}

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op, "a drop and re-create cannot carry allocation state, so the plan refuses")
	assert.Contains(t, d.Reason, "start 1 vs live 100")
	assert.Contains(t, d.Reason, "min 1 vs live 0")
	assert.Contains(t, d.Reason, "cycle false vs live true")
	assert.Contains(t, d.Reason, "cannot preserve the sequence's allocation state")
	assert.True(t, strings.HasPrefix(d.SQL, "/* not realized:"), "the refusal must publish no DDL")
	assert.NotContains(t, d.SQL, "DROP SEQUENCE")
}

func TestCompareStructuralAlignedSequenceProducesNoDelta(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_users" {
  start = 1
  minimum = 1
  maximum = 100000
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_users", Start: 1, Increment: 1, Min: 1, Max: 100000, Cycle: false},
		},
	}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralMissingSequenceProducesCreateDelta(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_users" {
  start = 1
  minimum = 1
  maximum = 100000
  increment = 2
  cycle = true
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}

	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Contains(t, d.SQL, "CREATE SEQUENCE [dbo].[seq_users] START WITH 1 INCREMENT BY 2 MINVALUE 1 MAXVALUE 100000 CYCLE")
}

func TestCompareStructuralNilArguments(t *testing.T) {
	assert.Nil(t, CompareStructural(nil, nil))
	doc, snap := tableFixture(t)
	assert.Nil(t, CompareStructural(nil, snap))
	assert.Nil(t, CompareStructural(doc, nil))
}

func TestCompareStructuralOrderPreserved(t *testing.T) {
	// The delta order is kind-grouped (tables, then types, then sequences)
	// even when the declaration writes the sequence first.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "s" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
table "orgs" {
  column "id" {
    type = "int"
  }
}
type "T" {
  base = "int"
  length = 0
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}

	// Every object is missing live — the order is tables, then types, then sequences.
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 3)
	assert.Equal(t, "orgs", deltas[0].Object.Name, "tables first")
	assert.Equal(t, "T", deltas[1].Object.Name, "types next")
	assert.Equal(t, "s", deltas[2].Object.Name, "sequences last")
}

func TestCompareStructuralIsCaseInsensitive(t *testing.T) {
	doc, snap := tableFixture(t)
	// live records in different case — still aligned
	snap.Tables = []engine.TableRecord{{Schema: "DBO", Name: "USERS"}}
	snap.Columns = []engine.ColumnRecord{
		{Schema: "DBO", Table: "USERS", Name: "ID", Type: "INT", IsIdentity: true, Nullable: false},
		{Schema: "DBO", Table: "USERS", Name: "NAME", Type: "NVARCHAR(50)", Nullable: false},
		{Schema: "DBO", Table: "USERS", Name: "EMAIL", Type: "NVARCHAR(255)", Nullable: true},
	}
	snap.Indexes = []engine.IndexRecord{
		{Schema: "DBO", Table: "USERS", Name: "IX_USERS_NAME", Kind: "NONCLUSTERED", IsUnique: true, Keys: []string{"name"}, Included: []string{"email"}},
	}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestObjectRefString(t *testing.T) {
	assert.Equal(t, "dbo.users", (ObjectRef{Schema: "dbo", Name: "users"}).String())
}

func TestCompareStructuralNilEntriesInDocument(t *testing.T) {
	doc := &desired.Document{DefaultSchema: "dbo", Tables: []*desired.Table{nil}, Types: []*desired.Type{nil}, Sequences: []*desired.Sequence{nil}}
	snap := &engine.Snapshot{Target: "localhost"}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralTypeWithParameterizedBaseIsNotRewrapped(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "Money" {
  base = "decimal(18,2)"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "Money", Base: "decimal(18,2)"}},
	}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralIndexIncludedOrderInsensitive(t *testing.T) {
	// Included columns are a set, not an ordered list — the declaration
	// order differs but the set is equal → aligned.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "users" {
  column "name" {
    type = "nvarchar"
    length = 50
  }
  index "IX_users_name" {
    kind = "nonclustered"
    columns = ["name"]
    include = ["a", "b"]
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "name", Type: "nvarchar(50)", Nullable: true}},
		Indexes: []engine.IndexRecord{{Schema: "dbo", Table: "users", Name: "IX_users_name", Kind: "nonclustered", Keys: []string{"name"}, Included: []string{"b", "a"}}},
	}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralMissingSequenceDeltaSQLUsesDefaultSchema(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 5
  minimum = 1
  maximum = 100
  increment = 1
  cycle = true
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "[dbo].[seq_x]")
}

func TestCompareStructuralClusteredIndexDelta(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
  }
  index "PK_users" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "CREATE UNIQUE CLUSTERED INDEX [PK_users]")
}

func TestCompareStructuralIndexKindDrift(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Indexes[0].Kind = "clustered"
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "kind nonclustered vs live clustered")
}

func TestCompareStructuralSequenceIncrementAndMaxDrift(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 2
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 4, Min: 1, Max: 200, Cycle: false},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "increment 2 vs live 4")
	assert.Contains(t, deltas[0].Reason, "max 100 vs live 200")
}

func TestCompareStructuralIndexKeyLengthMismatch(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
  }
  column "name" {
    type = "nvarchar"
    length = 50
  }
  index "IX_users" {
    kind = "nonclustered"
    columns = ["id", "name"]
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: true},
			{Schema: "dbo", Table: "users", Name: "name", Type: "nvarchar(50)", Nullable: true},
		},
		Indexes: []engine.IndexRecord{
			{Schema: "dbo", Table: "users", Name: "IX_users", Kind: "nonclustered", Keys: []string{"id"}},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "key columns id, name vs live id")
}

func TestCompareStructuralIdentityAdditionRefuses(t *testing.T) {
	doc, snap := tableFixture(t)
	// Live id is NOT identity while the declaration says it is: adding
	// identity would drop the column's row data, so the planner refuses.
	snap.Columns[0].IsIdentity = false
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "identity true vs live false")
	assert.Contains(t, d.Reason, "adding identity to an existing column would drop row data")
	assert.Contains(t, d.SQL, "not realized")
	assert.NotContains(t, d.SQL, "DROP COLUMN [id]")
	assert.NotContains(t, d.SQL, "ADD [id]")
}

func TestCompareStructuralSparseDriftRecreatesColumn(t *testing.T) {
	// A sparse-only column (computed columns cannot be sparse).
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "odds" {
  column "notes" {
    type = "nvarchar"
    length = 255
    sparse = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "odds"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "odds", Name: "notes", Type: "nvarchar(255)", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "sparse true vs live false")
	assert.Contains(t, d.SQL, "DROP COLUMN [notes]")
	assert.Contains(t, d.SQL, "ADD [notes] nvarchar(255) SPARSE")
	assert.Equal(t, OpDropRecreate, d.Op)
}

func TestCompareStructuralComputedDriftRecreatesColumn(t *testing.T) {
	// A computed-only column (computed columns cannot be sparse).
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "odds" {
  column "normalized_name" {
    computed = "lower(name)"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "odds"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "odds", Name: "normalized_name", Type: "nvarchar(50)", ComputedExpression: "upper(name)"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "computed expression")
	assert.Contains(t, d.SQL, "DROP COLUMN [normalized_name]")
	assert.Contains(t, d.SQL, "ADD [normalized_name] AS lower(name)")
}

func TestCompareStructuralComputedColumnRendersNoDataType(t *testing.T) {
	// A computed column is emitted as "name AS expression" — no data type,
	// no NULL, no sparse, no IDENTITY (SQL Server grammar).
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "odds" {
  column "normalized_name" {
    computed = "lower(name)"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "odds"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "[normalized_name] AS lower(name)")
	assert.NotContains(t, deltas[0].SQL, "nvarchar")
}

func TestCompareStructuralTemporalEnableIsAdditive(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.Tables[0].Temporal = true
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "temporal declared")
	assert.Contains(t, d.SQL, "ALTER TABLE [dbo].[users] SET (SYSTEM_VERSIONING = ON (HISTORY_TABLE = [dbo].[usersHistory]))")
	assert.NotContains(t, d.SQL, "DROP")
}

// A name containing "]" is escaped with doubling in the emitted SQL.
func TestCompareStructuralBracketedNameIsEscaped(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Schema: "dbo", Name: "users]weird", Columns: []*desired.Column{{Name: "name]with", Type: "nvarchar", Length: 50}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "[dbo].[users]]weird]")
	assert.Contains(t, deltas[0].SQL, "[name]]with]")
}

// A "*/" in a computed expression is neutralized in the refusal comment —
// the comment closes only at its own suffix.
func TestCompareStructuralCommentBreakExpressionIsNeutralized(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users", Columns: []*desired.Column{
				{Name: "x", Computed: "a*/b", Null: false, Sparse: true}, // sparse+NOT NULL is nonsensical
			}},
		},
	}
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "x", Type: "int"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	body := strings.TrimSuffix(strings.TrimPrefix(deltas[0].SQL, "/* not realized: "), " */")
	assert.NotContains(t, body, "*/")
}

func TestCompareStructuralAlignedTemporalProducesNoDelta(t *testing.T) {
	// A temporal table that is already temporal and aligned produces no
	// delta — no history-table re-creation, no drift.
	doc, snap := tableFixture(t)
	doc.Tables[0].Temporal = true
	snap.Tables[0].Temporal = true
	snap.Tables[0].TemporalHistoryTable = "usersHistory"
	snap.Tables = append(snap.Tables, engine.TableRecord{Schema: "dbo", Name: "usersHistory", Temporal: false})
	deltas := CompareStructural(doc, snap)
	assert.Empty(t, deltas)
}

// The enable delta never drops the history table — history rows are never lost.
func TestCompareStructuralTemporalEnableEmitsNoHistoryDrop(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.Tables[0].Temporal = true
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.NotContains(t, strings.ToLower(deltas[0].SQL), "drop table")
	assert.NotContains(t, strings.ToLower(deltas[0].SQL), "system_versioning = off")
}

func TestCompareStructuralTemporalRevertIsRefused(t *testing.T) {
	doc, snap := tableFixture(t)
	// live table is temporal but the declaration does not declare it
	snap.Tables[0].Temporal = true
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "disabling SYSTEM_VERSIONING is refused")
	assert.Contains(t, d.SQL, "refused")
	assert.NotContains(t, d.SQL, "SYSTEM_VERSIONING = OFF")
}

func TestCompareStructuralMissingTableRendersTemporal(t *testing.T) {
	doc, _ := tableFixture(t)
	doc.Tables[0].Temporal = true
	doc.Tables[0].Partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (5)"
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.SQL, "CREATE TABLE [dbo].[users]")
	assert.Contains(t, d.SQL, "HISTORY_TABLE = [dbo].[usersHistory]")
	assert.Contains(t, d.SQL, "CREATE PARTITION FUNCTION [dbo].[pf_users]")
	assert.Contains(t, d.SQL, "CREATE PARTITION SCHEME [pf_users_scheme]")
	assert.Contains(t, d.SQL, "ON [pf_users_scheme]")
	assert.NotContains(t, d.SQL, "CREATE TABLE [dbo].[usersHistory]")
}

func TestCompareStructuralTemporalRevertDoesNotEmitUnsafeSQL(t *testing.T) {
	// sanity: the refused direction emits no destructive SQL statement
	doc, snap := tableFixture(t)
	snap.Tables[0].Temporal = true
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	for _, stmt := range strings.Split(deltas[0].SQL, ";") {
		stmt = strings.TrimSpace(stmt)
		if stmt == "" {
			continue
		}
		assert.NotContains(t, strings.ToLower(stmt), "system_versioning = off")
	}
}

func TestCompareStructuralPartitionedEnableIsHonest(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.Tables[0].Partitioning = "CREATE PARTITION FUNCTION [dbo].[pf_users](int) AS RANGE LEFT FOR VALUES (5)"
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "partitioning declared")
	assert.Contains(t, d.SQL, "partition scheme is derived by the engine")
}

func TestCompareStructuralUnparseablePartitioningIsRefused(t *testing.T) {
	// The round-2 defect scenario: a LIVE partitioned table whose
	// declared partitioning cannot be read. The delta refuses honestly.
	doc, snap := tableFixture(t)
	doc.Tables[0].Partitioning = "range"
	snap.Tables[0].Partitioned = true
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "not a CREATE PARTITION FUNCTION statement")
	assert.NotContains(t, d.SQL, "CREATE TABLE")
	assert.NotContains(t, d.SQL, "ALTER PARTITION")
	// The live-but-unpartitioned case refuses the same way.
	doc2, snap2 := tableFixture(t)
	doc2.Tables[0].Partitioning = "range"
	deltas2 := CompareStructural(doc2, snap2)
	require.Len(t, deltas2, 1)
	assert.Contains(t, deltas2[0].Reason, "not a CREATE PARTITION FUNCTION statement")
}

func TestCompareStructuralMissingTableBadPartitioningBeatsBadColumns(t *testing.T) {
	// Missing live + a genuinely bad column (no data type) + an
	// unparseable partitioning: the partitioning diagnosis is named - the
	// column problem is NOT mentioned, pinning the parse-before-bad-checks
	// ordering.
	doc, _ := tableFixture(t)
	doc.Tables[0].Partitioning = "range"
	doc.Tables[0].Columns = append(doc.Tables[0].Columns, &desired.Column{Name: "botched"})
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "not a CREATE PARTITION FUNCTION statement")
	assert.NotContains(t, d.Reason, "no data type")
}

func TestCompareStructuralPartitionedRevertIsRefused(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Tables[0].Partitioned = true
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "partitioned; the declaration does not declare partitioning")
}

func TestCompareStructuralNilChildEntriesAreSkipped(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.Tables[0].Columns = append(doc.Tables[0].Columns, nil)
	doc.Tables[0].Indexes = append(doc.Tables[0].Indexes, nil)
	// the table is declared but missing the live index — indexes are still
	// compared and the nil child does not panic
	snap.Indexes = []engine.IndexRecord{}
	_ = CompareStructural(doc, snap)
}

func TestCompareStructuralMissingColumnOnlyProducesAddOp(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Columns = snap.Columns[:1]
	snap.Indexes = []engine.IndexRecord{}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAdd, deltas[0].Op)
}

func TestCompareStructuralMixedAddsAndDriftProducesDropRecreate(t *testing.T) {
	doc, snap := tableFixture(t)
	snap.Columns = snap.Columns[:1]       // missing name + email (adds)
	snap.Indexes[0].Keys = []string{"id"} // index drift (recreate)
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpDropRecreate, deltas[0].Op)
}

func TestCompareStructuralSequenceMissingDeltaCarriesNoASClause(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.NotContains(t, deltas[0].SQL, " AS ")
}

func TestCompareStructuralTypeWithLengthOnParameterizedBaseIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "Money" {
  base = "decimal(18,2)"
  length = 10
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "Money", Base: "decimal(18,2)"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "incompatible with parameterized base")
	assert.NotContains(t, d.Reason, "base definition drifted")
}

func TestCompareStructuralColumnWithLengthOnParameterizedTypeIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "decimal(18,2)"
    length = 10
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "c", Type: "decimal(18,2)", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "incompatible with parameterized base")
}

func TestCompareStructuralContradictoryColumnIsFlaggedAligned(t *testing.T) {
	// The live record matches every fact the declaration carries, but the
	// declaration itself is nonsensical — spec says this produces a delta.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "email" {
    computed = "lower(name)"
    identity = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "email", Type: "nvarchar(255)", Nullable: true, ComputedExpression: "lower(name)", IsIdentity: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.Contains(t, deltas[0].Reason, "computed column cannot be identity")
	assert.Contains(t, deltas[0].SQL, "not realized")
}

func TestCompareStructuralSparseAndNotNullIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "notes" {
    type = "nvarchar"
    length = 255
    sparse = true
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "notes", Type: "nvarchar(255)", Nullable: true, Sparse: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "sparse column must be nullable")
}

func TestCompareStructuralComputedAndNotNullIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    computed = "upper(name)"
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "nvarchar(10)", ComputedExpression: "upper(name)", Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "computed NOT NULL requires persisted")
}

func TestCompareStructuralMissingColumnWithComputedContradictionIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    computed = "upper(name)"
    sparse = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "t"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "computed column cannot be sparse")
}

func TestCompareStructuralSparseNullabilityDriftIsCommentOnly(t *testing.T) {
	// Sparse columns must be nullable — a not-null drift cannot be realized.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "notes" {
    type = "nvarchar"
    length = 255
    sparse = true
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "notes", Type: "nvarchar(255)", Nullable: true, Sparse: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "ALTER COLUMN")
}

func TestCompareStructuralComputedNotNullDriftIsCommentOnly(t *testing.T) {
	// A computed declaration carries no data type — an ALTER COLUMN cannot be emitted.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "normalized_name" {
    computed = "lower(name)"
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "normalized_name", Type: "nvarchar(255)", ComputedExpression: "lower(name)", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "ALTER COLUMN")
}

func TestCompareStructuralMissingTypeCarriesIncompatibleLength(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "Money" {
  base = "decimal(18,2)"
  length = 10
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "incompatible with parameterized base")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "CREATE TYPE")
}

func TestCompareStructuralComputedColumnCarryingTypeIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "decimal"
    length = 10
    computed = "lower(name)"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "decimal", ComputedExpression: "lower(name)"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "computed column cannot carry a data type")
}

func TestCompareStructuralStoredColumnWithoutTypeIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "c", Type: "int", Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "no data type declared")
}

func TestCompareStructuralSequenceSanityRefusal(t *testing.T) {
	// minimum > maximum — nonsensical even when aligned.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 10
  minimum = 20
  maximum = 1
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 10, Increment: 1, Min: 1, Max: 20, Cycle: false},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "minimum 20 must be less than maximum 1")
	assert.NotContains(t, d.SQL, "CREATE SEQUENCE")
}

func TestCompareStructuralMissingNonsensicalSequenceEmitsNoSQL(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 10
  minimum = 1
  maximum = 100
  increment = 0
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "sequence not found in the live database")
	assert.Contains(t, d.Reason, "increment must not be zero")
	assert.NotContains(t, d.SQL, "CREATE SEQUENCE")
}

func TestCompareStructuralOmittedIncrementIsNonsensical(t *testing.T) {
	// An omitted increment is offline-valid — the declaration layer keeps
	// the omission distinct from a declared zero — but at plan time the
	// comparison layer never emits a sequence without a usable increment,
	// exactly as it did before presence tracking existed.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 10
  minimum = 1
  maximum = 100
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "increment is required")
	assert.NotContains(t, d.SQL, "CREATE SEQUENCE")
}

func TestCompareStructuralSequenceStartOutsideRangeIsFlagged(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 200
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "start 200 is outside")
}

func TestCompareStructuralEmptyTableIsRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "t"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "has no columns")
	assert.NotContains(t, deltas[0].SQL, "CREATE TABLE")
}

func TestCompareStructuralEmptyIndexIsRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "id" {
    type = "int"
  }
  index "ix" {
    kind = "nonclustered"
    columns = []
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "id", Type: "int", Nullable: true}},
		Indexes: []engine.IndexRecord{{Schema: "dbo", Table: "t", Name: "ix", Kind: "nonclustered", IsUnique: false, Keys: []string{"id"}}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "has no key columns")
	assert.NotContains(t, deltas[0].SQL, "CREATE")
}

func TestCompareStructuralEmptyBaseTypeIsRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "X" {
  base = ""
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "X", Base: ""}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "no base declared")
	assert.NotContains(t, deltas[0].SQL, "CREATE TYPE")
}

func TestCompareStructuralMissingTableWithNonsensicalColumnIsRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "table not found in the live database")
	assert.Contains(t, deltas[0].Reason, "no data type declared")
	assert.NotContains(t, deltas[0].SQL, "CREATE TABLE")
}

func TestCompareStructuralNonsensicalMissingColumnIsRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = ""
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "t"}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "column c missing")
	assert.Contains(t, deltas[0].Reason, "no data type declared")
	assert.NotContains(t, deltas[0].SQL, "ADD")
}

func TestCompareStructuralComputedNullabilityDriftIsCommentOnly(t *testing.T) {
	// null defaults to true — the declaration is coherent, but a computed
	// column carries no data type to emit, so the delta is comment-only.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "normalized_name" {
    computed = "lower(name)"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "normalized_name", Type: "nvarchar(255)", ComputedExpression: "lower(name)", Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.NotContains(t, deltas[0].SQL, "ALTER COLUMN")
	assert.Contains(t, deltas[0].SQL, "not realized")
}

func TestCompareStructuralSparseTypeDriftIsCommentOnly(t *testing.T) {
	// Sparse parity — sparse must be re-declared SPARSE; an ALTER re-creating
	// the column would silently downgrade it. Comment-only instead.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "notes" {
    type = "nvarchar"
    length = 100
    sparse = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "notes", Type: "nvarchar(255)", Nullable: true, Sparse: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "type narrowed: nvarchar(100) vs live nvarchar(255)")
	assert.NotContains(t, deltas[0].SQL, "ALTER COLUMN")
	assert.Contains(t, deltas[0].SQL, "not realized")
}

func TestCompareStructuralRefusalEmptyTableName(t *testing.T) {
	doc, snap := tableFixture(t)
	// A table whose name is empty is refused before any emission — no
	// CREATE statement is emitted, and the reason carries no live SQL.
	doc.Tables[0].Name = ""
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "name is required")
	assert.NotContains(t, d.SQL, "CREATE TABLE")
	assert.Contains(t, d.SQL, "not realized")
}

func TestCompareStructuralRefusalEmptyColumnNameInMissingLiveTable(t *testing.T) {
	// An empty-named column in a table missing live is refused, not
	// emitted — the column never reaches the CREATE statement.
	doc, _ := tableFixture(t)
	doc.Tables[0].Columns[1].Name = ""
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "name is required")
	assert.NotContains(t, d.SQL, "CREATE TABLE")
}

func TestCompareStructuralRefusalEmptyColumnNameInDriftPath(t *testing.T) {
	// A column that is missing live but whose name is empty is refused
	// in the drift path — the live record matches, but the declaration
	// is still nonsensical.
	doc, snap := tableFixture(t)
	snap.Columns[1].Name = "" // live column shares the empty name
	doc.Tables[0].Columns[1].Name = ""
	deltas := CompareStructural(doc, snap)
	// The drift path refuses: no ALTER TABLE is emitted, and the reason
	// carries the empty-name diagnostic.
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "ALTER TABLE")
		if strings.Contains(d.Reason, "name is required") {
			found = true
		}
	}
	assert.True(t, found, "expected an empty-name refusal")
}

func TestCompareStructuralRefusalEmptyIndexNameInDriftPath(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.Tables[0].Indexes[0].Name = ""
	snap.Indexes[0].Name = ""
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE INDEX")
		if strings.Contains(d.Reason, "index name is required") {
			found = true
		}
	}
	assert.True(t, found, "expected an index-name refusal")
}

func TestCompareStructuralEmptyDefaultSchemaIsRefused(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.DefaultSchema = ""
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "default_schema is required")
	assert.NotContains(t, deltas[0].SQL, "CREATE TABLE")
	assert.NotContains(t, deltas[0].SQL, "ALTER TABLE")
}

func TestCompareStructuralRefusalIndexWithEmptyKeyColumn(t *testing.T) {
	// An index whose key-column list carries an empty entry is refused in
	// the missing-live table path — no CREATE INDEX is emitted.
	doc, _ := tableFixture(t)
	doc.Tables[0].Indexes[0].Columns = []string{""}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "empty key column")
	assert.NotContains(t, d.SQL, "CREATE INDEX")
}

func TestCompareStructuralRefusalIndexWithEmptyIncludedColumn(t *testing.T) {
	doc, _ := tableFixture(t)
	doc.Tables[0].Indexes[0].Included = []string{""}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "empty included column")
	assert.NotContains(t, d.SQL, "CREATE INDEX")
}

func TestCompareStructuralRefusalIndexWithEmptyKeyColumnDriftPath(t *testing.T) {
	doc, snap := tableFixture(t)
	doc.Tables[0].Indexes[0].Columns = []string{""}
	deltas := CompareStructural(doc, snap)
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE INDEX")
		if strings.Contains(d.Reason, "empty key column") {
			found = true
		}
	}
	assert.True(t, found, "expected an empty-key-column refusal")
}

func TestCompareStructuralTypeWithUDTBaseAndLengthIsFlagged(t *testing.T) {
	// A length on a user-defined type base is nonsensical — refused, no CREATE.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "myudt" {
  base = "int"
}
type "Money" {
  base = "myudt"
  length = 10
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "Money", Base: "myudt"}},
	}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	// the Money delta refuses — no CREATE TYPE is emitted
	found := false
	for _, d := range deltas {
		if d.Object.Name == "Money" {
			found = true
			assert.NotContains(t, d.SQL, "CREATE TYPE")
			assert.Contains(t, d.Reason, "incompatible")
		}
	}
	assert.True(t, found)
}

func TestCompareStructuralColumnWithUDTBaseAndLengthIsFlagged(t *testing.T) {
	// A length on a user-defined type base for a stored column is refused — no
	// CREATE TABLE is emitted.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "myudt" {
  base = "int"
}
table "t" {
  column "c" {
    type = "myudt"
    length = 10
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE TABLE")
	}
}

func TestCompareStructuralColumnWithNoParameterBuiltInAndLengthIsFlagged(t *testing.T) {
	// A length on a no-parameter built-in is nonsensical — refused.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "int"
    length = 10
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE TABLE")
	}
}

func TestCompareStructuralSingleParameterBuiltInWithLengthIsEmitted(t *testing.T) {
	// A bare single-parameter built-in carrying a length fact is lifted to the
	// parameterized form — the emission carries the length.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "nvarchar"
    length = 50
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	assert.Contains(t, deltas[0].SQL, "nvarchar(50)")
}

func TestCompareStructuralEmptyKindIndexIsRefused(t *testing.T) {
	// An index with an empty kind is refused before any emission — no CREATE INDEX.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "int"
  }
  index "ix" {
    kind = ""
    columns = ["c"]
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "c", Type: "int", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE INDEX")
		if strings.Contains(d.Reason, "empty kind") {
			found = true
		}
	}
	assert.True(t, found, "expected an empty-kind refusal")
}

func TestCompareStructuralRefusalOptionalPrecisionBuiltInWithLength(t *testing.T) {
	// An optional precision built-in (time, float, datetime2, datetimeoffset)
	// cannot be expressed through the length fact — refused, no emission.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "time"
    length = 7
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE TABLE")
	}
}

func TestCompareStructuralRefusalSchemaQualifiedBuiltInWithLength(t *testing.T) {
	// A schema-qualified built-in with a length is refused at the comparison
	// layer — never silently rewritten.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "dbo.varchar"
    length = 50
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE TABLE")
		assert.NotContains(t, d.SQL, "varchar(50)")
	}
}

func TestCompareStructuralRefusalEmptySchemaQualifiedBuiltInWithLength(t *testing.T) {
	// An empty schema qualifier with a built-in inner name is refused at the
	// comparison layer — never silently rewritten to varchar(50).
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = ".varchar"
    length = 50
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.NotEmpty(t, deltas)
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "varchar(50)")
		assert.NotContains(t, d.SQL, "CREATE TABLE")
	}
}

func TestCompareStructuralIdentityNullableIsFlagged(t *testing.T) {
	// An explicit null = true on an identity column contradicts SQL Server —
	// refused as declared, never silently reinterpreted.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "id" {
    type = "int"
    identity = true
    null = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "id", Type: "int", Nullable: false, IsIdentity: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "identity column cannot be nullable")
}

func TestCompareStructuralIdentityColumnAligned(t *testing.T) {
	// An identity column declared with no explicit null renders not-null by
	// construction; its live facts (not-null identity) align.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "id" {
    type = "int"
    identity = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "id", Type: "int", Nullable: false, IsIdentity: true}},
	}
	assert.Empty(t, CompareStructural(doc, snap))
}

func TestCompareStructuralIndexConstraintNameCollisionIsRefused(t *testing.T) {
	// A declared index whose name matches a declared constraint on the same
	// table collides with the constraint's backing index — refuse at plan
	// time instead of emitting a guaranteed-failing CREATE INDEX.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
    identity = true
  }
  constraint "users_pk" {
    kind = "primary key"
    columns = ["id"]
  }
  index "users_pk" {
    kind = "nonclustered"
    columns = ["id"]
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: false, IsIdentity: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "collides with a declared constraint")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "CREATE INDEX")
}

func TestCompareStructuralCollationDriftAltersInPlace(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "nvarchar(50)", Collation: "Latin1_General_100_CI_AI", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "collation Latin1_General_100_CI_AS vs live Latin1_General_100_CI_AI")
	assert.Contains(t, deltas[0].SQL, "ALTER COLUMN [x] nvarchar(50) COLLATE Latin1_General_100_CI_AS NULL")
	assert.NotContains(t, deltas[0].SQL, "DROP COLUMN")
}

func TestCompareStructuralCollationAlignedAndCarried(t *testing.T) {
	// An aligned collation (case-insensitive) plus a widening type drift:
	// the in-place ALTER carries the declared collation.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "nvarchar"
    length = 100
    collation = "latin1_general_100_ci_as"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "nvarchar(50)", Collation: "Latin1_General_100_CI_AS", Nullable: true}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "type nvarchar(100) vs live nvarchar(50)")
	assert.Contains(t, deltas[0].SQL, "ALTER COLUMN [x] nvarchar(100) COLLATE latin1_general_100_ci_as NULL")

	// Omitted collation on a rebuild carries the live one forward.
	docOmitted, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "nvarchar"
    length = 100
  }
}
`))
	require.NoError(t, err)
	deltas = CompareStructural(docOmitted, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "ALTER COLUMN [x] nvarchar(100) COLLATE Latin1_General_100_CI_AS NULL")
}

func TestCompareStructuralIdentityFactChangeRefuses(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "int"
    identity = true
    identity_seed = 20
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "int", IsIdentity: true, IdentitySeed: 10, IdentityIncrement: 5, Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "changing identity seed/increment on an existing identity column would drop row data")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "DROP COLUMN")
}

func TestCompareStructuralIdentityRemovalRefuses(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "int"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "int", IsIdentity: true, IdentitySeed: 10, IdentityIncrement: 5, Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "removing identity from an existing identity column would drop row data")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "DROP COLUMN")
}

func TestCompareStructuralPersistedDriftRecreatesWithPersisted(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    computed = "lower(name)"
    persisted = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "nvarchar(50)", ComputedExpression: "lower(name)", Persisted: true, Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "persisted false vs live true")
	assert.Contains(t, deltas[0].SQL, "DROP COLUMN [x]")
	assert.Contains(t, deltas[0].SQL, "ADD [x] AS lower(name)")
	assert.NotContains(t, deltas[0].SQL, "PERSISTED")
}

func TestCompareStructuralCreateEmitsColumnFidelity(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "nvarchar"
    length = 50
    collation = "Latin1_General_100_CI_AS"
  }
  column "id" {
    type = "int"
    identity = true
    identity_seed = 100
    identity_increment = 5
  }
  column "dbl" {
    computed = "id*2"
    persisted = true
    null = false
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "COLLATE Latin1_General_100_CI_AS")
	assert.Contains(t, deltas[0].SQL, "IDENTITY(100,5)")
	assert.Contains(t, deltas[0].SQL, "AS id*2 PERSISTED NOT NULL")
}

func TestCompareStructuralComputedNotNullWithPersistedAllowed(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    computed = "upper(name)"
    null = false
    persisted = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "nvarchar(10)", ComputedExpression: "upper(name)", Nullable: false, Persisted: true}},
	}
	deltas := CompareStructural(doc, snap)
	assert.Empty(t, deltas)
}

func TestFoldComputedExpression(t *testing.T) {
	cases := []struct {
		declared string
		live     string
		equal    bool
	}{
		{"id*2", "([id]*(2))", true},
		{"a + b * c", "((a+(b*c)))", true},
		{"a+b*c", "(a+b)*c", false},
		{"(a+b)*c", "((a+b)*c)", true},
		{"(a-b)-c", "((a-b)-c)", true},
		{"a-(b+c)", "(a-(b+c))", true},
		{"a-(b+c)", "((a-b)+c)", false},
		{"lower(name)", "lower([name])", true},
		{"CASE WHEN a > 1 THEN 1 ELSE 2 END", "(case when [a]>(1) then (1) else (2) end)", true},
		{"x = '[a]'", "x='[a]'", true},
	}
	for _, c := range cases {
		assert.Equal(t, c.equal, foldComputedExpression(c.declared) == foldComputedExpression(c.live),
			"%s vs %s", c.declared, c.live)
	}
}

func TestCompareStructuralComputedNormalizationSuppressesFalseDrift(t *testing.T) {
	// The catalog stores the normalized definition; a declared expression
	// that means the same thing must not report drift.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    computed = "id*2"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "int", ComputedExpression: "([id]*(2))", Nullable: true}},
	}
	assert.Empty(t, CompareStructural(doc, snap))

	// A precedence difference is a real change and still reports drift.
	doc2, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    computed = "a+b*c"
  }
}
`))
	require.NoError(t, err)
	snap.Columns[0].ComputedExpression = "(a+b)*c"
	deltas := CompareStructural(doc2, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "computed expression")
}

func TestFoldComputedExpressionEdgeForms(t *testing.T) {
	cases := []struct {
		declared string
		live     string
		equal    bool
	}{
		// A comparison binds looser than +: the server's operand parentheses
		// around (a+b) before > are noise.
		{"(a+b)>c", "a+b>c", true},
		// A string literal's parentheses are data: the group scanner and the
		// precedence scanner must skip them.
		{"(a='(')+b", "((a='(')+b)", true},
		{"concat('(', a)", "concat('(',[a])", true},
		// A call's argument parentheses carry no top-level operator, so the
		// group has nothing to strip.
		{"f(g(h))", "F(G(H))", true},
	}
	for _, c := range cases {
		assert.Equal(t, c.equal, foldComputedExpression(c.declared) == foldComputedExpression(c.live),
			"%s vs %s", c.declared, c.live)
	}
	// Unbalanced parentheses fold to themselves rather than panicking.
	assert.Equal(t, "a+(b", foldComputedExpression("a+(b"))
	assert.Equal(t, "a)", foldComputedExpression("(a))"))
}

func TestCompareStructuralIdentityIncrementDriftRefuses(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "x" {
    type = "int"
    identity = true
    identity_increment = -5
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "t"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "t", Name: "x", Type: "int", IsIdentity: true, IdentitySeed: 10, IdentityIncrement: 5, Nullable: false}},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "identity increment -5 vs live 5")
	assert.Contains(t, deltas[0].Reason, "would drop row data")
}

func TestCompareStructuralIdentityTypeDriftRefuses(t *testing.T) {
	// Identity is aligned but the type drifts: the in-place ALTER SQL Server
	// allows fails whenever a dependent object accesses the column (live
	// Msg 4922), and drop-and-add would destroy row data, so the planner
	// refuses with a typed reason.
	doc, snap := tableFixture(t)
	snap.Columns[0].Type = "bigint"
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "changing an existing identity column is refused")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "DROP COLUMN [id]")
	assert.NotContains(t, deltas[0].SQL, "ADD [id]")
}

func TestCompareStructuralComputedNotnullOmissionAligned(t *testing.T) {
	// Declaring a computed NOT NULL column without persisted: the live
	// column's persistence resolves the contradiction, so omission stays
	// aligned instead of inventing a problem or a false drift.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"

table "events" {
  column "id" {
    type = "int"
  }
  column "total" {
    computed = "id * 2"
    null = false
  }
}`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "id", Type: "int", Nullable: true},
			{Schema: "dbo", Table: "events", Name: "total", Type: "int", ComputedExpression: "id * 2", Nullable: false, Persisted: true},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Empty(t, deltas, "omitted persisted on a computed NOT NULL column: %+v", deltas)
}

func TestColumnDefinitionLiveIdentitySeedZero(t *testing.T) {
	// A declared seed of 0 is real and emitted as-is; omitted seed and
	// increment fall back to SQL Server's (1,1) defaults on create.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"

table "events" {
  column "id" {
    type = "int"
  }
}`))
	require.NoError(t, err)
	zero := 0
	five := 5
	col := &desired.Column{Name: "id", Type: "int", Identity: true, Null: true, IdentitySeed: &zero, IdentityIncrement: &five}
	assert.Contains(t, columnDefinitionLive(col, doc, nil), "IDENTITY(0,5)")
	col.IdentitySeed = nil
	col.IdentityIncrement = nil
	assert.Contains(t, columnDefinitionLive(col, doc, nil), "IDENTITY")
	assert.NotContains(t, columnDefinitionLive(col, doc, nil), "IDENTITY(0")
}

func TestFoldComputedExpressionAdditions(t *testing.T) {
	// Comments outside literals are noise.
	assert.Equal(t, foldComputedExpression("a + b"), foldComputedExpression("a + /* noise */ b"))
	assert.Equal(t, foldComputedExpression("a + b"), foldComputedExpression("a+--x\nb"))
	// Bitwise ops share one left-associative precedence level with + and -
	// (live-probed: (5|2)&3=3, 1&2|4=4, 1&2^3=3, 2+1&4=0).
	assert.Equal(t, foldComputedExpression("a|b+c"), foldComputedExpression("(a|b)+c"))
	assert.Equal(t, foldComputedExpression("(a+b)|c"), foldComputedExpression("((a+b)|c)"))
	assert.Equal(t, foldComputedExpression("(a|b)^c"), foldComputedExpression("a|b^c"))
	assert.Equal(t, foldComputedExpression("a+(b+c)"), foldComputedExpression("(a+(b+c))"))
	// Redundant operand parentheses are noise, and the outer pair is stripped
	// only when it truly wraps the whole expression.
	assert.Equal(t, foldComputedExpression("(a)*(b)"), foldComputedExpression("a*b"))
	assert.Equal(t, foldComputedExpression("(a)+(b)"), foldComputedExpression("a+b"))
	// An "as" inside a bracketed identifier is not the cast's AS keyword.
	assert.Equal(t, foldComputedExpression("convert(int,as)"), foldComputedExpression("cast([as] as int)"))
	// A declared CAST folds to the CONVERT form the catalog stores.
	assert.Equal(t, foldComputedExpression("convert(int,a)"), foldComputedExpression("cast(a as int)"))
	assert.Equal(t, foldComputedExpression("convert(int,a)+1"), foldComputedExpression("cast(a as int) + 1"))
	// A literal "]" inside a delimited identifier never folds alike to one
	// without: the doubled bracket becomes a sentinel.
	assert.NotEqual(t, foldComputedExpression("ab"), foldComputedExpression("a]]b"))
	assert.Equal(t, foldComputedExpression("a]]b"), foldComputedExpression("[a]]b]"))
}

func TestCompareStructuralCollationCarriesThroughRebuild(t *testing.T) {
	// An unrelated change rebuilds the column; the collation the declaration
	// omits is preserved from the live column instead of being dropped.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "events" {
  column "name" {
    type   = "nvarchar"
    length = 60
  }
}`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "name", Type: "nvarchar(50)", Collation: "Latin1_General_100_CI_AS", Nullable: true},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "COLLATE Latin1_General_100_CI_AS")
	assert.Contains(t, deltas[0].SQL, "60")
}

func TestCompareStructuralIdentitySeedDriftRefuses(t *testing.T) {
	// A declared seed differing from a live identity column's is refused:
	// realizing it would drop the column's row data.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "events" {
  column "id" {
    type          = "int"
    identity      = true
    identity_seed = 20
  }
}`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "id", Type: "int", Nullable: false, IsIdentity: true, IdentitySeed: 10, IdentityIncrement: 5},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "changing identity seed/increment on an existing identity column would drop row data")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "DROP COLUMN [id]")
}

func TestCompareStructuralPersistedDifferenceDrifts(t *testing.T) {
	// An explicit persistence flag differing from the live column drifts and
	// rebuilds with the declared persistence.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "events" {
  column "id" {
    type = "int"
  }
  column "total" {
    computed  = "id * 2"
    persisted = true
  }
}`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "id", Type: "int", Nullable: true},
			{Schema: "dbo", Table: "events", Name: "total", Type: "int", ComputedExpression: "id * 2", Nullable: true, Persisted: false},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "AS id * 2 PERSISTED")
}

func TestCompareStructuralPersistedCarriesThroughRebuild(t *testing.T) {
	// A computed column whose persistence the declaration omits keeps the
	// live column's PERSISTED when the expression is re-declared differently
	// enough to rebuild it.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "events" {
  column "id" {
    type = "int"
  }
  column "total" {
    computed = "id*3"
  }
}`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "id", Type: "int", Nullable: true},
			{Schema: "dbo", Table: "events", Name: "total", Type: "int", ComputedExpression: "id*2", Nullable: true, Persisted: true},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "AS id*3 PERSISTED")
}

func TestFoldCastSpacedAndCommentSafe(t *testing.T) {
	// Whitespace between cast and its parenthesis is legal T-SQL, and a
	// comment carrying punctuation before the cast must not desync the
	// scanners: both still rewrite to the catalog's CONVERT form.
	assert.Equal(t, foldComputedExpression("convert(int,a)"), foldComputedExpression("cast (a as int)"))
	assert.Equal(t, foldComputedExpression("convert(int,a)"), foldComputedExpression("/* ' */ cast(a as int)"))
	assert.Equal(t, foldComputedExpression("convert(int,a)+1"), foldComputedExpression("-- ' )\n cast (a as int) + 1"))
}

func TestFoldBracketCommentSyntax(t *testing.T) {
	// Comment syntax inside a bracketed identifier is part of the name, not a
	// comment: both sides keep it, and two different pathological names stay
	// distinct.
	assert.Equal(t, foldComputedExpression("[a--b]*2"), foldComputedExpression("(([a--b]*(2)))"))
	assert.NotEqual(t, foldComputedExpression("[a--b]*2"), foldComputedExpression("[a--c]*3"))
}

func TestCompareStructuralSparseRebuildCarriesLiveCollation(t *testing.T) {
	// A sparse drift rebuilds the stored column; the collation the declaration
	// omits is carried from the live column into the rebuilt definition.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "events" {
  column "note" {
    type   = "nvarchar"
    length = 50
    sparse = true
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "note", Type: "nvarchar(50)", Collation: "Latin1_General_100_CI_AS", Nullable: true},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "SPARSE")
	assert.Contains(t, deltas[0].SQL, "COLLATE Latin1_General_100_CI_AS")
}

func TestFoldCallParens(t *testing.T) {
	// A single-argument call keeps its parentheses: f(x) is not the bare
	// identifier fx, so the fold stays injective on call structure.
	assert.NotEqual(t, foldComputedExpression("lower(name)"), foldComputedExpression("lowername"))
	assert.Equal(t, foldComputedExpression("lower(name)"), foldComputedExpression("([lower]([name]))"))
}

func TestFoldQuoteBracketDesync(t *testing.T) {
	// A quote inside a bracketed identifier and a bracket inside a string
	// literal must not desync the comment and AS scanners.
	assert.Equal(t, foldComputedExpression("[a'b]*2"), foldComputedExpression("([a'b]*(2))"))
	assert.Equal(t, foldComputedExpression("convert(int,a'b)"), foldComputedExpression("cast([a'b] as int)"))
	// A literal '[' inside a delimited identifier is part of the name and
	// must not collapse into a different name.
	assert.NotEqual(t, foldComputedExpression("[a[b]*2"), foldComputedExpression("[ab]*2"))
	assert.Equal(t, foldComputedExpression("[a[b]*2"), foldComputedExpression("([a[b]*(2))"))
	// A bracketed identifier named after a query-clause keyword is not that
	// keyword, and a "cast" inside brackets is not a CAST to rewrite.
	assert.NotEqual(t, foldComputedExpression("[top](x)"), foldComputedExpression("[topx]"))
	assert.NotEqual(t, foldComputedExpression("[cast(x as int)]"), foldComputedExpression("cast(x as int)"))
	assert.NotEqual(t, foldComputedExpression("[by](x)"), foldComputedExpression("[byx]"))
}

func TestCompareStructuralCollationCarryStopsAtNonCharacterType(t *testing.T) {
	// A character-to-integer type change with the collation omitted must not
	// carry the live collation onto a non-character type: SQL Server's column
	// grammar applies COLLATE only to character types.
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
table "events" {
  column "note" {
    type = "int"
  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "note", Type: "nvarchar(50)", Collation: "Latin1_General_100_CI_AS", Nullable: true},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "ALTER COLUMN [note] int NULL")
	assert.NotContains(t, deltas[0].SQL, "COLLATE")
}

func indexTableHcl(keyDirections, filter string) string {
	dirAttr, filterAttr := "", ""
	if keyDirections != "" {
		dirAttr = "\n    key_directions = [\"" + keyDirections + "\"]"
	}
	if filter != "" {
		filterAttr = "\n    filter = \"" + filter + "\""
	}
	return `default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" {
    type = "int"
  }
  column "name" {
    type = "nvarchar"
    length = 50
  }
  column "active" {
    type = "int"
  }
  index "ix_name" {
    kind = "nonclustered"
    columns = ["name"]` + dirAttr + filterAttr + `
  }
}
`
}

func indexSnap(dirs []string, filter string, unique bool) *engine.Snapshot {
	return &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: true},
			{Schema: "dbo", Table: "users", Name: "name", Type: "nvarchar(50)", Nullable: true},
			{Schema: "dbo", Table: "users", Name: "active", Type: "int", Nullable: true},
		},
		Indexes: []engine.IndexRecord{
			{Schema: "dbo", Table: "users", Name: "ix_name", Kind: "nonclustered", Keys: []string{"name"}, KeyDirections: dirs, IsUnique: unique, FilterExpression: filter},
		},
	}
}

func TestCompareStructuralIndexDirectionDrift(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(indexTableHcl("desc", "")))
	require.NoError(t, err)
	deltas := CompareStructural(doc, indexSnap([]string{"asc"}, "", false))
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "[name] DESC")
	assert.Contains(t, deltas[0].Reason, "key direction")
}

func TestCompareStructuralIndexFilterDrift(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(indexTableHcl("", "active = 1")))
	require.NoError(t, err)
	deltas := CompareStructural(doc, indexSnap([]string{"asc"}, "active = 0", false))
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "WHERE active = 1")
	assert.Contains(t, deltas[0].Reason, "filter")
}

func TestCompareStructuralIndexRebuildCarriesOmittedFacts(t *testing.T) {
	// A uniqueness flip rebuilds the index: the omitted key direction and
	// filter carry over from the live index instead of falling back to
	// SQL Server defaults.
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
  column "active" {
    type = "int"
  }
  index "ix_name" {
    kind = "nonclustered"
    unique = true
    columns = ["name"]
  }
}
`))
	require.NoError(t, err)
	deltas := CompareStructural(doc, indexSnap([]string{"desc"}, "active = 1", false))
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "DROP INDEX [ix_name]")
	assert.Contains(t, deltas[0].SQL, "CREATE UNIQUE INDEX [ix_name]")
	assert.Contains(t, deltas[0].SQL, "[name] DESC")
	assert.Contains(t, deltas[0].SQL, "WHERE active = 1")
}

func TestCompareStructuralIndexOmittedFactsAreNoDrift(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(indexTableHcl("", "")))
	require.NoError(t, err)
	assert.Empty(t, CompareStructural(doc, indexSnap([]string{"desc"}, "active = 1", false)))
}

func TestCompareStructuralIndexKeyChangeCarriesFilterOnly(t *testing.T) {
	// The key columns changed, so a live direction is not position-mappable;
	// the expression-level filter still carries.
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
  column "active" {
    type = "int"
  }
  index "ix_name" {
    kind = "nonclustered"
    unique = true
    columns = ["name", "id"]
  }
}
`))
	require.NoError(t, err)
	deltas := CompareStructural(doc, indexSnap([]string{"desc"}, "active = 1", false))
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "([name], [id])")
	assert.Contains(t, deltas[0].SQL, "WHERE active = 1")
	assert.NotContains(t, deltas[0].SQL, "DESC")
}

func TestCompareStructuralIndexUnmappableDirectionRefuses(t *testing.T) {
	// The live snapshot carries no direction for the key: the omitted
	// direction cannot be proved, so the plan refuses naming the index
	// instead of emitting an unfiltered ascending rebuild.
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
  column "active" {
    type = "int"
  }
  index "ix_name" {
    kind = "nonclustered"
    unique = true
    columns = ["name"]
  }
}
`))
	require.NoError(t, err)
	deltas := CompareStructural(doc, indexSnap(nil, "active = 1", false))
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "cannot be preserved")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "DROP INDEX")
}

func seqDoc(t *testing.T, body string) *desired.Document {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 1
  minimum = 1
  maximum = 1000
  increment = 1
  cycle = false
`+body+`}
`))
	require.NoError(t, err)
	return doc
}

func TestCompareStructuralSequenceTypeChangeRefuses(t *testing.T) {
	doc := seqDoc(t, "  data_type = \"decimal(19,0)\"\n")
	issued := int64(8)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 3, Min: 1, Max: 1000, DataType: "bigint", CurrentValue: &issued},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "the refusal must publish no DDL")
	assert.Contains(t, deltas[0].Reason, "seq_x")
	assert.Contains(t, deltas[0].Reason, "data type")
	assert.Contains(t, deltas[0].Reason, "cannot preserve the sequence's allocation state")
	assert.NotContains(t, deltas[0].SQL, "DROP SEQUENCE")
	assert.Contains(t, deltas[0].Reason, "last issued value 8", "the refusal names the sequence's allocation state")
	assert.NotContains(t, deltas[0].SQL, "RESTART WITH", "no restart may stand in for preservation")
}

func TestCompareStructuralSequenceStartChangeRefuses(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 7
  minimum = 1
  maximum = 1000
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 1, Max: 1000, DataType: "bigint"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "the refusal must publish no DDL")
	assert.Contains(t, deltas[0].Reason, "start 7 vs live 1")
	assert.Contains(t, deltas[0].Reason, "cannot preserve the sequence's allocation state")
}

func TestCompareStructuralSequenceRefusesBlankNameAndUnsupportedType(t *testing.T) {
	one := 1
	varchar := "varchar(5)"
	doc := &desired.Document{DefaultSchema: "dbo", Sequences: []*desired.Sequence{
		{Schema: "dbo", Name: "  ", Start: 1, Increment: &one, Minimum: 1, Maximum: 10},
		{Schema: "dbo", Name: "s_typed", Start: 1, Increment: &one, Minimum: 1, Maximum: 10, DataType: &varchar},
	}}
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "s_typed", Start: 1, Increment: 1, Min: 1, Max: 10, DataType: "bigint"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 2)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.Contains(t, deltas[0].Reason, "sequence name is required")
	assert.Equal(t, OpAlter, deltas[1].Op)
	assert.Contains(t, deltas[1].Reason, "not a supported sequence type")
}

func TestCompareStructuralSequenceMinAndCycleDriftAlters(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 0, Max: 100, Cycle: true, DataType: "bigint"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.Contains(t, deltas[0].SQL, "MINVALUE 1")
	assert.Contains(t, deltas[0].SQL, "NO CYCLE")

	doc, err = desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 1
  minimum = 0
  maximum = 100
  increment = 1
  cycle = true
}
`))
	require.NoError(t, err)
	snap.Sequences[0].Cycle = false
	deltas = CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.Contains(t, deltas[0].SQL, " CYCLE")
	assert.NotContains(t, deltas[0].SQL, "NO CYCLE")
}

func TestCompareStructuralSequenceNegativeIncrementAlters(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 0
  minimum = -100
  maximum = 0
  increment = -2
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 0, Increment: 1, Min: 0, Max: 0, DataType: "bigint"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.Contains(t, deltas[0].SQL, "ALTER SEQUENCE [dbo].[seq_x] INCREMENT BY -2 MINVALUE -100")
}

func TestCompareStructuralSequenceNumericDecimalFoldAligned(t *testing.T) {

	for _, pair := range [][2]string{{"numeric(19,0)", "decimal(19,0)"}, {"decimal", "decimal(18,0)"}, {"numeric", "numeric(18,0)"}} {
		doc := seqDoc(t, "  data_type = \""+pair[1]+"\"\n")
		snap := &engine.Snapshot{
			Target: "localhost",
			Sequences: []engine.SequenceRecord{
				{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 1, Max: 1000, DataType: pair[0]},
			},
		}
		assert.Empty(t, CompareStructural(doc, snap), "catalog %s and declared %s are the same type", pair[0], pair[1])
	}
}

func TestCompareStructuralSequenceAliasResolvesToBase(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
type "myint" {
  base = "int"
}
sequence "seq_x" {
  start = 1
  minimum = 1
  maximum = 1000
  increment = 1
  cycle = false
  data_type = "myint"
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Types:  []engine.TypeRecord{{Schema: "dbo", Name: "myint", Base: "int"}},
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 1, Max: 1000, DataType: "int"},
		},
	}
	assert.Empty(t, CompareStructural(doc, snap), "the alias is its base; the alias name is never the base")
}

func TestCompareStructuralSequenceNonTypeDriftAlters(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
sequence "seq_x" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 2
  cycle = false
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 4, Min: 1, Max: 200, Cycle: false, DataType: "bigint"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op, "an ALTER leaves the allocation state untouched")
	assert.NotContains(t, deltas[0].SQL, "DROP SEQUENCE")
	assert.Contains(t, deltas[0].SQL, "ALTER SEQUENCE [dbo].[seq_x] INCREMENT BY 2 MAXVALUE 100")
}

func TestCompareStructuralSequenceAliasCreateEmitsBase(t *testing.T) {
	one := 1
	myint := "myint"
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Types: []*desired.Type{
			{Schema: "dbo", Name: "myint", Base: "int"},
		},
		Sequences: []*desired.Sequence{
			{Schema: "dbo", Name: "s", Start: 1, Increment: &one, Minimum: 1, Maximum: 100, DataType: &myint},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 2, "the alias type is created too")
	assert.Equal(t, OpCreate, deltas[1].Op)
	assert.Contains(t, deltas[1].SQL, "CREATE SEQUENCE [dbo].[s] AS int")
	assert.NotContains(t, deltas[1].SQL, "myint", "an unqualified alias in the AS clause would bind to the login's default schema")
}

func TestCompareStructuralSequenceSingleParamDecimalConverges(t *testing.T) {
	doc := seqDoc(t, "  data_type = \"decimal(10)\"\n")
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 1, Max: 1000, DataType: "decimal(10,0)"},
		},
	}
	assert.Empty(t, CompareStructural(doc, snap), "decimal(10) and decimal(10,0) are the same type")
}

func TestCompareStructuralSequenceSingleParamDecimalCreateNormalizes(t *testing.T) {
	doc := seqDoc(t, "  data_type = \"decimal(10)\"\n")
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "AS decimal(10,0)", "the create must emit the form the catalog attests")
}

func TestCompareStructuralSequenceMinEqualsMaxRefuses(t *testing.T) {
	doc := seqDoc(t, "")
	doc.Sequences[0].Minimum = 5
	doc.Sequences[0].Maximum = 5
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "SQL Server rejects MINVALUE = MAXVALUE")
	assert.Contains(t, deltas[0].Reason, "minimum 5 must be less than maximum 5")
}

func TestCompareStructuralSequenceBoundsBelowIssuedStateRefuses(t *testing.T) {
	doc := seqDoc(t, "")
	doc.Sequences[0].Maximum = 10
	issued := int64(50)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 1, Max: 100, DataType: "bigint", CurrentValue: &issued},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "SQL Server rejects a bounds ALTER excluding the issued state")
	assert.Contains(t, deltas[0].Reason, "last issued value 50")
}

func TestCompareStructuralSequenceTypeBoundsOutsideRangeRefuses(t *testing.T) {
	doc := seqDoc(t, "  data_type = \"tinyint\"\n")
	doc.Sequences[0].Maximum = 300
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "SQL Server rejects MAXVALUE 300 on a tinyint sequence")
	assert.Contains(t, deltas[0].Reason, "outside the range a tinyint sequence can hold")
}

func TestCompareStructuralSequenceTypeRangeCoversSignedIntegers(t *testing.T) {
	doc := seqDoc(t, "  data_type = \"smallint\"\n")
	doc.Sequences[0].Minimum = -40000
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "outside the range a smallint sequence can hold")

	doc = seqDoc(t, "  data_type = \"bigint\"\n")
	doc.Sequences[0].Minimum = -3000000000
	doc.Sequences[0].Maximum = 3000000000
	deltas = CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpCreate, deltas[0].Op, "bigint holds the whole signed range")
}

func TestCompareStructuralSequenceOmittedTypeBoundsCheckLiveRange(t *testing.T) {
	issued := int64(10)
	snap := &engine.Snapshot{
		Target: "localhost",
		Sequences: []engine.SequenceRecord{
			{Schema: "dbo", Name: "seq_x", Start: 1, Increment: 1, Min: 0, Max: 255, DataType: "tinyint", CurrentValue: &issued},
		},
	}

	doc := seqDoc(t, "")
	doc.Sequences[0].Maximum = 300
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "SQL Server rejects MAXVALUE 300 on a tinyint sequence")
	assert.Contains(t, deltas[0].Reason, "outside the range the live tinyint sequence can hold")

	doc = seqDoc(t, "")
	doc.Sequences[0].Minimum = 0
	doc.Sequences[0].Maximum = 200
	deltas = CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op, "bounds inside the live type's range stay executable")
	assert.Contains(t, deltas[0].SQL, "MAXVALUE 200")
	assert.NotContains(t, deltas[0].SQL, "MINVALUE")
}

func TestCompareStructuralSequencePrecisionBeyondMaximumRefuses(t *testing.T) {
	doc := seqDoc(t, "  data_type = \"decimal(39,0)\"\n")
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "SQL Server rejects precision 39")
	assert.Contains(t, deltas[0].Reason, "maximum precision SQL Server allows (38)")
}
