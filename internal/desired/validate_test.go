package desired

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// validFile is a minimal well-formed desired-state document with both
// tables the FK references, so the file is clean.
func validFile() string {
	return `default_schema = "dbo"

schema "dbo" {}
table "orgs" {
  column "id" {
    type = "bigint"
  }
}

table "users" {
  column "id" {
    type = "int"
    identity = true
  }
  column "org_id" {
    type = "bigint"
  }
  constraint "pk_users" {
    kind = "primary key"
    columns = ["id"]
  }
  constraint "fk_users_org" {
    kind = "foreign key"
    columns = ["org_id"]
    target = "dbo.orgs"
    target_columns = ["id"]
  }
  index "ix_users_id" {
    kind = "nonclustered"
    columns = ["id"]
  }
}

view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE id > 0
BODY_END
}

procedure "sp_do_work" {
  body = <<BODY_END

SELECT 1
BODY_END
}

function "fn_status" {
  body = <<BODY_END

RETURNS int
BEGIN RETURN 1 END
BODY_END
}

trigger "tr_users_insert" {
  body = <<BODY_END

AFTER INSERT ON dbo.users
AS BEGIN SELECT 1 END
BODY_END
}

ddl_trigger "tr_ddl_db" {
  body = <<BODY_END

AFTER CREATE TABLE ON DATABASE
AS BEGIN SELECT 1 END
BODY_END
}

type "money_usd" {
  base = "money"
}

sequence "seq_users" {
  start = 1
  minimum = 0
  maximum = 9999
  increment = 1
  cycle = true
}

synonym "sync_orgs" {
  target = "dbo.orgs"
}
`
}

func parseAndValidate(t *testing.T, file string) []Diagnostic {
	t.Helper()
	doc, err := Parse("strata.hcl", []byte(file))
	require.NoError(t, err, "test file must parse cleanly")
	return Validate(doc)
}

func assertClean(t *testing.T, file string) {
	t.Helper()
	require.Empty(t, parseAndValidate(t, file))
}

func assertRule(t *testing.T, file string, rule string) {
	t.Helper()
	diags := parseAndValidate(t, file)
	require.NotEmpty(t, diags, "expected a %q diagnostic", rule)
	for _, d := range diags {
		if strings.Contains(strings.ToLower(d.Rule), strings.ToLower(rule)) {
			return
		}
	}
	t.Fatalf("expected rule %q in %v — got %v", rule, diags, joinDiags(diags))
}

func joinDiags(diags []Diagnostic) string {
	var parts []string
	for _, d := range diags {
		parts = append(parts, d.String())
	}
	return strings.Join(parts, "; ")
}

func TestValidateAcceptsWellFormedFile(t *testing.T) {
	assertClean(t, validFile())
}

func TestValidateRejectsMissingDefaultSchema(t *testing.T) {
	file := strings.Replace(validFile(), `default_schema = "dbo"

`, "", 1)
	assertRule(t, file, "required")
}

func TestValidateRejectsUnresolvableDefaultSchema(t *testing.T) {
	file := strings.Replace(validFile(), `default_schema = "dbo"`, `default_schema = "bogus"`, 1)
	assertRule(t, file, "unresolvable")
}

func TestValidateRejectsDuplicateSchema(t *testing.T) {
	file := validFile() + `
schema "dbo" {}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateRejectsDuplicateDDLTrigger(t *testing.T) {
	file := validFile() + `
ddl_trigger "tr_ddl_db" {
  body = <<BODY_END

AFTER CREATE TABLE ON DATABASE
BODY_END
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateRejectsDuplicateSchemaScopedObject(t *testing.T) {
	file := validFile() + `
view "active_users" {
  body = <<BODY_END

SELECT 1
BODY_END
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateRejectsDuplicateColumn(t *testing.T) {
	file := validFile() + `
table "dup_cols" {
  column "id" {
    type = "int"
  }
  column "id" {
    type = "bigint"
  }
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateRejectsDuplicateIndex(t *testing.T) {
	file := validFile() + `
table "dup_idx" {
  column "id" {
    type = "int"
  }
  index "ix_dup" {
    kind = "nonclustered"
    columns = ["id"]
  }
  index "ix_dup" {
    kind = "clustered"
    columns = ["id"]
  }
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateRejectsDuplicateConstraint(t *testing.T) {
	// Two tables may NOT share a namespace with the same constraint name —
	// constraints are schema-scoped, so declaring the same name twice is a
	// duplicate even across tables.
	file := validFile() + `
table "dup_cons" {
  column "id" {
    type = "int"
  }
  constraint "pk_users" {
    kind = "primary key"
    columns = ["id"]
  }
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateRejectsUnsupportedFKTargetForm(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `target = "dbo.orgs"`, `target = "mydb.dbo.orgs"`, 1)
	assertRule(t, file, "unsupported foreign-key target form")
}

func TestValidateRejectsEmptyFKTarget(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `target = "dbo.orgs"`, `target = ""`, 1)
	assertRule(t, file, "required")
}

func TestValidateRejectsUnqualifiedFKTargetNotDeclared(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `target = "dbo.orgs"`, `target = "missing"`, 1)
	assertRule(t, file, "foreign key target not declared")
}

func TestValidateRejectsSchemaQualifiedFKTargetWithUndeclaredSchema(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `target = "dbo.orgs"`, `target = "bogus.orgs"`, 1)
	assertRule(t, file, "unresolved reference")
}

func TestValidateAcceptsSchemaQualifiedFKTargetDeclared(t *testing.T) {
	assertClean(t, validFile())
}

func TestValidateRejectsUnknownTypeName(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "banana"`, 1)
	assertRule(t, file, "unknown type name")
}

func TestValidateRejectsBuiltinTypeMissingParameter(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "varchar"`, 1)
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsBuiltinTypeTooManyParameters(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "decimal(10, 3, 4)"`, 1)
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsBuiltinTypeNonIntegerParameter(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "varchar(abc)"`, 1)
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsBuiltinTypeEmptyParameterList(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "varchar()"`, 1)
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateAcceptsOptionalPrecisionOnlyDecimal(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "decimal(18)"`, 1)
	assertClean(t, file)
}

func TestValidateAcceptsMaxParameterOnLengthBoundedTypes(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `type = "int"`, `type = "nvarchar(max)"`, 1)
	assertClean(t, file)
}

func TestValidateRejectsInvalidUDTBase(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `base = "money"`, `base = "banana"`, 1)
	assertRule(t, file, "unknown type name")
}

func TestValidateRejectsEngineDerivedObject(t *testing.T) {
	file := validFile() + `
history_table "users_history" {
  body = <<BODY_END

SELECT 1
BODY_END
}
`
	assertRule(t, file, "engine-derived object")
}

func TestValidateRejectsUnsupportedKind(t *testing.T) {
	file := validFile() + `
fulltext_index "fi_data" {
  columns = ["name"]
}
`
	assertRule(t, file, "unsupported kind")
}

func TestValidateRejectsEmptySynonymTarget(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"`, `synonym "sync_orgs" {
  target = ""`, 1)
	assertRule(t, file, "required")
}

func TestValidateRejectsFourPartSynonymTarget(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"`, `synonym "sync_orgs" {
  target = "mydb.dbo.orgs"`, 1)
	assertRule(t, file, "unsupported synonym target form")
}

func TestValidateRejectsUndeclaredSynonymTarget(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"`, `synonym "sync_orgs" {
  target = "dbo.missing"`, 1)
	assertRule(t, file, "unsupported synonym target")
}

func TestValidateRejectsSynonymChain(t *testing.T) {
	file := validFile() + `
synonym "sync_users" {
  target = "dbo.sync_orgs"
}
`
	assertRule(t, file, "unsupported synonym target")
}

func TestValidateRejectsUnsupportedConstraintKind(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `kind = "primary key"`, `kind = "mystery"`, 1)
	assertRule(t, file, "unsupported kind")
}

func TestValidateRejectsUnsupportedIndexKind(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `kind = "nonclustered"`, `kind = "linear"`, 1)
	assertRule(t, file, "unsupported kind")
}

func TestValidateRejectsUnsupportedViewIndexKind(t *testing.T) {
	file := validFile() + `
view "v_indexed" {
  body = <<BODY_END

SELECT 1
BODY_END
  index "ix_v_indexed" {
    kind = "not-a-kind"
    columns = ["id"]
  }
}
`
	assertRule(t, file, "unsupported kind")
}

func TestValidateIgnoresReferencesInsideOpaqueBodies(t *testing.T) {
	// A body referencing anything must never be treated as a reference.
	file := validFile()
	file = strings.Replace(file, "SELECT id, name FROM dbo.users WHERE id > 0", "SELECT id, bogus_ref FROM dbo.missing_body_ref", 1)
	assertClean(t, file)
}

func TestValidateIsCaseInsensitiveForDuplicates(t *testing.T) {
	file := validFile() + `
view "Active_Users" {
  body = <<BODY_END

SELECT 1
BODY_END
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateChecksSynonymTargetSchema(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"`, `synonym "sync_orgs" {
  target = "bogus.orgs"`, 1)
	assertRule(t, file, "unresolved reference")
}

// The validator must be deterministic: the same document yields the same
// diagnostics in the same order.
func TestValidateIsDeterministic(t *testing.T) {
	file := validFile() + `
history_table "bad" {
  body = <<BODY_END

SELECT 1
BODY_END
}
`
	a := parseAndValidate(t, file)
	b := parseAndValidate(t, file)
	assert.Equal(t, len(a), len(b))
	for i := range a {
		assert.Equal(t, a[i].String(), b[i].String())
	}
}

// A file with a body containing template-looking sequences validates, and
// the escaped marker decodes to the literal bytes it represents.
func TestValidateAcceptsBodyWithTemplateSequences(t *testing.T) {
	file := validFile()
	converted := strings.Replace(file, "SELECT 1\nBODY_END", "SELECT \"{{name}}\" , \"$${template}\"\nBODY_END", 1)
	require.NotEqual(t, file, converted, "the fixture conversion must apply to validFile's heredoc body")
	assertClean(t, converted)
	doc, err := Parse("strata.hcl", []byte(converted))
	require.NoError(t, err)
	require.Len(t, doc.Procedures, 1)
	assert.Contains(t, doc.Procedures[0].Body, "${template}")
	assert.Contains(t, doc.Procedures[0].Body, "{{name}}")
}

func TestValidateRejectsEmptyColumnType(t *testing.T) {
	file := validFile() + `
table "empty_type" {
  column "c" {
    type = ""
  }
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsFourPartType(t *testing.T) {
	file := validFile() + `
table "three_part_type" {
  column "c" {
    type = "mydb.dbo.int"
  }
}
`
	assertRule(t, file, "unsupported type form")
}

func TestValidateRejectsSchemaQualifiedBuiltinType(t *testing.T) {
	file := validFile() + `
table "qualified_builtin" {
  column "c" {
    type = "dbo.int"
  }
}
`
	assertRule(t, file, "unsupported type form")
}

func TestValidateRejectsEmptySchemaQualifierType(t *testing.T) {
	file := validFile() + `
table "empty_schema_qualifier" {
  column "c" {
    type = ".int"
  }
}
`
	assertRule(t, file, "unsupported type form")
}

func TestValidateRejectsUDTWithParameters(t *testing.T) {
	file := validFile() + `
table "udt_params" {
  column "c" {
    type = "money_usd(10)"
  }
}
`
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateSynonymTargetsViewAndFunctionAndProcedure(t *testing.T) {
	file := validFile() + `
synonym "sync_view" {
  target = "dbo.active_users"
}
synonym "sync_function" {
  target = "dbo.fn_status"
}
synonym "sync_procedure" {
  target = "dbo.sp_do_work"
}
`
	assertClean(t, file)
}

func TestValidateRejectsEmptySchemaPartFK(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `target = "dbo.orgs"`, `target = ".orgs"`, 1)
	assertRule(t, file, "invalid foreign-key target form")
}

func TestValidateRejectsEmptyTablePartFK(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `target = "dbo.orgs"`, `target = "dbo."`, 1)
	assertRule(t, file, "invalid foreign-key target form")
}

func TestValidateRejectsEmptySchemaPartSynonym(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"`, `synonym "sync_orgs" {
  target = ".orgs"`, 1)
	assertRule(t, file, "invalid synonym target form")
}

func TestValidateRejectsEmptyObjectPartSynonym(t *testing.T) {
	file := validFile()
	file = strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"`, `synonym "sync_orgs" {
  target = "dbo."`, 1)
	assertRule(t, file, "invalid synonym target form")
}

func TestValidateBuiltinTypeColonNotInteger(t *testing.T) {
	file := validFile() + `
table "colon_param" {
  column "c" {
    type = "varchar(1:2)"
  }
}
`
	// "1:2" is not an integer — the shape check rejects it.
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateAcceptsSchemaQualifiedUDT(t *testing.T) {
	file := validFile() + `
table "qualified_udt" {
  column "c" {
    type = "dbo.money_usd"
  }
}
`
	assertClean(t, file)
}

func TestValidateRejectsTypeMissingClosingParen(t *testing.T) {
	file := validFile() + `
table "paren_missing" {
  column "c" {
    type = "varchar(50"
  }
}
`
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsDuplicateViewIndex(t *testing.T) {
	file := validFile() + `
view "v_dup_view" {
  body = <<BODY_END

SELECT 1
BODY_END
  index "ix_dup" {
    kind = "nonclustered"
    columns = ["id"]
  }
  index "ix_dup" {
    kind = "clustered"
    columns = ["id"]
  }
}
`
	assertRule(t, file, "duplicate name")
}

func TestValidateAcceptsTimestampAlias(t *testing.T) {
	file := validFile() + `
table "ts_alias" {
  column "c" {
    type = "timestamp"
  }
}
`
	assertClean(t, file)
}

func TestValidateRejectsJSONTypeIn2022Set(t *testing.T) {
	// SQL Server 2022 does not ship a native json type — declaring one must
	// not pass as a built-in.
	file := validFile() + `
table "json_col" {
  column "c" {
    type = "json"
  }
}
`
	assertRule(t, file, "unknown type name")
}

func TestValidateRejectsHistorySectionAsUnsupported(t *testing.T) {
	// A bare "history" section is not an engine-derived object name — it is
	// simply an unknown kind.
	file := validFile() + `
history "users_history" {
  body = <<BODY_END

SELECT 1
BODY_END
}
`
	assertRule(t, file, "unsupported kind")
}

func TestValidateRejectsSchemaQualifiedUDTUndeclaredSchema(t *testing.T) {
	file := validFile() + `
table "qualified_udt_bad_schema" {
  column "c" {
    type = "bogus.money_usd"
  }
}
`
	assertRule(t, file, "unresolved reference")
}

func TestValidateRejectsEmptySchemaName(t *testing.T) {
	file := `default_schema = "dbo"

schema "" {}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptyTableName(t *testing.T) {
	file := validFile() + `
table "" {
  column "x" {
    type = "int"
  }
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptyColumnName(t *testing.T) {
	file := validFile() + `
table "z" {
  column "" {
    type = "int"
  }
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptyIndexName(t *testing.T) {
	file := validFile() + `
table "z" {
  column "a" {
    type = "int"
  }
  index "" {
    kind = "nonclustered"
    columns = ["a"]
  }
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptySequenceName(t *testing.T) {
	file := validFile() + `
sequence "" {
  start = 1
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptyTypeName(t *testing.T) {
	file := validFile() + `
type "" {
  base = "int"
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptySynonymName(t *testing.T) {
	file := validFile() + `
synonym "" {
  target = "dbo.users"
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsEmptySchemaAndDefaultSchemaConsistency(t *testing.T) {
	// An empty-name object is reported once (as required), not once per
	// duplicate-pass cascade.
	file := `default_schema = "dbo"

schema "" {}
schema "" {}
`
	diags := parseAndValidate(t, file)
	count := 0
	for _, d := range diags {
		if strings.EqualFold(d.Rule, "required") {
			count++
		}
	}
	assert.Equal(t, 2, count)
}

func TestValidateRejectsIndexWithEmptyKeyColumn(t *testing.T) {
	file := validFile() + `
table "z" {
  column "a" {
    type = "int"
  }
  index "ix_z" {
    kind = "nonclustered"
    columns = [""]
  }
}
`
	assertRule(t, file, "required")
}

func TestValidateRejectsIndexWithEmptyIncludedColumn(t *testing.T) {
	file := validFile() + `
table "z" {
  column "a" {
    type = "int"
  }
  index "ix_z" {
    kind = "nonclustered"
    columns = ["a"]
    include = [""]
  }
}
`
	assertRule(t, file, "required")
}

func TestValidateDoesNotPanicOnNilEntries(t *testing.T) {
	// A programmatically constructed document with nil entries must not
	// panic — the validator skips nils the same way CompareStructural does.
	doc := &Document{
		DefaultSchema: "dbo",
		Tables:        []*Table{nil, {Name: "z", Columns: []*Column{nil, {Name: "a", Type: "int"}}, Indexes: []*Index{nil, {Name: "ix", Kind: "nonclustered", Columns: []string{"a"}}}, Constraints: []*Constraint{nil}}},
		Schemas:       []*Schema{nil, {Name: "dbo"}},
		Types:         []*Type{nil, {Name: "t", Base: "int"}},
		Sequences:     []*Sequence{nil},
		Synonyms:      []*Synonym{nil, {Name: "s", Target: "dbo.users"}},
		Procedures:    []*Procedure{nil},
		Functions:     []*Function{nil},
		Triggers:      []*Trigger{nil},
		DDLTriggers:   []*Trigger{nil},
		Views:         []*View{nil, {Name: "v", Body: "SELECT 1"}},
		Unknown:       []*UnknownObject{nil},
	}
	assert.NotPanics(t, func() {
		Validate(doc)
	})
}

func TestValidateDoesNotPanicOnNilTypeInTypeNameLookup(t *testing.T) {
	// A nil user-defined type entry must not panic the validateTypeName
	// lookup loop for a column whose base is a user-defined type.
	doc := &Document{
		DefaultSchema: "dbo",
		Schemas:       []*Schema{{Name: "dbo"}},
		Types:         []*Type{nil, {Name: "UDT", Base: "int"}},
		Tables:        []*Table{{Name: "t", Columns: []*Column{{Name: "a", Type: "UDT"}}}},
	}
	assert.NotPanics(t, func() {
		Validate(doc)
	})
}

func TestValidateRejectsUDTBaseWithLength(t *testing.T) {
	file := validFile() + `
type "MyUDT" {
  base = "myudt"
  length = 10
}
`
	// declare the UDT the base refers to
	file = strings.Replace(file, `type "money_usd" {`, `type "myudt" {
  base = "decimal"
  length = 0
}

type "money_usd" {`, 1)
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsColumnWithUDTBaseAndLength(t *testing.T) {
	file := strings.Replace(validFile(), `type "money_usd" {`, `type "myudt" {
  base = "decimal"
  length = 0
}

type "money_usd" {`, 1) + `
table "z" {
  column "a" {
    type = "myudt"
    length = 10
  }
}
`
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsNoParameterBuiltInWithLength(t *testing.T) {
	file := validFile() + `
table "z" {
  column "a" {
    type = "int"
    length = 10
  }
}
`
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateRejectsTwoParameterBuiltInWithLength(t *testing.T) {
	file := validFile() + `
table "z" {
  column "a" {
    type = "decimal"
    length = 10
  }
}
`
	assertRule(t, file, "invalid parameter shape")
}

func TestValidateAcceptsSingleParameterBuiltInWithLength(t *testing.T) {
	// A bare single-parameter built-in carrying a length fact is lifted to
	// the parameterized form — the format's intended way to write it.
	file := validFile() + `
table "z" {
  column "a" {
    type = "nvarchar"
    length = 50
  }
}
`
	assertClean(t, file)
}

func TestValidateNilDocument(t *testing.T) {
	// A nil document is refused up front, not a panic.
	diags := Validate(nil)
	require.NotEmpty(t, diags)
	assert.Equal(t, "required", diags[0].Rule)
}

func TestValidateRejectsOptionalPrecisionBuiltInWithLength(t *testing.T) {
	for _, t_ := range []struct{ name, base string }{
		{"time", "time"}, {"float", "float"}, {"datetime2", "datetime2"}, {"datetimeoffset", "datetimeoffset"},
	} {
		t.Run(t_.name, func(t *testing.T) {
			file := validFile() + `
table "z" {
  column "a" {
    type = "` + t_.base + `"
    length = 7
  }
}
`
			assertRule(t, file, "invalid parameter shape")
		})
	}
}

func TestValidateRejectsSchemaQualifiedBuiltInWithLength(t *testing.T) {
	file := strings.Replace(validFile(), `type "money_usd" {`, `type "money_usd" {`, 1) + `
table "z" {
  column "a" {
    type = "dbo.varchar"
    length = 50
  }
}
`
	assertRule(t, file, "unsupported type form")
}

func TestValidateRejectsEmptySchemaQualifiedBuiltInWithLength(t *testing.T) {
	file := validFile() + `
table "z" {
  column "a" {
    type = ".varchar"
    length = 50
  }
}
`
	assertRule(t, file, "unsupported type form")
}
