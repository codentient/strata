package desired

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const mixedFile = `default_schema = "dbo"

// leading line comment
schema "dbo"  # trailing line comment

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
  body = """
SELECT id, name FROM dbo.users WHERE status = 'active' AND x = '{{name}}' AND y = '${name}'
"""
  index "ix_active_users_id" {
    kind = "nonclustered"
    columns = ["id"]
  }
}

procedure "CreateUser" {
  body = """
CREATE PROCEDURE dbo.CreateUser
@name nvarchar(50)
AS
BEGIN
  INSERT INTO dbo.users (name) VALUES (@name)
END
"""
}

function "GetUserCount" {
  body = """
CREATE FUNCTION dbo.GetUserCount()
RETURNS int
AS
BEGIN
  DECLARE @c int = (SELECT COUNT(*) FROM dbo.users)
  RETURN @c
END
"""
}

trigger "trg_users_insert" {
  body = """
CREATE TRIGGER dbo.trg_users_insert ON dbo.users AFTER INSERT
AS
BEGIN
  -- body with template-looking sequences: {% if %}, {{name}}, ${age}, <!-- {{x}} -->
  SELECT 1
END
"""
}

ddl_trigger "trg_ddl_database" {
  body = """
CREATE TRIGGER trg_ddl_database ON ALL SERVER FOR DROP_TABLE
AS
BEGIN
  SELECT 1
END
"""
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

func TestParseMixedFile(t *testing.T) {
	doc, err := Parse(mixedFile)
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
	assert.Equal(t, 1, doc.Sequences[0].Increment)
	assert.True(t, doc.Sequences[0].Cycle)

	require.Len(t, doc.Synonyms, 1)
	assert.Equal(t, "Employees", doc.Synonyms[0].Name)
	assert.Equal(t, "dbo.users", doc.Synonyms[0].Target)

	assert.Empty(t, doc.Unknown)
}

func TestParseMissingDefaultSchema(t *testing.T) {
	doc, err := Parse(`schema "dbo"`)
	require.NoError(t, err)
	assert.Empty(t, doc.DefaultSchema)
}

func TestRoundTripPreservesBodiesByteExact(t *testing.T) {
	// Mixed typed sections and raw bodies, including bodies containing
	// template-looking sequences, must round-trip byte-exactly.
	doc, err := Parse(mixedFile)
	require.NoError(t, err)

	out := doc.Serialize()
	assert.Contains(t, out, "{{name}}")
	assert.Contains(t, out, "${name}")
	assert.Contains(t, out, "<!-- {{x}} -->")

	reparsed, err := Parse(out)
	require.NoError(t, err)
	assert.Equal(t, doc, reparsed)
}

func TestRoundTripEmptyTable(t *testing.T) {
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
table "empty_table" {
  column "id" {
    type = "int"
  }
}
`)
	require.NoError(t, err)
	out := doc.Serialize()
	reparsed, err := Parse(out)
	require.NoError(t, err)
	assert.Equal(t, doc, reparsed)
}

func TestUnsupportedKindIsRecordedNotDropped(t *testing.T) {
	doc, err := Parse(`default_schema = "dbo"
columnstore "orders" {
  body = """
CREATE CLUSTERED COLUMNSTORE INDEX cci_orders ON dbo.orders (id, amount)
"""
}
`)
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	assert.Equal(t, "columnstore", doc.Unknown[0].Kind)
	assert.Equal(t, "orders", doc.Unknown[0].Name)
}

func TestSyntaxErrorNamesLocation(t *testing.T) {
	_, err := Parse("default_schema = \"dbo\"\ntable \"users\" {\n  column \"id\" {\n    type = \n  }\n}\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "line")
}

func TestUnterminatedBody(t *testing.T) {
	_, err := Parse("procedure \"p\" {\n  body = \"\"\"\n  SELECT 1\n")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unterminated")
}

func TestDuplicateAttributeInDifferentSections(t *testing.T) {
	_, err := Parse(`default_schema = "dbo"
table "users" {
  column "id" { type = "int" }
  column "id" { type = "int" }
}
`)
	// duplicate columns are a semantic error (validate's job), not a
	// parse error — the parser must not reject them here.
	require.NoError(t, err)
}

func TestUnknownKindSkippedGracefully(t *testing.T) {
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
logins "some_login" {
  body = """
CREATE LOGIN app_admin
"""
}
table "users" {
  column "id" { type = "int" }
}
`)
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
  body = """
SELECT 1
"""
}`},
	{"view missing body", `default_schema = "dbo"
view "v" {
}`},
	{"view bad body type", `default_schema = "dbo"
view "v" {
  body = "SELECT 1"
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
			_, err := Parse(tc.content)
			require.Error(t, err, "expected parse to fail for %s", tc.name)
		})
	}
}

func TestUnterminatedUnknownSectionFails(t *testing.T) {
	// An unterminated unknown-kind section must report an error instead of
	// silently swallowing the rest of the file.
	_, err := Parse(`default_schema = "dbo"
schema "dbo"
unknown_kind "x" {
  some = "stuff"
`)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unterminated")
	assert.Contains(t, err.Error(), "x")
}

func TestMalformedUnknownSectionNeverDropsFollowingContent(t *testing.T) {
	// A balanced unknown-kind section does not prevent later declarations.
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
unknown_kind "x" {
  some = "stuff"
}
table "users" {
  column "id" { type = "int" }
}
`)
	require.NoError(t, err)
	require.Len(t, doc.Tables, 1)
	assert.Equal(t, "users", doc.Tables[0].Name)
}

func TestListItemsRequireCommas(t *testing.T) {
	_, err := Parse(`default_schema = "dbo"
table "users" {
  constraint "pk" {
    kind = "primary key"
    columns = ["a" "b"]
  }
}`)
	require.Error(t, err)
}

func TestTrailingQuoteDoesNotPanic(t *testing.T) {
	// A file whose last byte(s) are a quote must error, never panic.
	for _, input := range []string{`"`, `""`, `"` + "\n"} {
		_, err := Parse(input)
		require.Error(t, err, "expected parse to fail for %q", input)
	}
}

func TestSerializeOmitsUnknownDeclarations(t *testing.T) {
	// Unknown declarations are recorded by the parser and rejected by
	// validation; serialization emits only supported declarations.
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
custom_kind "x" {
  nested = "thing"
}
`)
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	out := doc.Serialize()
	assert.NotContains(t, out, "custom_kind")
}

func TestEscapesAndComments(t *testing.T) {
	// Comments are skipped; escapes are decoded; the document round-trips.
	file := `# leading comment
default_schema = "dbo"
schema "dbo" // trailing comment
// another comment
synonym "Emp" {
  target = "dbo.users"
}
// final comment`
	doc, err := Parse(file)
	require.NoError(t, err)
	assert.Equal(t, "dbo", doc.DefaultSchema)
	require.Len(t, doc.Synonyms, 1)
	assert.Equal(t, "Emp", doc.Synonyms[0].Name)

	// Escapes in plain string values are decoded.
	doc2, err := Parse(`default_schema = "dbo"
table "t" {
  column "c" {
    type = "nvarchar"
    length = 50
    computed = "a\nb\tc\"d\\e"
  }
}
`)
	require.NoError(t, err)
	assert.Equal(t, "a\nb\tc\"d\\e", doc2.Tables[0].Columns[0].Computed)
}

func TestParseTripleStringLiteral(t *testing.T) {
	// A triple-quoted string in a plain value position parses as a string.
	doc, err := Parse(`default_schema = """dbo"""`)
	require.NoError(t, err)
	assert.Equal(t, "dbo", doc.DefaultSchema)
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
  body = """
SELECT 1
"""
}`},
	{"procedure bad name", `default_schema = "dbo"
procedure 42 {
  body = """
CREATE PROCEDURE p
"""
}`},
	{"procedure missing body", `default_schema = "dbo"
procedure "p" {
}`},
	{"procedure bad body type", `default_schema = "dbo"
procedure "p" {
  body = "CREATE PROCEDURE p"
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
			_, err := Parse(tc.content)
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
	{"procedure trailing garbage", `procedure "p" { body = """
SELECT 1
""" extra }`},
	{"trigger bad body type", `trigger "t" {
  body = "SELECT 1"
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
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
custom_kind "x" { nested = { } }
table "users" {
  column "id" { type = "int" }
}
`)
	require.NoError(t, err)
	require.Len(t, doc.Unknown, 1)
	assert.Equal(t, "custom_kind", doc.Unknown[0].Kind)
	require.Len(t, doc.Tables, 1)
}

func TestParseMoreErrors2(t *testing.T) {
	for _, tc := range errorFilesThree {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.content)
			require.Error(t, err, "expected parse to fail for %s", tc.name)
		})
	}
}

func TestSerializeCycleFalseAndBodedSchema(t *testing.T) {
	// A cycle=false sequence serializes explicitly; a bodied schema too.
	doc, err := Parse(`default_schema = "dbo"
schema "dbo" {}
sequence "s" {
  start = 1
  minimum = 1
  maximum = 100
  increment = 1
  cycle = false
}
`)
	require.NoError(t, err)
	assert.Equal(t, "dbo", doc.Schemas[0].Name)
	out := doc.Serialize()
	assert.Contains(t, out, "cycle = false")
	assert.Contains(t, out, `schema "dbo"`)
	reparsed, err := Parse(out)
	require.NoError(t, err)
	assert.Equal(t, doc, reparsed)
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
  body = """
SELECT 1
"""`},
		{"procedure", `default_schema = "dbo"
procedure "p" {
  body = """
CREATE PROCEDURE p
"""
`},
		{"synonym", `default_schema = "dbo"
synonym "s" {
  target = "dbo.users"
`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.body)
			require.Error(t, err, "expected parse to fail for unterminated %s", tc.name)
		})
	}
}

func TestTableBodyNonAttribute(t *testing.T) {
	// A number inside a table body is not an attribute.
	_, err := Parse(`default_schema = "dbo"
table "t" {
  42
}`)
	require.Error(t, err)
}

func TestParseIdentityColumnDefaultsToNotNull(t *testing.T) {
	// An identity column with no explicit null declaration is not-null by
	// construction — the engine never compares against a nullable live
	// identity column, which SQL Server refuses.
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
table "t" {
  column "id" {
    type = "int"
    identity = true
  }
}
`)
	require.NoError(t, err)
	assert.False(t, doc.Tables[0].Columns[0].Null)
}

func TestParseIdentityColumnWithExplicitNotNull(t *testing.T) {
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
table "t" {
  column "id" {
    type = "int"
    identity = true
    null = false
  }
}
`)
	require.NoError(t, err)
	assert.False(t, doc.Tables[0].Columns[0].Null)
}

func TestParseIdentityColumnWithExplicitNullableIsCarried(t *testing.T) {
	// An explicit null = true alongside identity = true is carried as
	// declared — the comparison layer refuses it, never the parser.
	doc, err := Parse(`default_schema = "dbo"
schema "dbo"
table "t" {
  column "id" {
    type = "int"
    identity = true
    null = true
  }
}
`)
	require.NoError(t, err)
	assert.True(t, doc.Tables[0].Columns[0].Null)
}
