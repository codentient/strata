package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func TestNormalizeBodyFoldsWhitespace(t *testing.T) {
	got := NormalizeBody("SELECT   id\n\nFROM  \t dbo.users  WHERE x = 1")
	assert.Equal(t, "SELECT id FROM dbo.users WHERE x = 1", got)
}

func TestNormalizeBodyRemovesComments(t *testing.T) {
	got := NormalizeBody("SELECT 1 -- trailing line comment\nFROM t")
	assert.Equal(t, "SELECT 1 FROM t", got)
	got = NormalizeBody("SELECT /* block\ncomment */ 1")
	assert.Equal(t, "SELECT 1", got)
}

func TestNormalizeBodyEmpty(t *testing.T) {
	assert.Equal(t, "", NormalizeBody(""))
	assert.Equal(t, "", NormalizeBody("   \n\t  "))
	assert.Equal(t, "", NormalizeBody("-- only a comment"))
	assert.Equal(t, "", NormalizeBody("/* only a comment */"))
}

func TestNormalizeBodyPreservesUnterminatedBlockComment(t *testing.T) {
	// An unterminated block comment consumes the rest of the input.
	got := NormalizeBody("SELECT 1 /* never closed")
	assert.Equal(t, "SELECT 1", got)
}

func TestNormalizeBodyPreservesStringLiteralsExactly(t *testing.T) {
	got := NormalizeBody("SELECT 'a  b\n  c' AS [x]")
	assert.Equal(t, "SELECT 'a  b\n  c' AS [x]", got)
}

func TestNormalizeBodyPreservesStringLiteralsContainingComments(t *testing.T) {
	got := NormalizeBody("SELECT '-- --', '/* not */'")
	assert.Equal(t, "SELECT '-- --', '/* not */'", got)
}

func TestNormalizeBodyPreservesEscapedStringLiterals(t *testing.T) {
	got := NormalizeBody("SELECT 'it''s'")
	assert.Equal(t, "SELECT 'it''s'", got)
}

func TestNormalizeBodyUnterminatedStringLiteralConsumesRest(t *testing.T) {
	got := NormalizeBody("SELECT 'oops")
	assert.Equal(t, "SELECT 'oops", got)
}

func TestNormalizeBodyPreservesBracketedIdentifiersExactly(t *testing.T) {
	got := NormalizeBody("FROM [weird  name]")
	assert.Equal(t, "FROM [weird  name]", got)
}

func TestNormalizeBodyPreservesEscapedBracketedIdentifier(t *testing.T) {
	got := NormalizeBody("FROM [a]]b]")
	assert.Equal(t, "FROM [a]]b]", got)
}

func TestNormalizeBodyUnterminatedBracketedIdentifierConsumesRest(t *testing.T) {
	got := NormalizeBody("FROM [oops")
	assert.Equal(t, "FROM [oops", got)
}

func TestNormalizeBodyPreservesDoubleQuotedIdentifiersExactly(t *testing.T) {
	got := NormalizeBody("SELECT \"my   thing\"")
	assert.Equal(t, "SELECT \"my   thing\"", got)
}

func TestNormalizeBodyPreservesEscapedDoubleQuotedIdentifier(t *testing.T) {
	got := NormalizeBody("SELECT \"a\"\"b\"")
	assert.Equal(t, "SELECT \"a\"\"b\"", got)
}

func TestNormalizeBodyUnterminatedDoubleQuotedIdentifierConsumesRest(t *testing.T) {
	got := NormalizeBody("SELECT \"oops")
	assert.Equal(t, "SELECT \"oops", got)
}

func TestNormalizeBodyKeepsUnquotedIdentifiersByteExact(t *testing.T) {
	got := NormalizeBody("SELECT MyCol FROM dbo.Users")
	assert.Equal(t, "SELECT MyCol FROM dbo.Users", got)
}

// Two sources that differ only in formatting are the same body.
func TestNormalizeBodyChurnOnly(t *testing.T) {
	a := NormalizeBody("SELECT  id\n\nFROM   dbo.users\nWHERE active = 1")
	b := NormalizeBody("SELECT id FROM dbo.users WHERE active = 1")
	assert.Equal(t, a, b)
}

// Any identifier-case or punctuation change is a drift — identifiers are
// compared byte-exactly.
func TestNormalizeBodyIdentifierCaseIsADrift(t *testing.T) {
	a := NormalizeBody("SELECT id FROM dbo.users")
	b := NormalizeBody("SELECT ID FROM dbo.users")
	assert.NotEqual(t, a, b)
}

func TestNormalizeBodyPunctuationIsPreserved(t *testing.T) {
	got := NormalizeBody("SELECT a + ( b - c ) FROM t")
	assert.Equal(t, "SELECT a + ( b - c ) FROM t", got)
}

// --- comparison helpers ------------------------------------------------------

func proceduralDoc(t *testing.T, body string) *desired.Document {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte("default_schema = \"dbo\"\n"+body))
	require.NoError(t, err)
	return doc
}

func procFixture(t *testing.T) *desired.Document {
	t.Helper()
	return proceduralDoc(t, `
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE status = 'active' AND x = '{{name}}'
BODY_END
}

procedure "CreateUser" {
  body = <<BODY_END

CREATE PROCEDURE dbo.CreateUser @name nvarchar(50)
AS
BEGIN
  INSERT INTO dbo.users (name) VALUES (@name)
END
BODY_END
}

function "GetUserCount" {
  body = <<BODY_END

CREATE FUNCTION dbo.GetUserCount()
RETURNS int
AS
BEGIN
  DECLARE @c int = (SELECT COUNT(*) FROM dbo.users)
  RETURN @c
END
BODY_END
}

trigger "trg_users_insert" {
  body = <<BODY_END

CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT
AS
BEGIN
  SELECT 1
END
BODY_END
}

ddl_trigger "trg_ddl_database" {
  body = <<BODY_END

CREATE TRIGGER trg_ddl_database ON ALL SERVER FOR DROP_TABLE
AS
BEGIN
  SELECT 1
END
BODY_END
}
`)
}

func alignedSnap() *engine.Snapshot {
	return &engine.Snapshot{
		Target: "localhost",
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "active_users", Body: "SELECT id, name FROM dbo.users WHERE status = 'active' AND x = '{{name}}'"},
		},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "CreateUser", Kind: "procedure", Body: "CREATE PROCEDURE dbo.CreateUser @name nvarchar(50)\nAS\nBEGIN\n  INSERT INTO dbo.users (name) VALUES (@name)\nEND", Settings: []string{"QUOTED_IDENTIFIER ON", "ANSI_NULLS ON"}},
			{Schema: "dbo", Name: "GetUserCount", Kind: "function", Body: "CREATE FUNCTION dbo.GetUserCount()\nRETURNS int\nAS\nBEGIN\n  DECLARE @c int = (SELECT COUNT(*) FROM dbo.users)\n  RETURN @c\nEND", Settings: []string{"QUOTED_IDENTIFIER ON", "ANSI_NULLS ON"}},
		},
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "trg_users_insert", Kind: "dml", Body: "CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT\nAS\nBEGIN\n  SELECT 1\nEND"},
			{Schema: "", Name: "trg_ddl_database", Kind: "ddl", Body: "CREATE TRIGGER trg_ddl_database ON ALL SERVER FOR DROP_TABLE\nAS\nBEGIN\n  SELECT 1\nEND"},
		},
	}
}

func TestCompareProceduralsAlignedObjectsProduceNoDelta(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	assert.Empty(t, CompareProcedurals(doc, snap))
}

func TestCompareProceduralsChurnOnlyChangeIsSilent(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	// Live views/routines/triggers reformat — same tokens, different shape.
	snap.Views[0].Body = "  SELECT id,\n\n name FROM dbo.users\n WHERE status = 'active' AND x = '{{name}}'"
	snap.Routines[0].Body = "CREATE PROCEDURE dbo.CreateUser\n@name nvarchar(50)\nAS\nBEGIN\n  INSERT INTO dbo.users (name) VALUES\n(@name)\nEND"
	snap.Triggers[0].Body = "CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT AS\nBEGIN\nSELECT 1\nEND"
	assert.Empty(t, CompareProcedurals(doc, snap))
}

func TestCompareProceduralsCommentOnlyChangeIsSilent(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Views[0].Body = "SELECT id, name -- id\nFROM dbo.users WHERE status = 'active' AND x = '{{name}}' /* note */"
	assert.Empty(t, CompareProcedurals(doc, snap))
}

// --- drift paths --------------------------------------------------------------

func TestCompareProceduralsViewBodyDrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Views[0].Body = "SELECT id, name FROM dbo.users WHERE status = 'inactive' AND x = '{{name}}'"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, ObjectRef{Schema: "dbo", Name: "active_users", Kind: "view"}, d.Object)
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "body drifted")
	assert.Contains(t, d.SQL, "ALTER VIEW [dbo].[active_users] AS")
	assert.Contains(t, d.SQL, "status = 'active'")
}

func TestCompareProceduralsProcedureBodyDrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Routines[0].Body = "CREATE PROCEDURE dbo.CreateUser @name nvarchar(50)\nAS\nBEGIN\n  INSERT INTO dbo.users (name) VALUES (@name)\n  SELECT 2\nEND"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, ObjectRef{Schema: "dbo", Name: "CreateUser", Kind: "procedure"}, d.Object)
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "body drifted")
	assert.Contains(t, d.SQL, "CREATE OR ALTER PROCEDURE dbo.CreateUser")
	// The batch starts with the CREATE OR ALTER statement: the session
	// settings are the engine's per-batch prerequisites, not batch SQL.
	assert.True(t, strings.HasPrefix(strings.TrimSpace(d.SQL), "CREATE OR ALTER PROCEDURE"), "the batch starts with its statement")
	assert.NotContains(t, d.SQL, "SET QUOTED_IDENTIFIER")
	assert.Contains(t, d.SQL, "INSERT INTO dbo.users (name) VALUES (@name)")
}

func TestCompareProceduralsRoutineWithUnpreservedSettingsIsRefused(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Routines[0].Body = "CREATE PROCEDURE dbo.CreateUser @name nvarchar(50)\nAS\nBEGIN\n  SELECT 2\nEND"
	snap.Routines[0].Settings = []string{"ANSI_NULLS=OFF"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "the live definition captured session settings the plan cannot preserve (ANSI_NULLS OFF)")
	// The refused alter must not ship SQL that would flip the captured
	// setting: the batch is a comment naming the lost fact.
	assert.Contains(t, d.SQL, "/* not realized:")
	assert.NotContains(t, d.SQL, "CREATE OR ALTER")
	// The same fact refuses on the kind-drift path: dropping and
	// re-creating under the prerequisites would lose the captured setting.
	snap2 := alignedSnap()
	snap2.Routines[0].Kind = "function"
	snap2.Routines[0].Settings = []string{"ANSI_NULLS=OFF"}
	deltas2 := CompareProcedurals(doc, snap2)
	require.Len(t, deltas2, 1)
	assert.Contains(t, deltas2[0].Reason, "the live definition captured session settings the plan cannot preserve (ANSI_NULLS OFF)")
	assert.Contains(t, deltas2[0].SQL, "/* not realized:")
	assert.NotContains(t, deltas2[0].SQL, "DROP PROCEDURE")
	// An aligned routine is never rebuilt, so its captured settings are
	// untouched: nothing drifts, nothing refuses.
	snap3 := alignedSnap()
	snap3.Routines[0].Settings = []string{"ANSI_NULLS=OFF"}
	assert.Empty(t, CompareProcedurals(doc, snap3))
}

func TestCompareProceduralsFunctionBodyDrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Routines[1].Body = "CREATE FUNCTION dbo.GetUserCount()\nRETURNS int\nAS\nBEGIN\n  RETURN 7\nEND"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.SQL, "CREATE OR ALTER FUNCTION dbo.GetUserCount()")
}

func TestCompareProceduralsTriggerBodyDrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Triggers[0].Body = "CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT\nAS\nBEGIN\n  SELECT 2\nEND"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "trigger body drifted")
	assert.Contains(t, d.SQL, "DROP TRIGGER [dbo].[trg_users_insert]")
	assert.Contains(t, d.SQL, "SELECT 1")
}

func TestCompareProceduralsMissingDMLTriggerWithSameNamedDDLTriggerCreates(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	// live DDL trigger under the same name: a different namespace, not drift
	snap.Triggers[0] = engine.TriggerRecord{Schema: "", Name: "trg_users_insert", Kind: "ddl", Body: "CREATE TRIGGER trg_users_insert ON ALL SERVER FOR CREATE_TABLE\nAS\nBEGIN\n  SELECT 1\nEND"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Equal(t, ObjectRef{Schema: "dbo", Name: "trg_users_insert", Kind: "trigger"}, d.Object)
	assert.Contains(t, d.SQL, "CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT")
	assert.NotContains(t, d.SQL, "DROP TRIGGER", "the live DDL trigger is a different object and must survive")
}

func TestCompareProceduralsRoutineKindDrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Routines[0] = engine.RoutineRecord{Schema: "dbo", Name: "CreateUser", Kind: "function", Body: "CREATE FUNCTION dbo.CreateUser()\nRETURNS int\nAS\nBEGIN\n  RETURN 1\nEND"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.Reason, "kind drifted")
	assert.Contains(t, d.SQL, "DROP FUNCTION [dbo].[CreateUser]")
	assert.Contains(t, d.SQL, "CREATE PROCEDURE dbo.CreateUser")
}

func TestCompareProceduralsQuotedLiteralChangeIsADrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Routines[0].Body = strings.Replace(snap.Routines[0].Body, "INSERT INTO dbo.users (name) VALUES (@name)", "INSERT INTO dbo.users (name) VALUES (@other)", 1)
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.NotEmpty(t, deltas[0].SQL)
}

func TestCompareProceduralsIdentifierCaseChangeIsADrift(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Views[0].Body = "SELECT ID, NAME FROM dbo.users WHERE status = 'active' AND x = '{{name}}'"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, OpAlter, deltas[0].Op)
}

// --- missing live --------------------------------------------------------------

func TestCompareProceduralsMissingViewProducesCreateDelta(t *testing.T) {
	doc := procFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 5)
	view := deltas[0]
	assert.Equal(t, OpCreate, view.Op)
	assert.Contains(t, view.Reason, "view not found")
	assert.NotContains(t, view.SQL, "SET QUOTED_IDENTIFIER", "the engine's per-batch prerequisites carry the settings")
	assert.True(t, strings.HasPrefix(strings.TrimSpace(view.SQL), "CREATE VIEW"))
	assert.Contains(t, view.SQL, "CREATE VIEW [dbo].[active_users] AS")
	assert.Contains(t, view.SQL, "SELECT id, name FROM dbo.users")
}

func TestCompareProceduralsMissingProcedureProducesCreateDelta(t *testing.T) {
	doc := procFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	proc := deltas[1]
	assert.Equal(t, ObjectRef{Schema: "dbo", Name: "CreateUser", Kind: "procedure"}, proc.Object)
	assert.Equal(t, OpCreate, proc.Op)
	assert.NotContains(t, proc.SQL, "SET QUOTED_IDENTIFIER", "the engine's per-batch prerequisites carry the settings")
	assert.True(t, strings.HasPrefix(strings.TrimSpace(proc.SQL), "CREATE PROCEDURE"))
	assert.Contains(t, proc.SQL, "CREATE PROCEDURE dbo.CreateUser")
}

func TestCompareProceduralsMissingTriggerProducesCreateDelta(t *testing.T) {
	doc := procFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	trigger := deltas[3]
	assert.Equal(t, ObjectRef{Schema: "dbo", Name: "trg_users_insert", Kind: "trigger"}, trigger.Object)
	assert.Equal(t, OpCreate, trigger.Op)
	assert.Contains(t, trigger.SQL, "CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT")
}

func TestCompareProceduralsMissingDDLTriggerProducesCreateDelta(t *testing.T) {
	doc := procFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	ddl := deltas[4]
	// A database-scoped DDL trigger carries no owner schema — its identity
	// is the bare name.
	assert.Equal(t, ObjectRef{Schema: "", Name: "trg_ddl_database", Kind: "ddl_trigger"}, ddl.Object)
	assert.Equal(t, OpCreate, ddl.Op)
	assert.Contains(t, ddl.SQL, "CREATE TRIGGER trg_ddl_database ON ALL SERVER FOR DROP_TABLE")
}

// --- nonsensical declarations --------------------------------------------------

func TestCompareProceduralsEmptyBodyIsRefused(t *testing.T) {
	doc := proceduralDoc(t, `
view "empty_view" {
  body = <<BODY_END


BODY_END
}

procedure "empty_proc" {
  body = <<BODY_END


BODY_END
}
`)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 2)
	for _, d := range deltas {
		assert.Equal(t, OpAlter, d.Op)
		assert.Contains(t, d.Reason, "empty body")
		assert.Contains(t, d.SQL, "not realized")
		assert.NotContains(t, d.SQL, "CREATE")
	}
}

func TestCompareProceduralsCommentOnlyBodyIsRefused(t *testing.T) {
	doc := proceduralDoc(t, `
procedure "comment_only" {
  body = <<BODY_END

-- just a comment
/* and a block one */
BODY_END
}
`)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "empty body")
	assert.Contains(t, d.SQL, "not realized")
}

// --- order + nil safety -------------------------------------------------------

func TestCompareProceduralsDeltaOrderKindGrouped(t *testing.T) {
	doc := procFixture(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 5)
	kinds := []string{}
	for _, d := range deltas {
		kinds = append(kinds, d.Object.Kind)
	}
	assert.Equal(t, []string{"view", "procedure", "function", "trigger", "ddl_trigger"}, kinds)
}

func TestCompareProceduralsNilInputs(t *testing.T) {
	assert.Nil(t, CompareProcedurals(nil, &engine.Snapshot{Target: "localhost"}))
	assert.Nil(t, CompareProcedurals(&desired.Document{DefaultSchema: "dbo"}, nil))
}

func TestCompareProceduralsMissingDDLTriggerWithSameNamedDMLTriggerCreates(t *testing.T) {
	// declared DDL trigger vs a live DML trigger under the same name
	doc := proceduralDoc(t, `
ddl_trigger "trg_ddl_kind" {
  body = <<BODY_END

CREATE TRIGGER trg_ddl_kind ON ALL SERVER FOR DROP_TABLE
AS
BEGIN
  SELECT 1
END
BODY_END
}
`)
	snap := &engine.Snapshot{
		Target: "localhost",
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "trg_ddl_kind", Kind: "dml", Body: "CREATE TRIGGER dbo.trg_ddl_kind ON dbo.users AFTER INSERT\nAS\nBEGIN\n  SELECT 1\nEND"},
		},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Equal(t, ObjectRef{Schema: "", Name: "trg_ddl_kind", Kind: "ddl_trigger"}, d.Object)
	assert.Contains(t, d.SQL, "CREATE TRIGGER trg_ddl_kind ON ALL SERVER FOR DROP_TABLE")
	assert.NotContains(t, d.SQL, "DROP TRIGGER", "the live DML trigger is a different object and must survive")
}

// A database-scoped DDL trigger body drift drops with ON DATABASE: the bare
// name resolves only the schema-scoped namespace.
func TestCompareProceduralsDDLTriggerBodyDriftDropsOnDatabase(t *testing.T) {
	doc := proceduralDoc(t, `
ddl_trigger "trg_ddl_body" {
  body = <<BODY_END

CREATE TRIGGER trg_ddl_body ON DATABASE FOR ALTER_TABLE
AS
BEGIN
  SELECT 2
END
BODY_END
}
`)
	snap := &engine.Snapshot{
		Target: "localhost",
		Triggers: []engine.TriggerRecord{
			{Schema: "", Name: "trg_ddl_body", Kind: "ddl", Body: "CREATE TRIGGER trg_ddl_body ON DATABASE FOR ALTER_TABLE\nAS\nBEGIN\n  SELECT 1\nEND"},
		},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpDropRecreate, d.Op)
	assert.Contains(t, d.SQL, "DROP TRIGGER [trg_ddl_body] ON DATABASE")
	assert.NotContains(t, d.SQL, "DROP TRIGGER [dbo]")
}

// A body at or above the CREATE-prefix length that does not carry the
// prefix is emitted verbatim — no invented rewrites.
func TestCompareProceduralsBodyWithoutCreatePrefixIsVerbatim(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Procedures:    []*desired.Procedure{{Schema: "dbo", Name: "literal", Body: "SELECT 1 FROM t WHERE x = 2 AND y = 3"}},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "literal", Kind: "procedure", Body: "SELECT 2 FROM t WHERE x = 2 AND y = 3"},
		},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, "SELECT 1 FROM t WHERE x = 2 AND y = 3", deltas[0].SQL)
}

func TestCompareProceduralsEmptyTriggerBodyIsRefused(t *testing.T) {
	doc := proceduralDoc(t, `
trigger "empty_trigger" {
  body = <<BODY_END


BODY_END
}
`)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "empty body")
	assert.Contains(t, d.SQL, "not realized")
	assert.NotContains(t, d.SQL, "CREATE")
}

func TestCompareProceduralsNilDeclarationsSkipped(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Views:         []*desired.View{nil},
		Procedures:    []*desired.Procedure{nil},
		Functions:     []*desired.Function{nil},
		Triggers:      []*desired.Trigger{nil},
		DDLTriggers:   []*desired.Trigger{nil},
	}
	snap := &engine.Snapshot{Target: "localhost"}
	assert.Empty(t, CompareProcedurals(doc, snap))
}

// A live procedure with a blank settings entry — blanks are skipped, the
// rest are preserved on emit.
func TestCompareProceduralsBlankLiveSettingsSkipped(t *testing.T) {
	doc := proceduralDoc(t, `
procedure "blank_settings" {
  body = <<BODY_END

CREATE PROCEDURE dbo.blank_settings
AS
BEGIN
  SELECT 1
END
BODY_END
}
`)
	snap := &engine.Snapshot{
		Target: "localhost",
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "blank_settings", Kind: "procedure", Body: "CREATE PROCEDURE dbo.blank_settings\nAS\nBEGIN\n  SELECT 2\nEND", Settings: []string{"QUOTED_IDENTIFIER ON", "", "ANSI_NULLS ON"}},
		},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.NotContains(t, deltas[0].SQL, "SET ;", "blank captured entries never surface")
	assert.NotContains(t, deltas[0].SQL, "SET QUOTED_IDENTIFIER")
}

// A routine body with leading whitespace and the CREATE prefix — the
// rewrite preserves the prefix's leading whitespace and keeps the rest verbatim.
func TestCompareProceduralsLeadingWhitespacePreserved(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Procedures: []*desired.Procedure{
			{Schema: "dbo", Name: "leading", Body: "  CREATE PROCEDURE dbo.leading\nAS\nBEGIN\n  SELECT 1\nEND"},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "leading", Kind: "procedure", Body: "CREATE PROCEDURE dbo.leading\nAS\nBEGIN\n  SELECT 2\nEND"},
		},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "  CREATE OR ALTER PROCEDURE dbo.leading")
}

// A routine body without the CREATE prefix is emitted verbatim — no invented
// rewrites. Likewise a body shorter than the CREATE prefix.
func TestCompareProceduralsRoutineBodyWithoutCreatePrefixIsVerbatim(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Procedures: []*desired.Procedure{
			{Schema: "dbo", Name: "SELECTlike", Body: "SELECT 1"},
			{Schema: "dbo", Name: "Short", Body: "CREATE"},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "SELECTlike", Kind: "procedure", Body: "SELECT 2"},
			{Schema: "dbo", Name: "Short", Kind: "procedure", Body: "SELECT 3"},
		},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 2)
	assert.Equal(t, "SELECT 1", deltas[0].SQL)
	assert.Contains(t, deltas[1].SQL, "CREATE")
}

func TestCompareProceduralsEmptyDefaultSchemaIsRefused(t *testing.T) {
	doc := procFixture(t)
	doc.DefaultSchema = ""
	deltas := CompareProcedurals(doc, alignedSnap())
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "default_schema is required")
	assert.NotContains(t, deltas[0].SQL, "CREATE VIEW")
	assert.NotContains(t, deltas[0].SQL, "CREATE PROCEDURE")
}

func TestCompareProceduralsEmptyViewNameIsRefused(t *testing.T) {
	doc := procFixture(t)
	doc.Views[0].Name = ""
	deltas := CompareProcedurals(doc, alignedSnap())
	require.NotEmpty(t, deltas)
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE VIEW")
		assert.NotContains(t, d.SQL, "ALTER VIEW")
		if strings.Contains(d.Reason, "view name is required") {
			found = true
		}
	}
	assert.True(t, found, "expected a view-name refusal")
}

func TestCompareProceduralsEmptyRoutineNameIsRefused(t *testing.T) {
	doc := procFixture(t)
	doc.Procedures[0].Name = ""
	deltas := CompareProcedurals(doc, alignedSnap())
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "CREATE PROCEDURE")
		assert.NotContains(t, d.SQL, "ALTER PROCEDURE")
		if strings.Contains(d.Reason, "procedure name is required") {
			found = true
		}
	}
	assert.True(t, found, "expected a routine-name refusal")
}

func TestCompareProceduralsEmptyTriggerNameIsRefused(t *testing.T) {
	doc := procFixture(t)
	doc.Triggers[0].Name = ""
	deltas := CompareProcedurals(doc, alignedSnap())
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "DROP TRIGGER")
		assert.NotContains(t, d.SQL, "CREATE TRIGGER")
		if strings.Contains(d.Reason, "trigger name is required") {
			found = true
		}
	}
	assert.True(t, found, "expected a trigger-name refusal")
}

func TestCompareProceduralsEmptyDDLTriggerNameIsRefused(t *testing.T) {
	doc := procFixture(t)
	doc.DDLTriggers[0].Name = ""
	deltas := CompareProcedurals(doc, alignedSnap())
	found := false
	for _, d := range deltas {
		assert.NotContains(t, d.SQL, "DROP TRIGGER")
		if strings.Contains(d.Reason, "trigger name is required") {
			found = true
		}
	}
	assert.True(t, found, "expected a DDL trigger-name refusal")
}

func TestNormalizeBodyFoldsTrailingTerminator(t *testing.T) {
	// SQL Server stores definitions verbatim, so a creating script that
	// ended with a terminator keeps it; declared bodies carry none. The
	// fold treats the terminator — and any whitespace before it — as
	// non-identity on both sides.
	assert.Equal(t, NormalizeBody("SELECT 1"), NormalizeBody("SELECT 1;"))
	assert.Equal(t, NormalizeBody("SELECT 1"), NormalizeBody("SELECT 1 ;"))
	assert.Equal(t, NormalizeBody("BEGIN SELECT 1; END"), NormalizeBody("BEGIN SELECT 1; END;"))
	assert.NotEqual(t, NormalizeBody("SELECT 1"), NormalizeBody("SELECT 2"))
	assert.Equal(t, NormalizeBody("SELECT 1"), NormalizeBody("SELECT /* a /* b */ c */ 1"))
}
