package desired

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mixedFile = `default_schema = "dbo"

// leading line comment
schema "dbo" {}  # trailing line comment

table "users" {
  temporal = true
  partitioning = "range"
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
    computed = "lower(name)"
    sparse = true
  }
  constraint "pk_users" {
    kind = "primary key"
    columns = ["id", "org_id"]
  }
  constraint "fk_users_org" {
    kind = "foreign key"
    columns = ["org_id"]
    target = "dbo.orgs"
    target_columns = ["id"]
  }
  constraint "ck_age" {
    kind = "check"
    expression = "age >= 0"
  }
  index "ix_users_name" {
    kind = "nonclustered"
    unique = true
    columns = ["name"]
    include = ["email"]
  }
}

view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE status = 'active' AND x = '{{name}}' AND y = '$${name}'
BODY_END
  index "ix_active_users_id" {
    kind = "nonclustered"
    columns = ["id"]
  }
}

procedure "CreateUser" {
  body = <<BODY_END

CREATE PROCEDURE dbo.CreateUser
@name nvarchar(50)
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
  -- body with template-looking sequences: {% if %}, {{name}}, $${age}, <!-- {{x}} -->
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

type "Email" {
  base = "nvarchar"
  length = 255
}

sequence "seq_users" {
  start = 1
  minimum = 1
  maximum = 100000
  increment = 1
  cycle = true
}

synonym "Employees" {
  target = "dbo.users"
}
`

// expectedMixedDocument is a hand-built, parser-independent expectation for
// the representative declaration in mixedFile. It must stay unchanged
// through any format cutover: every field is asserted by hand, so a parser
// regression shows up as a failure here rather than as a conformance gap.
// Owner resolution is part of that contract: every root object without an
// explicit `schema` resolves to the document default, and the
// database-scoped DDL trigger carries no owner.
func expectedMixedDocument() *Document {
	return &Document{
		DefaultSchema: "dbo",
		Schemas: []*Schema{
			{Name: "dbo"},
		},
		Tables: []*Table{
			{
				Schema:       "dbo",
				Name:         "users",
				Temporal:     true,
				Partitioning: "range",
				Columns: []*Column{
					{Name: "id", Type: "int", Identity: true},
					{Name: "name", Type: "nvarchar", Length: 50, Null: false},
					{Name: "email", Type: "nvarchar", Length: 255, Null: true, Computed: "lower(name)", Sparse: true},
				},
				Constraints: []*Constraint{
					{
						Name:    "pk_users",
						Kind:    "primary key",
						Columns: []string{"id", "org_id"},
					},
					{
						Name:          "fk_users_org",
						Kind:          "foreign key",
						Columns:       []string{"org_id"},
						Target:        "dbo.orgs",
						TargetColumns: []string{"id"},
					},
					{
						Name:       "ck_age",
						Kind:       "check",
						Expression: "age >= 0",
					},
				},
				Indexes: []*Index{
					{
						Name:     "ix_users_name",
						Kind:     "nonclustered",
						Unique:   true,
						Columns:  []string{"name"},
						Included: []string{"email"},
					},
				},
			},
		},
		Views: []*View{
			{
				Schema: "dbo",
				Name:   "active_users",
				Body:   "\nSELECT id, name FROM dbo.users WHERE status = 'active' AND x = '{{name}}' AND y = '${name}'\n",
				Indexes: []*Index{
					{
						Name:    "ix_active_users_id",
						Kind:    "nonclustered",
						Columns: []string{"id"},
					},
				},
			},
		},
		Procedures: []*Procedure{
			{
				Schema: "dbo",
				Name:   "CreateUser",
				Body:   "\nCREATE PROCEDURE dbo.CreateUser\n@name nvarchar(50)\nAS\nBEGIN\n  INSERT INTO dbo.users (name) VALUES (@name)\nEND\n",
			},
		},
		Functions: []*Function{
			{
				Schema: "dbo",
				Name:   "GetUserCount",
				Body:   "\nCREATE FUNCTION dbo.GetUserCount()\nRETURNS int\nAS\nBEGIN\n  DECLARE @c int = (SELECT COUNT(*) FROM dbo.users)\n  RETURN @c\nEND\n",
			},
		},
		Triggers: []*Trigger{
			{
				Schema: "dbo",
				Name:   "trg_users_insert",
				Body:   "\nCREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT\nAS\nBEGIN\n  -- body with template-looking sequences: {% if %}, {{name}}, ${age}, <!-- {{x}} -->\n  SELECT 1\nEND\n",
			},
		},
		DDLTriggers: []*Trigger{
			{
				Name: "trg_ddl_database",
				Body: "\nCREATE TRIGGER trg_ddl_database ON ALL SERVER FOR DROP_TABLE\nAS\nBEGIN\n  SELECT 1\nEND\n",
			},
		},
		Types: []*Type{
			{Schema: "dbo", Name: "Email", Base: "nvarchar", Length: 255},
		},
		Sequences: []*Sequence{
			{
				Schema:    "dbo",
				Name:      "seq_users",
				Start:     1,
				Minimum:   1,
				Maximum:   100000,
				Increment: new(1),
				Cycle:     true,
			},
		},
		Synonyms: []*Synonym{
			{Schema: "dbo", Name: "Employees", Target: "dbo.users"},
		},
	}
}

// TestDeclarationParity verifies the existing mixed-format input against a
// parser-independent typed expectation. The expectation below is hand-built
// and must not change when the parser is replaced: any format cutover that
// alters what the fixture parses to fails here.
func TestDeclarationParity(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(mixedFile))
	require.NoError(t, err)
	assert.Equal(t, expectedMixedDocument(), doc)
}

func TestParseMixedFile(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(mixedFile))
	require.NoError(t, err)
	require.NotNil(t, doc)
	assert.Equal(t, "dbo", doc.DefaultSchema)

	require.Len(t, doc.Schemas, 1)
	assert.Equal(t, "dbo", doc.Schemas[0].Name)

	require.Len(t, doc.Tables, 1)
	tbl := doc.Tables[0]
	assert.Equal(t, "users", tbl.Name)
	assert.True(t, tbl.Temporal)
	assert.Equal(t, "range", tbl.Partitioning)
	require.Len(t, tbl.Columns, 3)
	assert.Equal(t, "id", tbl.Columns[0].Name)
	assert.Equal(t, "int", tbl.Columns[0].Type)
	assert.True(t, tbl.Columns[0].Identity)
	assert.False(t, tbl.Columns[0].Null) // identity columns are not-null by construction
	assert.Equal(t, "name", tbl.Columns[1].Name)
	assert.Equal(t, "nvarchar", tbl.Columns[1].Type)
	assert.Equal(t, 50, tbl.Columns[1].Length)
	assert.False(t, tbl.Columns[1].Null) // explicit not-null
	assert.Equal(t, "email", tbl.Columns[2].Name)
	assert.Equal(t, "lower(name)", tbl.Columns[2].Computed)
	assert.Equal(t, 255, tbl.Columns[2].Length)
	// absent identity/sparse: false
	assert.False(t, tbl.Columns[2].Identity)
	assert.True(t, tbl.Columns[2].Sparse)

	require.Len(t, tbl.Constraints, 3)
	assert.Equal(t, "pk_users", tbl.Constraints[0].Name)
	assert.Equal(t, "primary key", tbl.Constraints[0].Kind)
	assert.Equal(t, []string{"id", "org_id"}, tbl.Constraints[0].Columns)
	assert.Equal(t, "fk_users_org", tbl.Constraints[1].Name)
	assert.Equal(t, "foreign key", tbl.Constraints[1].Kind)
	assert.Equal(t, []string{"org_id"}, tbl.Constraints[1].Columns)
	assert.Equal(t, "dbo.orgs", tbl.Constraints[1].Target)
	assert.Equal(t, []string{"id"}, tbl.Constraints[1].TargetColumns)
	assert.Equal(t, "ck_age", tbl.Constraints[2].Name)
	assert.Equal(t, "check", tbl.Constraints[2].Kind)
	assert.Equal(t, "age >= 0", tbl.Constraints[2].Expression)

	require.Len(t, tbl.Indexes, 1)
	assert.Equal(t, "ix_users_name", tbl.Indexes[0].Name)
	assert.Equal(t, "nonclustered", tbl.Indexes[0].Kind)
	assert.True(t, tbl.Indexes[0].Unique)
	assert.Equal(t, []string{"name"}, tbl.Indexes[0].Columns)
	assert.Equal(t, []string{"email"}, tbl.Indexes[0].Included)

	require.Len(t, doc.Views, 1)
	assert.Equal(t, "active_users", doc.Views[0].Name)
	assert.Contains(t, doc.Views[0].Body, "{{name}}")
	assert.Contains(t, doc.Views[0].Body, "${name}")
	require.Len(t, doc.Views[0].Indexes, 1)
	assert.Equal(t, "ix_active_users_id", doc.Views[0].Indexes[0].Name)

	require.Len(t, doc.Procedures, 1)
	assert.Equal(t, "CreateUser", doc.Procedures[0].Name)
	assert.Contains(t, doc.Procedures[0].Body, "CREATE PROCEDURE dbo.CreateUser")

	require.Len(t, doc.Functions, 1)
	assert.Equal(t, "GetUserCount", doc.Functions[0].Name)

	require.Len(t, doc.Triggers, 1)
	assert.Equal(t, "trg_users_insert", doc.Triggers[0].Name)
	assert.Contains(t, doc.Triggers[0].Body, "{% if %}")
	assert.Contains(t, doc.Triggers[0].Body, "<!-- {{x}} -->")

	require.Len(t, doc.DDLTriggers, 1)
	assert.Equal(t, "trg_ddl_database", doc.DDLTriggers[0].Name)

	require.Len(t, doc.Types, 1)
	assert.Equal(t, "Email", doc.Types[0].Name)
	assert.Equal(t, "nvarchar", doc.Types[0].Base)
	assert.Equal(t, 255, doc.Types[0].Length)

	require.Len(t, doc.Sequences, 1)
	assert.Equal(t, "seq_users", doc.Sequences[0].Name)
	assert.Equal(t, 1, doc.Sequences[0].Start)
	assert.Equal(t, 1, doc.Sequences[0].Minimum)
	assert.Equal(t, 100000, doc.Sequences[0].Maximum)
	require.NotNil(t, doc.Sequences[0].Increment)
	assert.Equal(t, 1, *doc.Sequences[0].Increment)
	assert.True(t, doc.Sequences[0].Cycle)

	require.Len(t, doc.Synonyms, 1)
	assert.Equal(t, "Employees", doc.Synonyms[0].Name)
	assert.Equal(t, "dbo.users", doc.Synonyms[0].Target)

	assert.Empty(t, doc.Unknown)
}

func TestParseMissingDefaultSchema(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(`schema "dbo" {}`))
	require.NoError(t, err)
	assert.Empty(t, doc.DefaultSchema)
}

func TestUnsupportedKindIsRecordedNotDropped(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
columnstore "orders" {
  body = <<BODY_END

CREATE CLUSTERED COLUMNSTORE INDEX cci_orders ON dbo.orders (id, amount)
BODY_END
}
`))
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	assert.Equal(t, "columnstore", doc.Unknown[0].Kind)
	assert.Equal(t, "orders", doc.Unknown[0].Name)
}

func TestSyntaxErrorNamesLocation(t *testing.T) {
	_, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\ntable \"users\" {\n  column \"id\" {\n    type = \n  }\n}\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "line")
}

func TestUnterminatedBody(t *testing.T) {
	_, err := Parse("strata.hcl", []byte("procedure \"p\" {\n  body = <<BODY_END\n\nSELECT 1\n"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Unterminated")
}

func TestDuplicateAttributeInDifferentSections(t *testing.T) {
	_, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
table "users" {
  column "id" { type = "int" }
  column "id" { type = "int" }
}
`))
	// duplicate columns are a semantic error (validate's job), not a
	// parse error — the parser must not reject them here.
	require.NoError(t, err)
}

func TestUnknownKindSkippedGracefully(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
logins "some_login" {
  body = <<BODY_END

CREATE LOGIN app_admin
BODY_END
}
table "users" {
  column "id" { type = "int" }
}
`))
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	assert.Equal(t, "logins", doc.Unknown[0].Kind)
	require.Len(t, doc.Tables, 1)
	assert.Equal(t, "users", doc.Tables[0].Name)
}

// errorFiles exercises parser failure paths. Files are expected to parse
// with an error; no specific message is asserted beyond a non-empty error.
var errorFiles = []struct {
	name    string
	content string
}{
	{"missing section kind", `"users" {\n}`},
	{"non-schema section without body", `procedure "p"`},
	{"unmatched brace", `table "users" {\n`},
	{"unknown top-level attribute", `note = "hello"`},
	{"bad default_schema value", `default_schema = 42`},
	{"bad default_schema type", `default_schema = ["dbo"]`},
	{"table unknown attribute", `default_schema = "dbo"
table "users" {
  bogus = "x"
}`},
	{"column missing type name", `default_schema = "dbo"
table "users" {
  column 42 {
    type = "int"
  }
}`},
	{"column missing brace", `default_schema = "dbo"
table "users" {
  column "id" type = "int"
}`},
	{"column unknown attribute", `default_schema = "dbo"
table "users" {
  column "id" {
    bogus = "x"
  }
}`},
	{"column bad type shape", `default_schema = "dbo"
table "users" {
  column "id" {
    type = 42
  }
}`},
	{"column bad length shape", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
    length = "fifty"
  }
}`},
	{"column bad null shape", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
    null = "yes"
  }
}`},
	{"column bad identity shape", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
    identity = "yes"
  }
}`},
	{"column bad computed shape", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
    computed = 42
  }
}`},
	{"column bad sparse shape", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
    sparse = "yes"
  }
}`},
	{"constraint missing brace", `default_schema = "dbo"
table "users" {
  constraint "pk" kind = "primary key"
}`},
	{"constraint unknown attribute", `default_schema = "dbo"
table "users" {
  constraint "pk" {
    bogus = "x"
  }
}`},
	{"constraint bad columns shape", `default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = "primary key"
    columns = "id"
  }
}`},
	{"constraint bad kind shape", `default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = 42
  }
}`},
	{"constraint bad target shape", `default_schema = "dbo"
table "users" {
  constraint "fk" {
    kind = "foreign key"
    target_columns = "id"
  }
}`},
	{"index missing brace", `default_schema = "dbo"
table "users" {
  index "ix" kind = "nonclustered"
}`},
	{"index unknown attribute", `default_schema = "dbo"
table "users" {
  index "ix" {
    bogus = "x"
  }
}`},
	{"index bad kind shape", `default_schema = "dbo"
table "users" {
  index "ix" {
    kind = 42
  }
}`},
	{"index bad columns shape", `default_schema = "dbo"
table "users" {
  index "ix" {
    kind = "nonclustered"
    columns = "name"
  }
}`},
	{"index bad include shape", `default_schema = "dbo"
table "users" {
  index "ix" {
    kind = "nonclustered"
    include = 42
  }
}`},
	{"index bad unique shape", `default_schema = "dbo"
table "users" {
  index "ix" {
    kind = "nonclustered"
    unique = "yes"
  }
}`},
	{"bad temporal shape", `default_schema = "dbo"
table "users" {
  temporal = "yes"
}`},
	{"bad partitioning shape", `default_schema = "dbo"
table "users" {
  partitioning = 42
}`},
	{"view unknown attribute", `default_schema = "dbo"
view "active_users" {
  bogus = "x"
}`},
	{"view bad name", `default_schema = "dbo"
view 42 {
  body = <<BODY_END

SELECT 1
BODY_END
}`},
	{"view missing body", `default_schema = "dbo"
view "v" {
}`},
	{"view bad body type", `default_schema = "dbo"
view "v" {
  body = 42
}`},
	{"type unknown attribute", `default_schema = "dbo"
type "T" {
  bogus = "x"
}`},
	{"type bad base shape", `default_schema = "dbo"
type "T" {
  base = 42
}`},
	{"type bad length shape", `default_schema = "dbo"
type "T" {
  base = "int"
  length = "five"
}`},
	{"sequence unknown attribute", `default_schema = "dbo"
sequence "s" {
  bogus = "x"
}`},
	{"sequence bad start shape", `default_schema = "dbo"
sequence "s" {
  start = "one"
}`},
	{"sequence bad maximum shape", `default_schema = "dbo"
sequence "s" {
  maximum = "one"
}`},
	{"sequence bad cycle shape", `default_schema = "dbo"
sequence "s" {
  cycle = "yes"
}`},
	{"synonym unknown attribute", `default_schema = "dbo"
synonym "S" {
  bogus = "x"
}`},
	{"synonym bad target shape", `default_schema = "dbo"
synonym "S" {
  target = 42
}`},
	{"bad escape sequence", `bad_escape = "\\q"`},
	{"unterminated string", `bad_string = "oops`},
	{"unexpected character", `bad! = "x"`},
}

func TestParseErrors(t *testing.T) {
	for _, tc := range errorFiles {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err, "expected parse to fail for %s", tc.name)
		})
	}
}

func TestUnterminatedUnknownSectionFails(t *testing.T) {
	// An unterminated unknown-kind section must report an error instead of
	// silently swallowing the rest of the file.
	_, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
unknown_kind "x" {
  some = "stuff"
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Unclosed configuration block")
}

func TestMalformedUnknownSectionNeverDropsFollowingContent(t *testing.T) {
	// A balanced unknown-kind section does not prevent later declarations.
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
unknown_kind "x" {
  some = "stuff"
}
table "users" {
  column "id" { type = "int" }
}
`))
	require.NoError(t, err)
	require.Len(t, doc.Tables, 1)
	assert.Equal(t, "users", doc.Tables[0].Name)
}

func TestListItemsRequireCommas(t *testing.T) {
	_, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = "primary key"
    columns = ["a" "b"]
  }
}`))
	require.Error(t, err)
}

func TestTrailingQuoteDoesNotPanic(t *testing.T) {
	// A file whose last byte(s) are a quote must error, never panic.
	for _, input := range []string{`"`, `""`, `"` + "\n"} {
		_, err := Parse("strata.hcl", []byte(input))
		require.Error(t, err, "expected parse to fail for %q", input)
	}
}

func TestUnknownDeclarationsAreRecorded(t *testing.T) {
	// Unknown declarations are recorded by the parser and rejected by
	// validation.
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
custom_kind "x" {
  nested = "thing"
}
`))
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	assert.Equal(t, "custom_kind", doc.Unknown[0].Kind)
}

func TestEscapesAndComments(t *testing.T) {
	// Comments are skipped; escapes are decoded; the document round-trips.
	file := `# leading comment
default_schema = "dbo"
schema "dbo" {} // trailing comment
// another comment
synonym "Emp" {
  target = "dbo.users"
}
// final comment`
	doc, err := Parse("strata.hcl", []byte(file))
	require.NoError(t, err)
	assert.Equal(t, "dbo", doc.DefaultSchema)
	require.Len(t, doc.Synonyms, 1)
	assert.Equal(t, "Emp", doc.Synonyms[0].Name)

	// Escapes in plain string values are decoded.
	doc2, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "nvarchar"
    length = 50
    computed = "a\nb\tc\"d\\e"
  }
}
`))
	require.NoError(t, err)
	assert.Equal(t, "a\nb\tc\"d\\e", doc2.Tables[0].Columns[0].Computed)
}

func TestParseTripleStringLiteralRejected(t *testing.T) {
	// Triple-quoted strings are not valid in the declared native subset.
	_, err := Parse("strata.hcl", []byte(`default_schema = """dbo"""`))
	require.Error(t, err)
}

// Additional error-path cases.
var errorFilesMore = []struct {
	name    string
	content string
}{
	{"bad escape", `default_schema = "dbo\q"`},
	{"unterminated list", `default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = "primary key"
    columns = ["a", "b", "c"
  }
}`},
	{"list items must be strings", `default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = "primary key"
    columns = [1, "b"]
  }
}`},
	{"huge number", `default_schema = "dbo"
sequence "s" {
  start = 99999999999999999999
}`},
	{"unknown kind missing brace", `default_schema = "dbo"
unknown_thing "x"`},
	{"view bad name", `default_schema = "dbo"
view 42 {
  body = <<BODY_END

SELECT 1
BODY_END
}`},
	{"procedure bad name", `default_schema = "dbo"
procedure 42 {
  body = <<BODY_END

CREATE PROCEDURE p
BODY_END
}`},
	{"procedure missing body", `default_schema = "dbo"
procedure "p" {
}`},
	{"procedure bad body type", `default_schema = "dbo"
procedure "p" {
  body = 42
}`},
	{"unterminated table section", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"
  }`},
	{"missing section name", `table`},
	{"missing section kind", `"users" {`},
	{"bare number top level", `42`},
}

func TestParseMoreErrors(t *testing.T) {
	for _, tc := range errorFilesMore {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err, "expected parse to fail for %s", tc.name)
		})
	}
}

// Additional error-path cases targeting shared helpers.
var errorFilesThree = []struct {
	name    string
	content string
}{
	{"default_schema missing equals", `default_schema foo`},
	{"unterminated list top level", `default_schema = [`},
	{"schema unbalanced brace", `schema "x" {`},
	{"trigger unbalanced", `trigger "t" {`},
	{"ddl_trigger unbalanced", `ddl_trigger "t" {`},
	{"procedure trailing garbage", `procedure "p" { body = "SELECT 1" extra }`},
	{"trigger bad body type", `trigger "t" {
  body = 42
}`},
	{"trigger missing body", `trigger "t" {
}`},
	{"sequence missing closing", `sequence "s" {
  start = 1`},
	{"synonym missing closing", `synonym "s" {
  target = "dbo.users"`},
	{"type missing closing", `type "T" {
  base = "int"`},
}

func TestUnknownKindWithNestedBracesSkipsCleanly(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
custom_kind "x" { nested = { } }
table "users" {
  column "id" { type = "int" }
}
`))
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	assert.Equal(t, "custom_kind", doc.Unknown[0].Kind)
	require.Len(t, doc.Tables, 1)
}

func TestParseMoreErrors2(t *testing.T) {
	for _, tc := range errorFilesThree {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err, "expected parse to fail for %s", tc.name)
		})
	}
}

func TestSequenceCycleFalseAndBodedSchema(t *testing.T) {
	// A cycle=false sequence parses as an explicit false; a bodied schema too.
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
sequence "s" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
`))
	require.NoError(t, err)
	assert.Equal(t, "dbo", doc.Schemas[0].Name)
	require.Len(t, doc.Sequences, 1)
	assert.False(t, doc.Sequences[0].Cycle)
}

func TestUnterminatedSections(t *testing.T) {
	// Each unterminated section fails with an error.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"column", `default_schema = "dbo"
table "users" {
  column "id" {
    type = "int"`},
		{"constraint", `default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = "primary key"`},
		{"index", `default_schema = "dbo"
table "users" {
  index "ix" {
    kind = "nonclustered"`},
		{"view", `default_schema = "dbo"
view "v" {
  body = <<BODY_END

SELECT 1
BODY_END
`},
		{"procedure", `default_schema = "dbo"
procedure "p" {
  body = <<BODY_END

CREATE PROCEDURE p
`},
		{"synonym", `default_schema = "dbo"
synonym "s" {
  target = "dbo.users"
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.body))
			require.Error(t, err, "expected parse to fail for unterminated %s", tc.name)
		})
	}
}

func TestTableBodyNonAttribute(t *testing.T) {
	// A number inside a table body is not an attribute.
	_, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
table "t" {
  42
}`))
	require.Error(t, err)
}

func TestParseIdentityColumnDefaultsToNotNull(t *testing.T) {
	// An identity column with no explicit null declaration is not-null by
	// construction — the engine never compares against a nullable live
	// identity column, which SQL Server refuses.
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "t" {
  column "id" {
    type = "int"
    identity = true
  }
}
`))
	require.NoError(t, err)
	assert.False(t, doc.Tables[0].Columns[0].Null)
}

func TestParseIdentityColumnWithExplicitNotNull(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "t" {
  column "id" {
    type = "int"
    identity = true
    null = false
  }
}
`))
	require.NoError(t, err)
	assert.False(t, doc.Tables[0].Columns[0].Null)
}

func TestParseIdentityColumnWithExplicitNullableIsCarried(t *testing.T) {
	// An explicit null = true alongside identity = true is carried as
	// declared — the comparison layer refuses it, never the parser.
	doc, err := Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
table "t" {
  column "id" {
    type = "int"
    identity = true
    null = true
  }
}
`))
	require.NoError(t, err)
	assert.True(t, doc.Tables[0].Columns[0].Null)
}

const (
	decomposedUni  = "e\u0301" // "é" written decomposed: e + COMBINING ACUTE ACCENT
	precomposedUni = "\u00e9"  // precomposed "é"
)

// TestDecodeLiteralPreservesBytes pins the lossless-decoding guarantee from
// the declaration spec: decoded strings are exactly the represented UTF-8
// bytes — no Unicode normalization, no line-ending conversion, no trimming.
func TestDecodeLiteralPreservesBytes(t *testing.T) {
	t.Run("heredoc body keeps decomposed and precomposed spellings", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"p\" {\n  body = <<BODY_END\n-- caf"+decomposedUni+" pre"+precomposedUni+"\nBODY_END\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, "-- caf"+decomposedUni+" pre"+precomposedUni+"\n", doc.Procedures[0].Body)
	})

	t.Run("quoted body keeps bytes and has no final newline", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"p\" {\n  body = \"caf"+decomposedUni+"\\nSELECT 1\"\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, "caf"+decomposedUni+"\nSELECT 1", doc.Procedures[0].Body)
	})

	t.Run("label keeps its decomposed spelling", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"caf"+decomposedUni+"\" {\n  body = <<BODY_END\n\nSELECT 1\nBODY_END\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, "caf"+decomposedUni, doc.Procedures[0].Name)
	})

	t.Run("computed and check expressions keep bytes", func(t *testing.T) {
		src := "default_schema = \"dbo\"\ntable \"t\" {\n" +
			"  column \"c\" {\n    type = \"nvarchar\"\n    computed = \"lower('caf" + decomposedUni + "')\"\n  }\n" +
			"  constraint \"ck\" {\n    kind = \"check\"\n    expression = \"c = 'caf" + decomposedUni + "'\"\n  }\n}\n"
		doc, err := Parse("strata.hcl", []byte(src))
		require.NoError(t, err)
		assert.Equal(t, "lower('caf"+decomposedUni+"')", doc.Tables[0].Columns[0].Computed)
		assert.Equal(t, "c = 'caf"+decomposedUni+"'", doc.Tables[0].Constraints[0].Expression)
	})

	t.Run("tuple elements keep bytes", func(t *testing.T) {
		src := "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"pk\" {\n    kind = \"primary key\"\n    columns = [\"caf" + decomposedUni + "\"]\n  }\n}\n"
		doc, err := Parse("strata.hcl", []byte(src))
		require.NoError(t, err)
		assert.Equal(t, []string{"caf" + decomposedUni}, doc.Tables[0].Constraints[0].Columns)
	})

	t.Run("heredoc CRLF payload is preserved exactly", func(t *testing.T) {
		src := "default_schema = \"dbo\"\nprocedure \"p\" {\n  body = <<BODY_END\r\nline1\r\nline2\r\nBODY_END\r\n}\n"
		doc, err := Parse("strata.hcl", []byte(src))
		require.NoError(t, err)
		assert.Equal(t, "line1\r\nline2\r\n", doc.Procedures[0].Body)
	})

	t.Run("heredoc LF payload ends with its final newline", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"p\" {\n  body = <<BODY_END\nSELECT 1\nBODY_END\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, "SELECT 1\n", doc.Procedures[0].Body)
	})
}

// TestDecodeLiteralEscapeSpellings pins the native escape spellings from the
// spec's migration guidance: $${ → ${, %%{ → %{, $$${ → $${, %%%{ → %%{.
func TestDecodeLiteralEscapeSpellings(t *testing.T) {
	const want = "${a} %{b} $${c} %%{d}"

	t.Run("quoted string", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"p\" {\n  body = \"$${a} %%{b} $$${c} %%%{d}\"\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, want, doc.Procedures[0].Body)
	})

	t.Run("heredoc", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"p\" {\n  body = <<BODY_END\n$${a} %%{b} $$${c} %%%{d}\nBODY_END\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, want+"\n", doc.Procedures[0].Body)
	})

	t.Run("label", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nprocedure \"p$${x}q%%{y}\" {\n  body = <<BODY_END\n\nSELECT 1\nBODY_END\n}\n"))
		require.NoError(t, err)
		assert.Equal(t, "p${x}q%{y}", doc.Procedures[0].Name)
	})
}

// TestDecodeLiteralRejectsTemplates pins that interpolation, directive, and
// non-literal forms are rejected with a located diagnostic and never
// evaluated — including constant interpolations mixed with literal text,
// which previously panicked inside cty.
func TestDecodeLiteralRejectsTemplates(t *testing.T) {
	proc := func(value string) string {
		return "default_schema = \"dbo\"\nprocedure \"p\" {\n  body = " + value + "\n}\n"
	}
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"mixed constant boolean interpolation", proc(`"x${true}y"`), "interpolation or directive"},
		{"mixed constant number interpolation", proc(`"x${1}y"`), "interpolation or directive"},
		{"variable interpolation", proc(`"x${var.y}z"`), "interpolation or directive"},
		{"function call interpolation", proc(`"x${f(1)}y"`), "interpolation or directive"},
		{"directive sequence", proc(`"x%{if y}z%{endif}w"`), "interpolation or directive"},
		{"heredoc unescaped interpolation", proc("<<BODY_END\nSELECT ${x}\nBODY_END"), "interpolation or directive"},
		{"pure interpolation value", proc(`"${1}"`), "must be a quoted string or a plain heredoc"},
		{"indented heredoc", proc("<<-BODY_END\n  SELECT 1\n  BODY_END"), "indented (<<-) heredocs are not supported"},
		{"constant arithmetic", "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = 1 + 1\n  }\n}\n", "must be a quoted string"},
		{"variable reference", "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = var.t\n  }\n}\n", "must be a quoted string"},
		{"comprehension in tuple", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"pk\" {\n    kind = \"primary key\"\n    columns = [for s in [\"a\"]: s]\n  }\n}\n", "must be a list of quoted strings"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), "line")
		})
	}
}

// TestDecodeIntBounds pins the declaration integer range: the platform
// maximum is accepted, one more fails before engine-specific declaration
// checks, fractional forms are rejected, and only the signed integer
// attributes (identity and sequence integers) accept a negative.
func TestDecodeIntBounds(t *testing.T) {
	maxInt, overInt := "9223372036854775807", "9223372036854775808"
	if strconv.IntSize == 32 {
		maxInt, overInt = "2147483647", "2147483648"
	}
	seq := func(start string) string {
		return "default_schema = \"dbo\"\nsequence \"s\" {\n  start = " + start + "\n}\n"
	}

	t.Run("platform maximum is accepted", func(t *testing.T) {
		want, cerr := strconv.Atoi(maxInt)
		require.NoError(t, cerr)
		doc, err := Parse("strata.hcl", []byte(seq(maxInt)))
		require.NoError(t, err)
		assert.Equal(t, want, doc.Sequences[0].Start)
	})

	t.Run("overflow fails before engine-specific checks", func(t *testing.T) {
		// With an overflowing integer and an unknown SQL Server built-in type
		// name in the same file, the overflow is reported and the type-name
		// diagnostic never appears: parsing fails before domain validation.
		src := "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = \"bogus_type_name\"\n  }\n}\nsequence \"s\" {\n  start = " + overInt + "\n}\n"
		_, err := Parse("strata.hcl", []byte(src))
		require.Error(t, err)
		assert.Contains(t, err.Error(), overInt)
		assert.NotContains(t, err.Error(), "bogus_type_name")
		assert.Contains(t, err.Error(), "line")
	})

	t.Run("fractional literals are rejected", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(seq("1.5")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "decimal integer")
	})

	t.Run("negative length remains rejected", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = \"varchar(50)\"\n    length = -1\n  }\n}\n"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "non-negative decimal integer")
	})

	t.Run("negative sequence start is accepted", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte(seq("-1")))
		require.NoError(t, err)
		assert.Equal(t, -1, doc.Sequences[0].Start)
	})
}

// TestLegacyBracelessSchemaRejected pins that a legacy schema declaration
// without braces is refused by the native parser, with no rewrite.
func TestLegacyBracelessSchemaRejected(t *testing.T) {
	_, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nschema \"dbo\"\n"))
	require.Error(t, err)
}

// TestNativeLayoutAndLabelRules pins the native-HCL layout rules and label
// enforcement from the declaration spec: a multiline tuple does not change
// the declaration, and bare, extra, or missing labels plus duplicate
// attributes in one body are rejected at their source with located
// diagnostics. The same attribute name in separate valid blocks stays
// allowed — mixedFile repeats type and null across column blocks.
func TestNativeLayoutAndLabelRules(t *testing.T) {
	t.Run("multiline tuple parses to the same declaration", func(t *testing.T) {
		src := "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"pk\" {\n    kind = \"primary key\"\n    columns = [\n      \"id\",\n      \"org_id\",\n    ]\n  }\n}\n"
		doc, err := Parse("strata.hcl", []byte(src))
		require.NoError(t, err)
		assert.Equal(t, []string{"id", "org_id"}, doc.Tables[0].Constraints[0].Columns)
	})

	t.Run("bare block label is rejected", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\nschema dbo {}\n"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "unquoted label")
		assert.Contains(t, err.Error(), "line")
	})

	t.Run("extra block label is rejected", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\ntable \"a\" \"b\" {}\n"))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "exactly one label")
		assert.Contains(t, err.Error(), "line")
	})

	t.Run("missing block label is rejected", func(t *testing.T) {
		src := "default_schema = \"dbo\"\ntable \"t\" {\n  column {\n    type = \"int\"\n  }\n}\n"
		_, err := Parse("strata.hcl", []byte(src))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "requires exactly one label")
		assert.Contains(t, err.Error(), "line")
	})

	t.Run("duplicate attribute in one body is rejected at its source", func(t *testing.T) {
		src := "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = \"int\"\n    type = \"bigint\"\n  }\n}\n"
		_, err := Parse("strata.hcl", []byte(src))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "type")
		assert.Contains(t, err.Error(), "line")
	})
}

// TestParserShapeRejections pins the located shape rejections for every
// object kind: non-empty schema bodies, unknown nested blocks, unquoted
// labels, wrong-shaped attribute values, and error propagation out of
// nested decoders.
func TestParserShapeRejections(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"default_schema as block", "default_schema { }\n", "must be an attribute, not a block"},
		{"schema with attribute body", "default_schema = \"dbo\"\nschema \"x\" {\n  foo = 1\n}\n", "must be an empty body"},
		{"schema with nested block body", "default_schema = \"dbo\"\nschema \"x\" {\n  table \"y\" {}\n}\n", "must be an empty body"},
		{"unknown table nested block", "default_schema = \"dbo\"\ntable \"t\" {\n  view \"v\" {}\n}\n", "unknown table nested block"},
		{"unknown column nested block", "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = \"int\"\n    index \"i\" {}\n  }\n}\n", "unknown column nested block"},
		{"bare constraint label", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint pk {\n    kind = \"primary key\"\n  }\n}\n", "unquoted label"},
		{"unknown constraint nested block", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"pk\" {\n    kind = \"primary key\"\n    column \"c\" {}\n  }\n}\n", "unknown constraint nested block"},
		{"wrong-shaped constraint target", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"fk\" {\n    kind = \"foreign key\"\n    target = 42\n  }\n}\n", "must be a quoted string"},
		{"wrong-shaped check expression", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"ck\" {\n    kind = \"check\"\n    expression = 42\n  }\n}\n", "must be a quoted string"},
		{"bare index label", "default_schema = \"dbo\"\ntable \"t\" {\n  index ix {\n    columns = [\"a\"]\n  }\n}\n", "unquoted label"},
		{"unknown index nested block", "default_schema = \"dbo\"\ntable \"t\" {\n  index \"ix\" {\n    columns = [\"a\"]\n    column \"c\" {}\n  }\n}\n", "unknown index nested block"},
		{"invalid index inside view", "default_schema = \"dbo\"\nview \"v\" {\n  body = <<BODY_END\n\nSELECT 1\nBODY_END\n  index ix {\n    columns = [\"a\"]\n  }\n}\n", "unquoted label"},
		{"unknown view nested block", "default_schema = \"dbo\"\nview \"v\" {\n  body = <<BODY_END\n\nSELECT 1\nBODY_END\n  column \"c\" {}\n}\n", "unknown view nested block"},
		{"nested block in procedure", "default_schema = \"dbo\"\nprocedure \"p\" {\n  body = <<BODY_END\n\nSELECT 1\nBODY_END\n  index \"i\" {}\n}\n", "unexpected nested block"},
		{"unknown procedure attribute", "default_schema = \"dbo\"\nprocedure \"p\" {\n  body = <<BODY_END\n\nSELECT 1\nBODY_END\n  bogus = 1\n}\n", "unknown procedure attribute"},
		{"unknown type nested block", "default_schema = \"dbo\"\ntype \"Email\" {\n  base = \"nvarchar\"\n  column \"c\" {}\n}\n", "unknown type nested block"},
		{"bare sequence label", "default_schema = \"dbo\"\nsequence s {\n  start = 1\n}\n", "unquoted label"},
		{"wrong-shaped sequence minimum", "default_schema = \"dbo\"\nsequence \"s\" {\n  minimum = \"x\"\n}\n", "must be a decimal integer"},
		{"wrong-shaped sequence increment", "default_schema = \"dbo\"\nsequence \"s\" {\n  increment = 1.5\n}\n", "decimal integer"},
		{"bare synonym label", "default_schema = \"dbo\"\nsynonym Emp {\n  target = \"dbo.users\"\n}\n", "unquoted label"},
		{"interpolation inside tuple element", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"pk\" {\n    kind = \"primary key\"\n    columns = [\"a\", \"x${y}z\"]\n  }\n}\n", "interpolation or directive"},
		{"heredoc for non-body attribute", "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = <<E\n\nint\nE\n  }\n}\n", "only allowed for procedural bodies"},
		{"heredoc in tuple element", "default_schema = \"dbo\"\ntable \"t\" {\n  constraint \"pk\" {\n    kind = \"primary key\"\n    columns = [\n      <<E\na\nE\n    ]\n  }\n}\n", "only allowed for procedural bodies"},
		{"null for boolean attribute", "default_schema = \"dbo\"\ntable \"t\" {\n  column \"c\" {\n    type = \"int\"\n  }\n  temporal = null\n}\n", "must be a boolean"},
		{"null for integer attribute", "default_schema = \"dbo\"\nsequence \"s\" {\n  start = null\n}\n", "must be a decimal integer"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
			assert.Contains(t, err.Error(), "line")
		})
	}
}

// TestParseIndexKindDefaultsToNonclustered pins the omitted-kind default:
// an index block without `kind` declares a nonclustered, non-unique index.
func TestParseIndexKindDefaultsToNonclustered(t *testing.T) {
	doc, err := Parse("strata.hcl", []byte("default_schema = \"dbo\"\ntable \"t\" {\n  index \"ix\" {\n    columns = [\"a\"]\n  }\n}\n"))
	require.NoError(t, err)
	assert.Equal(t, "nonclustered", doc.Tables[0].Indexes[0].Kind)
	assert.False(t, doc.Tables[0].Indexes[0].Unique)
}
