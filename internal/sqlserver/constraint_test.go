package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func constraintFixture(t *testing.T) (*desired.Document, *engine.Snapshot) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" { type = "int" }
  column "org_id" { type = "int" }
  column "age" { type = "int" }
  constraint "PK_users" {
    kind = "primary key"
    columns = ["id"]
  }
  constraint "FK_users_orgs" {
    kind = "foreign key"
    columns = ["org_id"]
    target = "dbo.orgs"
    target_columns = ["id"]
  }
  constraint "CK_age" {
    kind = "check"
    expression = "age >= 0"
  }
  constraint "UQ_users_email" {
    kind = "unique"
    columns = ["org_id", "age"]
  }
  constraint "DF_age" {
    kind = "default"
    columns = ["age"]
    expression = "0"
  }
}
`))
	require.NoError(t, err)

	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "users"},
		},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "PK_users", Kind: "primary key", Enabled: true, Untrusted: false, Columns: []string{"id"}},
			{Schema: "dbo", Table: "users", Name: "FK_users_orgs", Kind: "foreign key", Enabled: true, Untrusted: false, ReferencedSchema: "dbo", ReferencedTable: "orgs", ReferencedColumns: []string{"id"}, Columns: []string{"org_id"}, DeleteAction: "NO ACTION", UpdateAction: "NO ACTION"},
			{Schema: "dbo", Table: "users", Name: "CK_age", Kind: "check", Enabled: true, Untrusted: false, Columns: []string{}, Expression: "age >= 0"},
			{Schema: "dbo", Table: "users", Name: "UQ_users_email", Kind: "unique", Enabled: true, Untrusted: false, Columns: []string{"org_id", "age"}},
			{Schema: "dbo", Table: "users", Name: "DF_age", Kind: "default", Enabled: true, Untrusted: false, Columns: []string{"age"}, Expression: "0"},
		},
	}
	return doc, snap
}

func TestCompareConstraintsAlignedProduceNoDelta(t *testing.T) {
	doc, snap := constraintFixture(t)
	assert.Empty(t, CompareConstraints(doc, snap))
}

func TestCompareConstraintsDisabledConstraintIsReported(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[2].Enabled = false // CK_age — check constraints support NOCHECK
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "disabled (NOCHECK)")
	assert.Contains(t, d.SQL, "WITH CHECK CHECK CONSTRAINT [CK_age]")
}

// A PK/unique/default cannot be disabled in SQL Server — an aligned-but-
// disabled record for such a kind is not renderable and must be refused.
func TestCompareConstraintsDisabledPKIsRefused(t *testing.T) {
	doc, snap := constraintFixture(t)
	doc.Tables[0].Constraints[0].Name = "PK_evil*/name"
	snap.Constraints[0].Name = "PK_evil*/name"
	snap.Constraints[0].Enabled = false // PK_users
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "not renderable")
	assert.Contains(t, d.SQL, "not realized")
	assert.True(t, strings.HasPrefix(d.SQL, "/* not realized: "), "refusal SQL must be comment-only: %s", d.SQL)
	assert.True(t, strings.HasSuffix(d.SQL, " */"), "refusal SQL must be comment-only: %s", d.SQL)
	body := strings.TrimSuffix(strings.TrimPrefix(d.SQL, "/* not realized: "), " */")
	assert.NotContains(t, body, "*/", "refusal SQL must not close its comment early: %s", d.SQL)
	assert.NotContains(t, d.SQL, "ALTER TABLE")
	assert.NotContains(t, d.SQL, "ADD CONSTRAINT")
}

func TestCompareConstraintsUntrustedConstraintIsReported(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[2].Untrusted = true
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
	assert.Contains(t, deltas[0].Reason, "untrusted")
	assert.Contains(t, deltas[0].SQL, "WITH CHECK CHECK CONSTRAINT [CK_age]")
}

func TestCompareConstraintsDisabledAndUntrustedIsReported(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[2].Enabled = false // CK_age — check constraints support NOCHECK
	snap.Constraints[2].Untrusted = true
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "disabled (NOCHECK) and untrusted")
	assert.Contains(t, deltas[0].SQL, "WITH CHECK CHECK CONSTRAINT [CK_age]")
}

// Disabled unique constraints cannot be re-enabled in SQL Server — refused.
func TestCompareConstraintsDisabledUniqueIsRefused(t *testing.T) {
	doc, snap := constraintFixture(t)
	doc.Tables[0].Constraints[3].Name = "UQ_evil*/name"
	snap.Constraints[3].Name = "UQ_evil*/name"
	snap.Constraints[3].Enabled = false // UQ_users_email
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "not renderable")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized: "), "refusal SQL must be comment-only: %s", deltas[0].SQL)
	assert.True(t, strings.HasSuffix(deltas[0].SQL, " */"), "refusal SQL must be comment-only: %s", deltas[0].SQL)
	body := strings.TrimSuffix(strings.TrimPrefix(deltas[0].SQL, "/* not realized: "), " */")
	assert.NotContains(t, body, "*/", "refusal SQL must not close its comment early: %s", deltas[0].SQL)
	assert.NotContains(t, deltas[0].SQL, "ALTER TABLE")
	assert.NotContains(t, deltas[0].SQL, "ADD CONSTRAINT")
}

// Disabled defaults are refused too — not re-enable emissions.
func TestCompareConstraintsDisabledDefaultIsRefused(t *testing.T) {
	doc, snap := constraintFixture(t)
	doc.Tables[0].Constraints[4].Name = "DF_evil*/name"
	snap.Constraints[4].Name = "DF_evil*/name"
	snap.Constraints[4].Enabled = false // DF_age
	snap.Constraints[4].Untrusted = true
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "disabled (NOCHECK) and untrusted")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized: "), "refusal SQL must be comment-only: %s", deltas[0].SQL)
	assert.True(t, strings.HasSuffix(deltas[0].SQL, " */"), "refusal SQL must be comment-only: %s", deltas[0].SQL)
	body := strings.TrimSuffix(strings.TrimPrefix(deltas[0].SQL, "/* not realized: "), " */")
	assert.NotContains(t, body, "*/", "refusal SQL must not close its comment early: %s", deltas[0].SQL)
	assert.NotContains(t, deltas[0].SQL, "ALTER TABLE")
	assert.NotContains(t, deltas[0].SQL, "ADD CONSTRAINT")
}

// A whitespace/comment-only expression difference is not drift.
func TestCompareConstraintsExpressionFoldingIsSilent(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[2].Expression = "age\n>=   0"
	assert.Empty(t, CompareConstraints(doc, snap))
}

func TestCompareConstraintsExpressionDriftIsDropRecreate(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[2].Expression = "age > 0"
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "expression drifted")
	assert.Contains(t, d.SQL, "DROP CONSTRAINT [CK_age]")
	assert.Contains(t, d.SQL, "ADD CONSTRAINT [CK_age] CHECK (age >= 0)")
}

func TestCompareConstraintsColumnsDriftIsDropRecreate(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[3].Columns = []string{"org_id", "id"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "columns drifted")
	assert.Contains(t, d.SQL, "ADD CONSTRAINT [UQ_users_email] UNIQUE ([org_id], [age])")
}

func TestCompareConstraintsKindDriftIsDropRecreate(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[0].Kind = "unique"
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "kind drifted")
	assert.Contains(t, d.SQL, "ADD CONSTRAINT [PK_users] PRIMARY KEY ([id])")
}

func TestCompareConstraintsColumnCaseFoldsAligned(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[0].Columns = []string{"ID"}
	snap.Constraints[3].Columns = []string{"ORG_ID", "AGE"}
	assert.Empty(t, CompareConstraints(doc, snap))
}

func TestCompareConstraintsFKReferencedColumnsDriftIsDropRecreate(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[1].ReferencedColumns = []string{"id", "slug"}
	// declared target_columns = ["id"] vs live ["id","slug"] — different count
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "referenced columns drifted")
}

func TestCompareConstraintsFKReferencedTableDriftIsDropRecreate(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[1].ReferencedTable = "orgs_archive"
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "referenced table drifted")
	assert.Contains(t, d.SQL, "REFERENCES [dbo].[orgs] ([id])")
}

func TestCompareConstraintsFKTargetCaseFoldsAligned(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[1].ReferencedSchema = "DBO"
	snap.Constraints[1].ReferencedTable = "ORGS"
	assert.Empty(t, CompareConstraints(doc, snap))
}

// A drifting constraint wins over the enabled-state re-enable — the delta
// must not pretend a fix that does not happen.
func TestCompareConstraintsDriftWinsOverReenable(t *testing.T) {
	doc, snap := constraintFixture(t)
	snap.Constraints[0].Enabled = false
	snap.Constraints[0].Kind = "unique"
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "kind drifted")
}

// Missing live constraint — create delta.
func TestCompareConstraintsMissingPKProducesCreateDelta(t *testing.T) {
	doc, _ := constraintFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 5)
	pk := deltas[0]
	assert.Equal(t, OpCreate, pk.Op)
	assert.Contains(t, pk.Reason, "PK_users")
	assert.Contains(t, pk.SQL, "ADD CONSTRAINT [PK_users] PRIMARY KEY ([id])")
}

func TestCompareConstraintsMissingFKProducesCreateDelta(t *testing.T) {
	doc, _ := constraintFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	fk := deltas[1]
	assert.Equal(t, OpCreate, fk.Op)
	assert.Contains(t, fk.SQL, "ADD CONSTRAINT [FK_users_orgs] FOREIGN KEY ([org_id]) REFERENCES [dbo].[orgs] ([id])")
}

func TestCompareConstraintsMissingDefaultProducesCreateDelta(t *testing.T) {
	doc, _ := constraintFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	def := deltas[4]
	assert.Equal(t, OpCreate, def.Op)
	assert.Contains(t, def.SQL, "ADD CONSTRAINT [DF_age] DEFAULT (0) FOR [age]")
}

// Nonsensical declarations refuse honestly.
func TestCompareConstraintsNonsensicalDeclarationsAreRefused(t *testing.T) {
	doc, _ := constraintFixture(t)
	doc.Tables[0].Constraints = []*desired.Constraint{
		{Name: "PK_missing_cols", Kind: "primary key", Columns: []string{}},
		{Name: "CK_missing_expr", Kind: "check", Expression: ""},
		{Name: "FK_missing_target", Kind: "foreign key", Columns: []string{"org_id"}, TargetColumns: []string{"id"}},
		{Name: "FK_bad_target", Kind: "foreign key", Columns: []string{"org_id"}, Target: "not-schema-qualified", TargetColumns: []string{"id"}},
		{Name: "FK_mismatch", Kind: "foreign key", Columns: []string{"a", "b"}, Target: "dbo.orgs", TargetColumns: []string{"id"}},
		{Name: "FK_missing_target_cols", Kind: "foreign key", Columns: []string{"org_id"}, Target: "dbo.orgs"},
		{Name: "UQ_unknown_kind", Kind: "bogus", Columns: []string{"id"}},
		{Name: "DF_missing_expr", Kind: "default", Columns: []string{"age"}},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 8)
	for _, d := range deltas {
		assert.Equal(t, OpAlter, d.Op)
		assert.Contains(t, d.SQL, "not realized")
		assert.NotContains(t, d.SQL, "ADD CONSTRAINT")
	}
	assert.Contains(t, deltas[0].Reason, "missing columns")
	assert.Contains(t, deltas[1].Reason, "missing expression")
	assert.Contains(t, deltas[2].Reason, "missing target")
	assert.Contains(t, deltas[3].Reason, "schema.table")
	assert.Contains(t, deltas[4].Reason, "count mismatch")
	assert.Contains(t, deltas[5].Reason, "missing target_columns")
	assert.Contains(t, deltas[6].Reason, "unknown kind")
	assert.Contains(t, deltas[7].Reason, "missing expression")
}

// White-box fallback — constraintDefinition never reaches the fallback via
// CompareConstraints (problems refuses unknown kinds), but must not fabricate
// SQL if called directly.
func TestConstraintDefinitionUnknownKindFallback(t *testing.T) {
	c := &desired.Constraint{Name: "x", Kind: "bogus", Columns: []string{"a"}}
	got := constraintDefinition(c)
	assert.Contains(t, got, "not realized")
	assert.Contains(t, got, "bogus")
	assert.NotContains(t, got, "PRIMARY KEY")
}

// An empty name is not expressible — refused before any live lookup.
func TestCompareConstraintsMissingNameIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users", Constraints: []*desired.Constraint{{Name: "", Kind: "check", Expression: "age >= 0"}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "missing name")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "ADD CONSTRAINT")
}

// A check constraint carrying declared columns is not expressible — table-level
// CHECK has no column list — refused, never silently dropped.
func TestCompareConstraintsCheckWithColumnsIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users", Constraints: []*desired.Constraint{{Name: "CK_cols", Kind: "check", Columns: []string{"age"}, Expression: "age >= 0"}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "carries columns")
	assert.NotContains(t, deltas[0].SQL, "ADD CONSTRAINT")
}

// A whitespace-padded kind is refused as unknown — the same fold (case-insensitive,
// no trim) the desired validator uses.
func TestCompareConstraintsPaddedKindIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users", Constraints: []*desired.Constraint{{Name: "UQ_padded", Kind: " unique", Columns: []string{"id"}}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "unknown kind")
}

// A name containing "]" is escaped with doubling — the emitted SQL stays valid.
func TestCompareConstraintsNameWithBracketIsEscaped(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users", Constraints: []*desired.Constraint{{Name: "CK_a]b", Kind: "check", Expression: "age >= 0"}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "ADD CONSTRAINT [CK_a]]b] CHECK (age >= 0)")
}

// User text containing "*/" (name, table, kind) cannot close the refusal
// comment early — the reason is neutralized and the delta stays comment-only.
func TestCompareConstraintsCommentBreakingNameIsNeutralized(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users */ comment", Constraints: []*desired.Constraint{{Name: "evil*/name", Kind: "bogus*/kind"}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	sql := deltas[0].SQL
	assert.True(t, strings.HasPrefix(sql, "/* not realized: "), "comment-only SQL")
	assert.True(t, strings.HasSuffix(sql, " */"), "comment-only SQL")
	// no embedded close sequence — "evil*/name", "users */ comment", and
	// "bogus*/kind" must all appear as neutralized prefixes, not live SQL.
	assert.NotContains(t, sql[len("/* not realized: "):len(sql)-3], "*/")
}

// Columns, referenced columns, and the FK target are escaped too — the
// emitted reference cannot break the SQL.
func TestCompareConstraintsEscapingInTargets(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users]x", Constraints: []*desired.Constraint{{Name: "FK_esc", Kind: "foreign key", Columns: []string{"org_id]1"}, Target: "dbo.orgs]thing", TargetColumns: []string{"id]x"}}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "REFERENCES [dbo].[orgs]]thing]")
	assert.Contains(t, deltas[0].SQL, "([org_id]]1])")
	assert.Contains(t, deltas[0].SQL, "([id]]x])")
	assert.Contains(t, deltas[0].SQL, "[users]]x]")
}

// Column lists are compared element-wise — a joined-text comparison would
// mistake ["a,b"] for ["a","b"]; distinct lists must drift.
func TestCompareConstraintsCommaInColumnNameIsNotSilentlyAligned(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Schema: "dbo", Name: "users", Constraints: []*desired.Constraint{{Name: "UQ_cols", Kind: "unique", Columns: []string{"a,b"}}}},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "UQ_cols", Kind: "unique", Enabled: true, Untrusted: false, Columns: []string{"a", "b"}},
		},
	}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "columns drifted")
}

// Missing live FK referenced columns are compared element-wise — distinct
// lists (["id,slug"] vs ["id","slug"]) must drift.
func TestCompareConstraintsCommaInReferencedColumnNameIsNotSilentlyAligned(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Schema: "dbo", Name: "users", Constraints: []*desired.Constraint{{Name: "FK_cols", Kind: "foreign key", Columns: []string{"org_id"}, Target: "dbo.orgs", TargetColumns: []string{"id,slug"}}}},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "FK_cols", Kind: "foreign key", Enabled: true, Untrusted: false, ReferencedSchema: "dbo", ReferencedTable: "orgs", ReferencedColumns: []string{"id", "slug"}, Columns: []string{"org_id"}},
		},
	}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "referenced columns drifted")
}

// Nil inputs and nil entries are skipped.
// A multi-column default is not expressible in SQL Server — refused,
// never silently dropped.
func TestCompareConstraintsMultiColumnDefaultIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Name: "users", Constraints: []*desired.Constraint{{Name: "DF_multi", Kind: "default", Columns: []string{"age", "email"}, Expression: "0"}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "more than one column")
	assert.Contains(t, deltas[0].SQL, "not realized")
	assert.NotContains(t, deltas[0].SQL, "DEFAULT")
}

// Kinds are matched case-insensitively — a declaration with kind "UNIQUE"
// is a valid unique constraint, not an unknown kind.
func TestCompareConstraintsCaseInsensitiveKinds(t *testing.T) {
	doc, _ := constraintFixture(t)
	// rewrite the declared unique kind in uppercase
	doc.Tables[0].Constraints[3].Kind = "UNIQUE"
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "UQ_users_email", Kind: "unique", Enabled: true, Untrusted: false, Columns: []string{"org_id", "age"}},
			{Schema: "dbo", Table: "users", Name: "PK_users", Kind: "primary key", Enabled: true, Untrusted: false, Columns: []string{"id"}},
			{Schema: "dbo", Table: "users", Name: "FK_users_orgs", Kind: "foreign key", Enabled: true, Untrusted: false, ReferencedSchema: "dbo", ReferencedTable: "orgs", ReferencedColumns: []string{"id"}, Columns: []string{"org_id"}},
			{Schema: "dbo", Table: "users", Name: "CK_age", Kind: "check", Enabled: true, Untrusted: false, Expression: "age >= 0"},
			{Schema: "dbo", Table: "users", Name: "DF_age", Kind: "default", Enabled: true, Untrusted: false, Columns: []string{"age"}, Expression: "0"},
		},
	}
	deltas := CompareConstraints(doc, snap)
	assert.Empty(t, deltas)
}

func TestCompareConstraintsNilInputs(t *testing.T) {
	assert.Nil(t, CompareConstraints(nil, &engine.Snapshot{Target: "localhost"}))
	assert.Nil(t, CompareConstraints(&desired.Document{DefaultSchema: "dbo"}, nil))
}

func TestCompareConstraintsNilEntriesSkipped(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			nil,
			{Name: "users", Constraints: []*desired.Constraint{nil}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	assert.Empty(t, CompareConstraints(doc, snap))
}

// Inline check: a table with no constraints produces no delta; delta order is
// table-declaration order with constraint declaration order preserved.
func TestCompareConstraintsDeltaOrder(t *testing.T) {
	doc, _ := constraintFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 5)
	first := deltas[0]
	assert.Equal(t, "users.PK_users", first.Object.Name)
	assert.Equal(t, "users.FK_users_orgs", deltas[1].Object.Name)
	assert.Equal(t, "users.CK_age", deltas[2].Object.Name)
	assert.Equal(t, "users.UQ_users_email", deltas[3].Object.Name)
	assert.Equal(t, "users.DF_age", deltas[4].Object.Name)
}

func TestCompareConstraintsEmptyDefaultSchemaIsRefused(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "",
		Tables: []*desired.Table{
			{Name: "t", Constraints: []*desired.Constraint{{Name: "pk", Kind: "primary key", Columns: []string{"a"}}}},
		},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "default_schema is required")
	assert.NotContains(t, deltas[0].SQL, "ALTER TABLE")
}

func TestCompareConstraintsEmptyTableNameIsRefused(t *testing.T) {
	// An empty table name is refused before any live lookup — no ALTER TABLE.
	table := &desired.Table{
		Name: "",
		Constraints: []*desired.Constraint{
			{Name: "pk", Kind: "primary key", Columns: []string{"a"}},
		},
	}
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables:        []*desired.Table{table},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "table name is required")
	assert.NotContains(t, deltas[0].SQL, "ALTER TABLE")
}

func actionFixture(t *testing.T, fkExtra, liveDelete, liveUpdate string) (*desired.Document, *engine.Snapshot) {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "users" {
  column "id" { type = "int" }
  column "org_id" { type = "int" }
  constraint "FK_users_orgs" {
    kind = "foreign key"
    columns = ["org_id"]
    target = "dbo.orgs"
    target_columns = ["id"]
`+fkExtra+`  }
}
`))
	require.NoError(t, err)
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "FK_users_orgs", Kind: "foreign key", Enabled: true,
				ReferencedSchema: "dbo", ReferencedTable: "orgs", ReferencedColumns: []string{"id"},
				Columns: []string{"org_id"}, DeleteAction: liveDelete, UpdateAction: liveUpdate},
		},
	}
	return doc, snap
}

func TestCompareConstraintsFKActionDriftIsDropRecreate(t *testing.T) {
	doc, snap := actionFixture(t, "    on_delete = \"set_null\"\n", "CASCADE", "SET_DEFAULT")
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpDropRecreate, deltas[0].Op)
	assert.Contains(t, deltas[0].Reason, "delete action drifted")
	assert.Contains(t, deltas[0].SQL, "ON DELETE SET NULL")
	assert.Contains(t, deltas[0].SQL, "ON UPDATE SET DEFAULT", "the omitted update action must carry the attested live action")
}

func TestCompareConstraintsFKActionFoldedAligned(t *testing.T) {
	doc, snap := actionFixture(t, "    on_delete = \"no_action\"\n    on_update = \"set_default\"\n", "NO ACTION", "SET_DEFAULT")
	assert.Empty(t, CompareConstraints(doc, snap), "the declared and catalog forms fold to one key")
}

func TestCompareConstraintsFKOmittedActionsPreservedOnRebuild(t *testing.T) {
	doc, snap := actionFixture(t, "", "CASCADE", "SET_DEFAULT")
	snap.Constraints[0].Columns = []string{"org_id", "extra"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpDropRecreate, deltas[0].Op)
	assert.Contains(t, deltas[0].SQL, "ON DELETE CASCADE")
	assert.Contains(t, deltas[0].SQL, "ON UPDATE SET DEFAULT")
}

func TestCompareConstraintsFKUnattestedLiveActionRefusesRebuild(t *testing.T) {
	doc, snap := actionFixture(t, "", "", "SET_DEFAULT")
	snap.Constraints[0].Columns = []string{"org_id", "extra"}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"), "a rebuild without an attested live action must refuse")
	assert.Contains(t, deltas[0].Reason, "not attested in a preservable form")
	assert.NotContains(t, deltas[0].SQL, "ALTER TABLE")
}

func TestCompareConstraintsFKUnknownDeclaredActionIsRefused(t *testing.T) {
	doc, snap := actionFixture(t, "    on_delete = \"rollback\"\n", "CASCADE", "NO ACTION")
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "unknown on_delete action")
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"))
}

func TestCompareConstraintsMissingFKCarriesDeclaredActions(t *testing.T) {
	doc, snap := actionFixture(t, "    on_delete = \"cascade\"\n", "CASCADE", "NO ACTION")
	snap.Constraints = nil
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpCreate, deltas[0].Op)
	assert.Contains(t, deltas[0].SQL, "ON DELETE CASCADE")
	assert.NotContains(t, deltas[0].SQL, "ON UPDATE", "an omitted action uses the SQL Server default on creation")
}

func TestCompareConstraintsFKUpdateActionDriftIsDropRecreate(t *testing.T) {
	doc, snap := actionFixture(t, "    on_update = \"cascade\"\n", "NO_ACTION", "NO_ACTION")
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "update action drifted")
	assert.Contains(t, deltas[0].SQL, "ON UPDATE CASCADE")
	assert.Contains(t, deltas[0].SQL, "ON DELETE NO ACTION", "the omitted delete action must carry the attested live action")
}

func TestCompareConstraintsFKUnknownUpdateActionIsRefused(t *testing.T) {
	doc, snap := actionFixture(t, "    on_update = \"rollback\"\n", "CASCADE", "NO_ACTION")
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "unknown on_update action")
	assert.True(t, strings.HasPrefix(deltas[0].SQL, "/* not realized:"))
}
