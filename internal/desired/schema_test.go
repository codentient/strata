package desired

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file pin the schema-ownership contract of the
// preserve-sql-server-schema-fidelity change: root objects carry a
// resolved owner schema, references resolve by qualified identity,
// namespace-aware duplicates keep same-named objects in distinct schemas
// apart, and nested children inherit their parent's owner.

func TestSchemaOwnerResolution(t *testing.T) {
	file := `default_schema = "dbo"
schema "dbo" {}
schema "audit" {}

table "t_audit" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
table "t_dbo" {
  column "id" {
    type = "int"
  }
}
view "v_audit" {
  schema = "audit"
  body = <<BODY_END

SELECT 1
BODY_END
}
view "v_dbo" {
  body = <<BODY_END

SELECT 1
BODY_END
}
procedure "p_audit" {
  schema = "audit"
  body = <<BODY_END

SELECT 1
BODY_END
}
procedure "p_dbo" {
  body = <<BODY_END

SELECT 1
BODY_END
}
function "f_audit" {
  schema = "audit"
  body = <<BODY_END

SELECT 1
BODY_END
}
function "f_dbo" {
  body = <<BODY_END

SELECT 1
BODY_END
}
trigger "tr_audit" {
  schema = "audit"
  on = "audit.t_audit"
  body = <<BODY_END

CREATE TRIGGER audit.tr_audit ON audit.t_audit AFTER INSERT
AS BEGIN SELECT 1 END
BODY_END
}
trigger "tr_dbo" {
  on = "t_dbo"
  body = <<BODY_END

CREATE TRIGGER dbo.tr_dbo ON dbo.t_dbo AFTER INSERT
AS BEGIN SELECT 1 END
BODY_END
}
ddl_trigger "tr_ddl" {
  body = <<BODY_END

CREATE TRIGGER tr_ddl ON DATABASE FOR DDL_TABLE_EVENTS
AS BEGIN SELECT 1 END
BODY_END
}
type "ty_audit" {
  schema = "audit"
  base = "int"
}
type "ty_dbo" {
  base = "int"
}
sequence "s_audit" {
  schema = "audit"
  start = 1
}
sequence "s_dbo" {
  start = 1
}
synonym "sy_audit" {
  schema = "audit"
  target = "t_dbo"
}
synonym "sy_dbo" {
  target = "t_dbo"
}
`
	doc, err := Parse("strata.hcl", []byte(file))
	require.NoError(t, err)
	assertClean(t, file)

	require.Len(t, doc.Tables, 2)
	assert.Equal(t, "audit", doc.Tables[0].Schema)
	assert.Equal(t, "dbo", doc.Tables[1].Schema)
	require.Len(t, doc.Views, 2)
	assert.Equal(t, "audit", doc.Views[0].Schema)
	assert.Equal(t, "dbo", doc.Views[1].Schema)
	require.Len(t, doc.Procedures, 2)
	assert.Equal(t, "audit", doc.Procedures[0].Schema)
	assert.Equal(t, "dbo", doc.Procedures[1].Schema)
	require.Len(t, doc.Functions, 2)
	assert.Equal(t, "audit", doc.Functions[0].Schema)
	assert.Equal(t, "dbo", doc.Functions[1].Schema)
	require.Len(t, doc.Triggers, 2)
	assert.Equal(t, "audit", doc.Triggers[0].Schema)
	assert.Equal(t, "audit.t_audit", doc.Triggers[0].On)
	assert.Equal(t, "dbo", doc.Triggers[1].Schema)
	// The declared bytes of `on` are carried as written; resolution to a
	// qualified identity happens at validation, not at parse.
	assert.Equal(t, "t_dbo", doc.Triggers[1].On)
	require.Len(t, doc.DDLTriggers, 1)
	// Database-scoped: a DDL trigger is never assigned the default schema
	// and carries no DML parent.
	assert.Empty(t, doc.DDLTriggers[0].Schema)
	assert.Empty(t, doc.DDLTriggers[0].On)
	require.Len(t, doc.Types, 2)
	assert.Equal(t, "audit", doc.Types[0].Schema)
	assert.Equal(t, "dbo", doc.Types[1].Schema)
	require.Len(t, doc.Sequences, 2)
	assert.Equal(t, "audit", doc.Sequences[0].Schema)
	assert.Equal(t, "dbo", doc.Sequences[1].Schema)
	require.Len(t, doc.Synonyms, 2)
	assert.Equal(t, "audit", doc.Synonyms[0].Schema)
	assert.Equal(t, "dbo", doc.Synonyms[1].Schema)
}

func TestSchemaOwnerResolutionWithoutDefault(t *testing.T) {
	// A missing default_schema is named once; omitted owners stay empty —
	// no per-object cascade and no duplicate namespace is invented for
	// them.
	file := `schema "dbo" {}
table "t" {
  column "id" {
    type = "int"
  }
}
table "t" {
  column "id" {
    type = "int"
  }
}
`
	doc, err := Parse("strata.hcl", []byte(file))
	require.NoError(t, err)
	assert.Empty(t, doc.Tables[0].Schema)
	assert.Empty(t, doc.Tables[1].Schema)
	diags := parseAndValidate(t, file)
	require.Len(t, diags, 1)
	assert.Equal(t, "default_schema", diags[0].Subject)
	assert.Equal(t, "required", diags[0].Rule)
}

func TestSchemaSameNameInTwoSchemas(t *testing.T) {
	file := `default_schema = "dbo"
schema "dbo" {}
schema "audit" {}
table "events" {
  schema = "dbo"
  column "id" {
    type = "int"
  }
}
table "events" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
`
	doc, err := Parse("strata.hcl", []byte(file))
	require.NoError(t, err)
	// Scenario: same name in distinct declared schemas — validation exits
	// clean and the two tables have distinct schema-qualified identities.
	assertClean(t, file)
	require.Len(t, doc.Tables, 2)
	assert.Equal(t, doc.Tables[0].Name, doc.Tables[1].Name)
	assert.Equal(t, "dbo", doc.Tables[0].Schema)
	assert.Equal(t, "audit", doc.Tables[1].Schema)

	t.Run("same name twice in one schema is a duplicate", func(t *testing.T) {
		dup := strings.Replace(file, `schema = "audit"`, `schema = "dbo"`, 1)
		assertRule(t, dup, "duplicate name")
	})

	t.Run("constraint namespaces are per owner schema", func(t *testing.T) {
		cons := `default_schema = "dbo"
schema "dbo" {}
schema "audit" {}
table "t1" {
  column "id" {
    type = "int"
  }
  constraint "ck_id" {
    kind = "check"
    expression = "id > 0"
  }
}
table "t2" {
  schema = "audit"
  column "id" {
    type = "int"
  }
  constraint "ck_id" {
    kind = "check"
    expression = "id > 0"
  }
}
`
		assertClean(t, cons)
		dup := strings.Replace(cons, `schema = "audit"`, `schema = "dbo"`, 1)
		diags := parseAndValidate(t, dup)
		var found bool
		for _, d := range diags {
			if strings.Contains(d.Rule, "duplicate name") && strings.Contains(d.Subject, "constraint") {
				found = true
			}
		}
		assert.True(t, found, "expected the repeated constraint name to be named, got %v", joinDiags(diags))
	})
}

func TestSchemaEmptyNameStaysOutsideNamespaces(t *testing.T) {
	file := `default_schema = "dbo"
schema "dbo" {}
table "" {
  column "x" {
    type = "int"
  }
}
table "" {
  column "x" {
    type = "int"
  }
}
`
	diags := parseAndValidate(t, file)
	count := 0
	for _, d := range diags {
		if strings.Contains(d.Rule, "duplicate name") {
			t.Fatalf("empty names must not enter the duplicate namespace: %v", joinDiags(diags))
		}
		if d.Rule == "required" {
			count++
		}
	}
	assert.Equal(t, 2, count)
}

func TestSchemaUndeclaredOwnerRejected(t *testing.T) {
	// Scenario: a schema-scoped object names an undeclared schema —
	// validation names the offending object and the schema, and opens no
	// connection (validate is offline by construction).
	t.Run("table", func(t *testing.T) {
		file := `default_schema = "dbo"
schema "dbo" {}
table "t" {
  schema = "bogus"
  column "id" {
    type = "int"
  }
}
`
		diags := parseAndValidate(t, file)
		var found bool
		for _, d := range diags {
			if d.Rule == "unresolved reference" && strings.Contains(d.Subject, `table "t"`) && strings.Contains(d.Detail, "bogus") {
				found = true
			}
		}
		assert.True(t, found, "expected a diagnostic naming table \"t\" and schema \"bogus\", got %v", joinDiags(diags))
	})
	t.Run("procedure", func(t *testing.T) {
		file := `default_schema = "dbo"
schema "dbo" {}
procedure "p" {
  schema = "bogus"
  body = <<BODY_END

SELECT 1
BODY_END
}
`
		diags := parseAndValidate(t, file)
		var found bool
		for _, d := range diags {
			if d.Rule == "unresolved reference" && strings.Contains(d.Subject, `procedure "p"`) && strings.Contains(d.Detail, "bogus") {
				found = true
			}
		}
		assert.True(t, found, "expected a diagnostic naming procedure \"p\" and schema \"bogus\", got %v", joinDiags(diags))
	})
}

func TestSchemaNestedOwnerRejected(t *testing.T) {
	// Scenario: nested children cannot choose another owner — the parser
	// rejects the attribute naming the child and its parent.
	cases := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name: "column under a table",
			content: `default_schema = "dbo"
table "t" {
  column "c" {
    schema = "audit"
    type = "int"
  }
}
`,
			want: []string{`column "c"`, `table "t"`, "cannot declare a schema", "line"},
		},
		{
			name: "constraint under a table",
			content: `default_schema = "dbo"
table "t" {
  constraint "ck" {
    schema = "audit"
    kind = "check"
    expression = "1 = 1"
  }
}
`,
			want: []string{`constraint "ck"`, `table "t"`, "cannot declare a schema", "line"},
		},
		{
			name: "index under a table",
			content: `default_schema = "dbo"
table "t" {
  index "ix" {
    schema = "audit"
    columns = ["a"]
  }
}
`,
			want: []string{`index "ix"`, `table "t"`, "cannot declare a schema", "line"},
		},
		{
			name: "index under a view",
			content: `default_schema = "dbo"
view "v" {
  body = <<BODY_END

SELECT 1
BODY_END
  index "ix" {
    schema = "audit"
    columns = ["a"]
  }
}
`,
			want: []string{`index "ix"`, `view "v"`, "cannot declare a schema", "line"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err)
			for _, w := range tc.want {
				assert.Contains(t, err.Error(), w)
			}
		})
	}
}

func TestSchemaDDLTriggerRejectsOwner(t *testing.T) {
	// Scenario: a ddl_trigger declares a schema attribute — refused by
	// name; DDL triggers are database-scoped.
	content := `default_schema = "dbo"
ddl_trigger "tr" {
  schema = "dbo"
  body = <<BODY_END

CREATE TRIGGER tr ON DATABASE FOR DDL_TABLE_EVENTS
BODY_END
}
`
	_, err := Parse("strata.hcl", []byte(content))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `ddl_trigger "tr"`)
	assert.Contains(t, err.Error(), "database-scoped")
	assert.Contains(t, err.Error(), "line")
}

func TestSchemaEmptyOwnerLiteralsRejected(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    []string
	}{
		{
			name: "empty schema literal",
			content: `default_schema = "dbo"
table "t" {
  schema = ""
  column "id" {
    type = "int"
  }
}
`,
			want: []string{"schema cannot be empty", "line"},
		},
		{
			name: "blank schema literal",
			content: `default_schema = "dbo"
table "t" {
  schema = "   "
  column "id" {
    type = "int"
  }
}
`,
			want: []string{"schema cannot be empty", "line"},
		},
		{
			name: "empty on literal",
			content: `default_schema = "dbo"
trigger "tr" {
  on = ""
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: []string{"on cannot be empty", "line"},
		},
		{
			name: "non-string schema",
			content: `default_schema = "dbo"
table "t" {
  schema = 42
  column "id" {
    type = "int"
  }
}
`,
			want: []string{"schema must be a quoted string", "line"},
		},
		{
			name: "non-string on",
			content: `default_schema = "dbo"
trigger "tr" {
  on = 42
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: []string{"on must be a quoted string", "line"},
		},
		{
			name: "heredoc schema",
			content: `default_schema = "dbo"
table "t" {
  schema = <<E

dbo
E
  column "id" {
    type = "int"
  }
}
`,
			want: []string{"only allowed for procedural bodies", "line"},
		},
		{
			name: "view non-string schema",
			content: `default_schema = "dbo"
view "v" {
  schema = 42
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: []string{"schema must be a quoted string", "line"},
		},
		{
			name: "type non-string schema",
			content: `default_schema = "dbo"
type "T" {
  schema = 42
  base = "int"
}
`,
			want: []string{"schema must be a quoted string", "line"},
		},
		{
			name: "sequence non-string schema",
			content: `default_schema = "dbo"
sequence "s" {
  schema = 42
  start = 1
}
`,
			want: []string{"schema must be a quoted string", "line"},
		},
		{
			name: "synonym non-string schema",
			content: `default_schema = "dbo"
synonym "sy" {
  schema = 42
  target = "dbo.users"
}
`,
			want: []string{"schema must be a quoted string", "line"},
		},
		{
			name: "procedure non-string schema",
			content: `default_schema = "dbo"
procedure "p" {
  schema = 42
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: []string{"schema must be a quoted string", "line"},
		},
		{
			name: "trigger bad body type",
			content: `default_schema = "dbo"
trigger "tr" {
  body = 42
}
`,
			want: []string{"body must be a quoted string", "line"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("strata.hcl", []byte(tc.content))
			require.Error(t, err)
			for _, w := range tc.want {
				assert.Contains(t, err.Error(), w)
			}
		})
	}
}

func TestSchemaProceduralAttributeRules(t *testing.T) {
	// `on` belongs to DML triggers only; procedures, functions, and DDL
	// triggers refuse it, and a trigger body stays required.
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{
			name: "procedure on",
			content: `default_schema = "dbo"
procedure "p" {
  on = "dbo.t"
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: `unknown procedure attribute "on"`,
		},
		{
			name: "function on",
			content: `default_schema = "dbo"
function "f" {
  on = "dbo.t"
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: `unknown function attribute "on"`,
		},
		{
			name: "ddl_trigger on",
			content: `default_schema = "dbo"
ddl_trigger "tr" {
  on = "dbo.t"
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: `unknown ddl_trigger attribute "on"`,
		},
		{
			name: "trigger nested block",
			content: `default_schema = "dbo"
trigger "tr" {
  body = <<BODY_END

SELECT 1
BODY_END
  index "ix" {
    columns = ["a"]
  }
}
`,
			want: "unexpected nested block",
		},
		{
			name: "trigger missing body",
			content: `default_schema = "dbo"
trigger "tr" {
  schema = "dbo"
}
`,
			want: `trigger "tr" requires a body`,
		},
		{
			name: "trigger unknown attribute",
			content: `default_schema = "dbo"
trigger "tr" {
  bogus = 1
  body = <<BODY_END

SELECT 1
BODY_END
}
`,
			want: `unknown trigger attribute "bogus"`,
		},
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

// withSynonymTarget swaps validFile's synonym target.
func withSynonymTarget(file, target string) string {
	return strings.Replace(file, `synonym "sync_orgs" {
  target = "dbo.orgs"
}`, "synonym \"sync_orgs\" {\n  target = \""+target+"\"\n}", 1)
}

// withFkTarget swaps validFile's foreign-key target (the first `target =`
// in the file — the constraint precedes the synonym).
func withFkTarget(file, target string) string {
	return strings.Replace(file, `target = "dbo.orgs"`, "target = \""+target+"\"", 1)
}

func TestReferenceForeignKeyQualifiedResolution(t *testing.T) {
	// Scenario: cross-schema references resolve by qualified identity —
	// audit is declared but audit.orgs is not, so the namesake dbo.orgs
	// never satisfies the reference.
	base := validFile() + `
schema "audit" {}
`
	t.Run("namesake in another schema never satisfies", func(t *testing.T) {
		file := withFkTarget(base, "audit.orgs")
		diags := parseAndValidate(t, file)
		var found bool
		for _, d := range diags {
			if d.Rule == "foreign key target not declared" && strings.Contains(d.Detail, "audit.orgs") && strings.Contains(d.Detail, "audit") {
				found = true
			}
		}
		assert.True(t, found, "expected audit.orgs named as unresolved, got %v", joinDiags(diags))
	})
	t.Run("bracketed qualified target resolves", func(t *testing.T) {
		assertClean(t, withFkTarget(base, "[dbo].[orgs]"))
	})
	t.Run("unqualified target uses the default schema", func(t *testing.T) {
		assertClean(t, withFkTarget(base, "orgs"))
	})
	t.Run("undeclared schema is unresolved", func(t *testing.T) {
		assertRule(t, withFkTarget(base, "bogus.orgs"), "unresolved reference")
	})
	t.Run("empty schema part", func(t *testing.T) {
		assertRule(t, withFkTarget(base, ".orgs"), "invalid foreign-key target form")
	})
	t.Run("empty table part", func(t *testing.T) {
		assertRule(t, withFkTarget(base, "dbo."), "invalid foreign-key target form")
	})
	t.Run("empty target", func(t *testing.T) {
		assertRule(t, withFkTarget(base, ""), "required")
	})
	t.Run("three parts", func(t *testing.T) {
		assertRule(t, withFkTarget(base, "mydb.dbo.orgs"), "unsupported foreign-key target form")
	})
	t.Run("malformed bracket", func(t *testing.T) {
		assertRule(t, withFkTarget(base, "[dbo.orgs"), "invalid foreign-key target form")
	})
}

func TestReferenceSynonymQualifiedResolution(t *testing.T) {
	base := validFile() + `
schema "audit" {}
`
	t.Run("namesake in another schema never satisfies", func(t *testing.T) {
		file := withSynonymTarget(base, "audit.orgs")
		diags := parseAndValidate(t, file)
		var found bool
		for _, d := range diags {
			if d.Rule == "unsupported synonym target" && strings.Contains(d.Detail, "audit.orgs") {
				found = true
			}
		}
		assert.True(t, found, "expected audit.orgs named as an unsupported synonym target, got %v", joinDiags(diags))
	})
	t.Run("bracketed qualified target resolves", func(t *testing.T) {
		assertClean(t, withSynonymTarget(base, "[dbo].[orgs]"))
	})
	t.Run("unqualified target uses the default schema", func(t *testing.T) {
		assertClean(t, withSynonymTarget(base, "orgs"))
	})
	t.Run("undeclared schema", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, "bogus.orgs"), "unresolved reference")
	})
	t.Run("target is not a declared object", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, "dbo.missing"), "unsupported synonym target")
	})
	t.Run("empty schema part", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, ".orgs"), "invalid synonym target form")
	})
	t.Run("empty object part", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, "dbo."), "invalid synonym target form")
	})
	t.Run("empty target", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, ""), "required")
	})
	t.Run("three parts", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, "mydb.dbo.orgs"), "unsupported synonym target form")
	})
	t.Run("malformed bracket", func(t *testing.T) {
		assertRule(t, withSynonymTarget(base, "[dbo.orgs"), "invalid synonym target form")
	})
}

func TestReferenceTriggerOwnerMatchesParent(t *testing.T) {
	// Scenario: DML trigger owner must match its parent — the trigger's
	// resolved schema and its `on` parent's resolved schema are one and
	// the same, and the parent must be a declared table or view.
	base := validFile() + `
schema "audit" {}
table "users" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
`
	withTrigger := func(src string) string {
		return strings.Replace(base, `ddl_trigger "tr_ddl_db" {`, src+"\nddl_trigger \"tr_ddl_db\" {", 1)
	}
	triggerBlock := func(name, ownerAttr, onAttr string) string {
		block := "trigger \"" + name + "\" {\n"
		if ownerAttr != "" {
			block += "  " + ownerAttr + "\n"
		}
		if onAttr != "" {
			block += "  on = \"" + onAttr + "\"\n"
		}
		block += "  body = <<BODY_END\n\nCREATE TRIGGER " + name + " AFTER INSERT\nAS BEGIN SELECT 1 END\nBODY_END\n}\n"
		return block
	}
	assertOwnerMismatch := func(t *testing.T, file, trigger string) {
		t.Helper()
		diags := parseAndValidate(t, file)
		var found bool
		for _, d := range diags {
			if d.Rule == "owner mismatch" && strings.Contains(d.Subject, "trigger \""+trigger+"\"") {
				found = true
			}
		}
		assert.True(t, found, "expected an owner mismatch for trigger %q, got %v", trigger, joinDiags(diags))
	}

	t.Run("explicit owner must match the parent schema", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_x", `schema = "audit"`, "dbo.users"))
		assertOwnerMismatch(t, file, "tr_x")
	})
	t.Run("omitted owner defaults and mismatches a qualified parent", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_y", "", "audit.users"))
		assertOwnerMismatch(t, file, "tr_y")
	})
	t.Run("matching owner and parent validate clean", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_z", `schema = "audit"`, "audit.users"))
		assertClean(t, file)
	})
	t.Run("bracketed parent resolves", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_b", `schema = "audit"`, "[audit].[users]"))
		assertClean(t, file)
	})
	t.Run("unqualified parent uses the default schema", func(t *testing.T) {
		// The trigger omits its owner (default dbo); the unqualified
		// parent resolves to dbo.users, which is declared.
		file := withTrigger(triggerBlock("tr_d", "", "users"))
		assertClean(t, file)
	})
	t.Run("parent must be a table or view", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_p", "", "dbo.sp_do_work"))
		diags := parseAndValidate(t, file)
		var found bool
		for _, d := range diags {
			if d.Rule == "unresolved reference" && strings.Contains(d.Detail, "not a declared table or view") {
				found = true
			}
		}
		assert.True(t, found, "expected the procedure parent refused, got %v", joinDiags(diags))
	})
	t.Run("view parent is accepted", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_v", "", "dbo.active_users"))
		assertClean(t, file)
	})
	t.Run("undeclared parent schema", func(t *testing.T) {
		file := withTrigger(triggerBlock("tr_u", "", "bogus.users"))
		assertRule(t, file, "unresolved reference")
	})
	t.Run("legacy trigger without on stays valid", func(t *testing.T) {
		// validFile's trigger omits `on`: offline-valid legacy form. A
		// plan that would create or replace it refuses at the SQL Server
		// planning seam, not here.
		assertClean(t, validFile())
	})
	t.Run("parent forms", func(t *testing.T) {
		for _, tc := range []struct{ on, want string }{
			{"a.b.c", "unsupported trigger parent form"},
			{".users", "invalid trigger parent form"},
			{"dbo.", "invalid trigger parent form"},
			{"[dbo.users", "invalid trigger parent form"},
			{"[dbo]x.users", "invalid trigger parent form"},
		} {
			file := withTrigger(triggerBlock("tr_f", "", tc.on))
			assertRule(t, file, tc.want)
		}
	})
}

func TestReferenceAliasResolvesToOneSchema(t *testing.T) {
	// Scenario: alias references resolve to one schema — an unqualified
	// alias reference resolves to the default schema's alias, a qualified
	// one selects that schema's alias, and an undeclared qualified alias
	// is rejected by name.
	fileFor := func(aliasRef string) string {
		return `default_schema = "dbo"
schema "dbo" {}
schema "audit" {}
type "counter_type" {
  base = "bigint"
}
type "counter_type" {
  schema = "audit"
  base = "bigint"
}
table "t" {
  column "amount" {
    type = "` + aliasRef + `"
  }
  column "id" {
    type = "int"
  }
}
`
	}
	t.Run("unqualified resolves to the default schema", func(t *testing.T) {
		assertClean(t, fileFor("counter_type"))
	})
	t.Run("default-qualified resolves", func(t *testing.T) {
		assertClean(t, fileFor("dbo.counter_type"))
	})
	t.Run("other schema selects the other alias", func(t *testing.T) {
		assertClean(t, fileFor("audit.counter_type"))
	})
	t.Run("bracketed qualified resolves", func(t *testing.T) {
		assertClean(t, fileFor("[audit].[counter_type]"))
	})
	t.Run("undeclared schema is rejected by name", func(t *testing.T) {
		diags := parseAndValidate(t, fileFor("nope.counter_type"))
		var found bool
		for _, d := range diags {
			if d.Rule == "unresolved reference" && strings.Contains(d.Detail, "nope") {
				found = true
			}
		}
		assert.True(t, found, "expected schema \"nope\" named, got %v", joinDiags(diags))
	})
	t.Run("declared schema without the alias", func(t *testing.T) {
		diags := parseAndValidate(t, fileFor("audit.missing_alias"))
		var found bool
		for _, d := range diags {
			if d.Rule == "unknown type name" && strings.Contains(d.Detail, "audit") {
				found = true
			}
		}
		assert.True(t, found, "expected the alias miss in schema \"audit\" named, got %v", joinDiags(diags))
	})
	t.Run("unknown unqualified alias", func(t *testing.T) {
		assertRule(t, fileFor("missing_alias"), "unknown type name")
	})
}

func TestReferenceDottedIdentifiers(t *testing.T) {
	// Scenario: dotted identifiers in qualified references —
	// [audit.events].[logs] and [audit].[events.logs] are distinct,
	// ]] escapes inside brackets, and the ambiguous unbracketed
	// multipart spelling is refused.
	file := `default_schema = "dbo"
schema "dbo" {}
schema "audit" {}
schema "audit.events" {}
schema "a]b" {}
table "logs" {
  schema = "audit.events"
  column "id" {
    type = "int"
  }
}
table "events.logs" {
  schema = "audit"
  column "id" {
    type = "int"
  }
}
table "c" {
  schema = "a]b"
  column "id" {
    type = "int"
  }
}
table "main" {
  column "id" {
    type = "int"
  }
  constraint "fk_dotted_schema" {
    kind = "foreign key"
    columns = ["id"]
    target = "[audit.events].[logs]"
    target_columns = ["id"]
  }
  constraint "fk_dotted_name" {
    kind = "foreign key"
    columns = ["id"]
    target = "[audit].[events.logs]"
    target_columns = ["id"]
  }
  constraint "fk_escaped_bracket" {
    kind = "foreign key"
    columns = ["id"]
    target = "[a]]b].[c]"
    target_columns = ["id"]
  }
}
`
	assertClean(t, file)

	t.Run("ambiguous multipart spelling is refused", func(t *testing.T) {
		ambig := strings.Replace(file, `target = "[audit.events].[logs]"`, `target = "audit.events.logs"`, 1)
		assertRule(t, ambig, "unsupported foreign-key target form")
	})
}

// TestReferenceTypeNameBranches is the branch-case matrix for the
// rewritten validateTypeName: every accepted and rejected literal class
// through the qualified-reference decoder.
func TestReferenceTypeNameBranches(t *testing.T) {
	doc := &Document{
		DefaultSchema: "dbo",
		Schemas:       []*Schema{{Name: "dbo"}, {Name: "audit"}},
		Types: []*Type{
			{Schema: "dbo", Name: "money_usd", Base: "money"},
			{Schema: "audit", Name: "counter_type", Base: "bigint"},
		},
	}
	cases := []struct {
		name     string
		typeStr  string
		length   int
		wantRule string // "" means no diagnostic
	}{
		{"empty type", "", 0, "required"},
		{"blank type", "   ", 0, "required"},
		{"bare built-in", "int", 0, ""},
		{"built-in with parameters", "decimal(10,2)", 0, ""},
		{"built-in missing parameter", "varchar", 0, "invalid parameter shape"},
		{"length lifts bare built-in", "nvarchar", 50, ""},
		{"length on optional-precision built-in", "time", 7, "invalid parameter shape"},
		{"unknown built-in name", "banana", 0, "unknown type name"},
		{"unqualified UDT", "money_usd", 0, ""},
		{"qualified UDT", "dbo.money_usd", 0, ""},
		{"bracketed UDT", "[dbo].[money_usd]", 0, ""},
		{"qualified UDT missing in that schema", "audit.money_usd", 0, "unknown type name"},
		{"qualified UDT present in that schema", "audit.counter_type", 0, ""},
		{"qualified undeclared schema", "bogus.money_usd", 0, "unresolved reference"},
		{"qualified built-in", "dbo.int", 0, "unsupported type form"},
		{"empty schema qualifier", ".int", 0, "unsupported type form"},
		{"empty name with undeclared schema", "int.", 0, "unresolved reference"},
		{"empty name with declared schema", "dbo.", 0, "unsupported type form"},
		{"three parts", "mydb.dbo.int", 0, "unsupported type form"},
		{"malformed bracket", "[int", 0, "unsupported type form"},
		{"UDT with parameters", "money_usd(10)", 0, "invalid parameter shape"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := validateTypeName(tc.typeStr, doc, tc.length)
			if tc.wantRule == "" {
				assert.Nil(t, d, "expected no diagnostic for %q", tc.typeStr)
				return
			}
			require.NotNil(t, d, "expected %q for %q", tc.wantRule, tc.typeStr)
			assert.Contains(t, strings.ToLower(d.Rule), strings.ToLower(tc.wantRule))
		})
	}
}

// TestReferenceLengthFacts covers the rewritten validateLength and
// ParameterizedType against the same schema-aware document.
func TestReferenceLengthFacts(t *testing.T) {
	doc := &Document{
		DefaultSchema: "dbo",
		Schemas:       []*Schema{{Name: "dbo"}, {Name: "audit"}},
		Types: []*Type{
			{Schema: "dbo", Name: "money_usd", Base: "money"},
		},
	}
	lengthCases := []struct {
		base     string
		length   int
		wantRule string
	}{
		{"int", 0, ""},
		{"int", 10, "invalid parameter shape"},
		{"varchar(50)", 10, "invalid parameter shape"},
		{"decimal", 10, "invalid parameter shape"},
		{"time", 7, "invalid parameter shape"},
		{"nvarchar", 50, ""},
		{"money_usd", 10, "invalid parameter shape"},
		{"dbo.money_usd", 10, "invalid parameter shape"},
		{"dbo.varchar", 50, ""}, // validateTypeName reports the qualifier
		{"[int", 10, ""},        // undecodable — validateTypeName reports
		{"banana", 10, ""},      // unknown base — validateTypeName reports
		{".varchar", 50, ""},    // empty qualifier — validateTypeName reports
	}
	for _, tc := range lengthCases {
		t.Run("validateLength "+tc.base, func(t *testing.T) {
			d := validateLength(tc.base, tc.length, doc)
			if tc.wantRule == "" {
				assert.Nil(t, d)
				return
			}
			require.NotNil(t, d)
			assert.Contains(t, strings.ToLower(d.Rule), strings.ToLower(tc.wantRule))
		})
	}
	patternCases := []struct {
		base   string
		length int
		want   string
	}{
		{"nvarchar", 0, "nvarchar"},
		{" nvarchar ", 0, "nvarchar"},
		{"nvarchar", 50, "nvarchar(50)"},
		{"varchar(50)", 10, ""},
		{"dbo.varchar", 50, ""},
		{"dbo.money_usd", 10, ""},
		{"money_usd", 10, ""},
		{"decimal", 10, ""},
		{"int", 10, ""},
		{"banana", 50, ""},
		{"[int", 50, ""},
	}
	for _, tc := range patternCases {
		t.Run("ParameterizedType "+tc.base, func(t *testing.T) {
			assert.Equal(t, tc.want, ParameterizedType(tc.base, tc.length, doc))
		})
	}
}
