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

func TestCompareStructuralSequenceDriftProducesDropRecreate(t *testing.T) {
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
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "start 1 vs live 100")
	assert.Contains(t, d.Reason, "min 1 vs live 0")
	assert.Contains(t, d.Reason, "cycle false vs live true")
	assert.Contains(t, d.SQL, "DROP SEQUENCE [dbo].[seq_users]")
	assert.Contains(t, d.SQL, "CREATE SEQUENCE [dbo].[seq_users] START WITH 1")
	assert.Contains(t, d.SQL, "NO CYCLE")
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

func TestCompareStructuralIdentityDriftRecreatesColumn(t *testing.T) {
	doc, snap := tableFixture(t)
	// live id is NOT identity while the declaration says it is
	snap.Columns[0].IsIdentity = false
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "identity true vs live false")
	assert.Contains(t, d.SQL, "DROP COLUMN [id]")
	assert.Contains(t, d.SQL, "ADD [id] int IDENTITY")
	assert.NotContains(t, d.SQL, "ALTER COLUMN [id]")
	assert.Equal(t, OpDropRecreate, d.Op)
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
			{Name: "users]weird", Columns: []*desired.Column{{Name: "name]with", Type: "nvarchar", Length: 50}}},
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
	assert.Contains(t, deltas[0].Reason, "computed column cannot be NOT NULL")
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
	assert.Contains(t, d.Reason, "minimum 20 exceeds maximum 1")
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

func TestCompareStructuralIdentityColumnTypeDriftRecreates(t *testing.T) {
	// Identity is aligned but the type drifts — an identity column cannot be
	// re-ALTERed in place; the delta must drop and re-add the column.
	doc, snap := tableFixture(t)
	snap.Columns[0].Type = "bigint"
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.SQL, "DROP COLUMN [id]")
	assert.Contains(t, d.SQL, "ADD [id] int IDENTITY")
	assert.NotContains(t, d.SQL, "ALTER COLUMN [id]")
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
