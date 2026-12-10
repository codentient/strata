package desired

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tests in this file are the branch-case matrix for the presence-aware
// definition attributes of the preserve-sql-server-schema-fidelity change:
// column collation/identity/persistence, index key directions and filters,
// foreign-key referential actions, sequence data types, and the signed
// integer domain. Every accepted and rejected literal class states the
// rule and the object it names.

func definitionFile(t *testing.T, body string) string {
	t.Helper()
	return "default_schema = \"dbo\"\nschema \"dbo\" {}\n" + body
}

func requireRule(t *testing.T, diags []Diagnostic, rule string, substrings ...string) {
	t.Helper()
	for _, d := range diags {
		if !strings.Contains(strings.ToLower(d.Rule), strings.ToLower(rule)) {
			continue
		}
		if allContains(d.Subject+d.Detail, substrings) {
			return
		}
	}
	t.Fatalf("expected a %q diagnostic naming %v, got %v", rule, substrings, joinDiags(diags))
}

func allContains(haystack string, needles []string) bool {
	for _, n := range needles {
		if !strings.Contains(haystack, n) {
			return false
		}
	}
	return true
}

func TestColumnCollationBranches(t *testing.T) {
	charTypes := []string{"char(10)", "varchar(50)", "varchar(max)", "nchar(10)", "nvarchar(50)", "text", "ntext"}
	for _, ty := range charTypes {
		t.Run("accepts "+ty, func(t *testing.T) {
			file := definitionFile(t, `table "t" {
  column "c" {
    type = "`+ty+`"
    collation = "Latin1_General_CI_AS"
  }
}
`)
			assertClean(t, file)
			doc, err := Parse("strata.hcl", []byte(file))
			require.NoError(t, err)
			require.NotNil(t, doc.Tables[0].Columns[0].Collation)
			assert.Equal(t, "Latin1_General_CI_AS", *doc.Tables[0].Columns[0].Collation)
		})
	}

	for _, ty := range []string{"int", "bigint", "decimal(10,2)", "date", "uniqueidentifier", "float"} {
		t.Run("refuses collation on "+ty, func(t *testing.T) {
			file := definitionFile(t, `table "t" {
  column "c" {
    type = "`+ty+`"
    collation = "Latin1_General_CI_AS"
  }
}
`)
			diags := parseAndValidate(t, file)
			requireRule(t, diags, "incompatible type", `column "c"`, ty)
		})
	}

	t.Run("accepts an alias over a character type", func(t *testing.T) {
		file := definitionFile(t, `type "char_alias" {
  base = "varchar(50)"
}
type "deep_alias" {
  base = "char_alias"
}
table "t" {
  column "c" {
    type = "char_alias"
    collation = "Latin1_General_CI_AS"
  }
  column "d" {
    type = "deep_alias"
    collation = "Latin1_General_CI_AS"
  }
}
`)
		assertClean(t, file)
	})

	t.Run("refuses an alias over a non-character type", func(t *testing.T) {
		file := definitionFile(t, `type "int_alias" {
  base = "int"
}
table "t" {
  column "c" {
    type = "int_alias"
    collation = "Latin1_General_CI_AS"
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "incompatible type", `column "c"`)
	})

	t.Run("refuses an alias cycle", func(t *testing.T) {
		file := definitionFile(t, `type "alias_a" {
  base = "alias_b"
}
type "alias_b" {
  base = "alias_a"
}
table "t" {
  column "c" {
    type = "alias_a"
    collation = "Latin1_General_CI_AS"
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "incompatible type", `column "c"`)
	})

	t.Run("refuses collation on an undecodable or unknown type", func(t *testing.T) {
		for _, ty := range []string{".int", "banana"} {
			file := definitionFile(t, `table "t" {
  column "c" {
    type = "`+ty+`"
    collation = "Latin1_General_CI_AS"
  }
}
`)
			diags := parseAndValidate(t, file)
			requireRule(t, diags, "incompatible type", `column "c"`)
		}
	})

	t.Run("refuses an empty collation literal", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "c" {
    type = "varchar(50)"
    collation = ""
  }
}
`)))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "collation cannot be empty")
		assert.Contains(t, err.Error(), "line")
	})

	t.Run("refuses a non-string collation", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "c" {
    type = "varchar(50)"
    collation = 42
  }
}
`)))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "collation must be a quoted string")
	})

	t.Run("omission stays unset", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "c" {
    type = "varchar(50)"
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		assert.Nil(t, doc.Tables[0].Columns[0].Collation)
	})
}

func TestColumnIdentityFacts(t *testing.T) {
	t.Run("accepts declared seed and negative increment on identity", func(t *testing.T) {
		// Scenario: valid definition attributes — an identity with
		// identity_seed = 10 and identity_increment = -2.
		file := definitionFile(t, `table "t" {
  column "id" {
    type = "int"
    identity = true
    identity_seed = 10
    identity_increment = -2
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		col := doc.Tables[0].Columns[0]
		require.NotNil(t, col.IdentitySeed)
		require.NotNil(t, col.IdentityIncrement)
		assert.Equal(t, 10, *col.IdentitySeed)
		assert.Equal(t, -2, *col.IdentityIncrement)
	})

	t.Run("accepts a negative seed", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "id" {
    type = "bigint"
    identity = true
    identity_seed = -5
  }
}
`)
		assertClean(t, file)
	})

	t.Run("refuses seed and increment on a non-identity column", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "c" {
    type = "int"
    identity_seed = 1
    identity_increment = 1
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "requires identity", `column "c"`, "identity_seed")
		requireRule(t, diags, "requires identity", `column "c"`, "identity_increment")
	})

	t.Run("refuses a zero identity increment", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "id" {
    type = "int"
    identity = true
    identity_increment = 0
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "zero increment", `column "id"`)
	})

	t.Run("refuses wrong-shaped and overflowing literals", func(t *testing.T) {
		for _, tc := range []struct{ name, value, want string }{
			{"string seed", `"x"`, "must be a decimal integer"},
			{"float increment", "1.5", "decimal integer"},
			{"null seed", "null", "must be a decimal integer"},
			{"parenthesized", "-(1)", "must be a decimal integer"},
			{"logical not", "!true", "must be a decimal integer"},
			{"overflow", "99999999999999999999", "does not fit in the platform integer range"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "id" {
    type = "int"
    identity = true
    identity_seed = `+tc.value+`
  }
}
`)))
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
				assert.Contains(t, err.Error(), "line")
			})
		}
	})

	t.Run("omission stays unset", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "id" {
    type = "int"
    identity = true
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		col := doc.Tables[0].Columns[0]
		assert.Nil(t, col.IdentitySeed)
		assert.Nil(t, col.IdentityIncrement)
		assert.Nil(t, col.Persisted)
	})

	t.Run("refuses a wrong-shaped identity increment", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "id" {
    type = "int"
    identity = true
    identity_increment = "x"
  }
}
`)))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "identity_increment must be a decimal integer")
		assert.Contains(t, err.Error(), "line")
	})
}

func TestColumnPersisted(t *testing.T) {
	t.Run("accepts persisted true and false on computed columns", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  column "b" {
    type = "int"
    computed = "a * 2"
    persisted = true
  }
  column "c" {
    type = "int"
    computed = "a * 3"
    persisted = false
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		require.NotNil(t, doc.Tables[0].Columns[1].Persisted)
		assert.True(t, *doc.Tables[0].Columns[1].Persisted)
		require.NotNil(t, doc.Tables[0].Columns[2].Persisted)
		assert.False(t, *doc.Tables[0].Columns[2].Persisted) // false does not collapse into omission
	})

	t.Run("accepts a computed column without a type", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  column "b" {
    computed = "a * 2"
  }
}
`)
		assertClean(t, file)
	})

	t.Run("still validates a type declared on a computed column", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  column "b" {
    type = "nosuchtype"
    computed = "a * 2"
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unknown type name", `column "b"`)
	})

	t.Run("refuses persisted on a non-computed column", func(t *testing.T) {
		for _, value := range []string{"true", "false"} {
			t.Run(value, func(t *testing.T) {
				file := definitionFile(t, `table "t" {
  column "c" {
    type = "int"
    persisted = `+value+`
  }
}
`)
				diags := parseAndValidate(t, file)
				requireRule(t, diags, "requires computed", `column "c"`)
			})
		}
	})

	t.Run("refuses a non-boolean persisted", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "c" {
    type = "int"
    computed = "1"
    persisted = "yes"
  }
}
`)))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "persisted must be a boolean")
	})
}

func TestIndexKeyDirections(t *testing.T) {
	t.Run("accepts one direction per key column", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  column "b" {
    type = "int"
  }
  index "ix" {
    columns = ["a", "b"]
    key_directions = ["asc", "desc"]
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		assert.Equal(t, []string{"asc", "desc"}, doc.Tables[0].Indexes[0].KeyDirections)
	})

	t.Run("accepts case variants", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
    key_directions = ["DESC"]
  }
}
`)
		assertClean(t, file)
	})

	t.Run("refuses a count mismatch", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  column "b" {
    type = "int"
  }
  index "ix" {
    columns = ["a", "b"]
    key_directions = ["desc"]
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "key direction mismatch", `index "ix"`)
	})

	t.Run("refuses an empty direction list against key columns", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
    key_directions = []
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "key direction mismatch", `index "ix"`)
	})

	t.Run("refuses an unsupported direction", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
    key_directions = ["up"]
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported direction", `index "ix"`)
	})

	t.Run("refuses non-string direction entries", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
    key_directions = [1]
  }
}
`)))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "key_directions")
	})

	t.Run("omission stays unset", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		assert.Nil(t, doc.Tables[0].Indexes[0].KeyDirections)
		assert.Nil(t, doc.Tables[0].Indexes[0].Filter)
	})
}

func TestIndexFilter(t *testing.T) {
	t.Run("accepts a literal filter on a table's nonclustered index", func(t *testing.T) {
		// The literal is carried without strata interpreting its SQL.
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
    filter = "nonsense !!! not-SQL"
  }
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		require.NotNil(t, doc.Tables[0].Indexes[0].Filter)
		assert.Equal(t, "nonsense !!! not-SQL", *doc.Tables[0].Indexes[0].Filter)
	})

	t.Run("refuses a filter on a clustered index", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    kind = "clustered"
    columns = ["a"]
    filter = "a > 0"
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported index form", `index "ix"`, "clustered")
	})

	t.Run("refuses a filter on an indexed-view index", func(t *testing.T) {
		file := definitionFile(t, `view "v" {
  body = <<BODY_END

SELECT 1
BODY_END
  index "ix_v" {
    columns = ["a"]
    filter = "a > 0"
  }
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported index form", `index "ix_v"`, "indexed view")
	})

	t.Run("refuses empty and malformed filter literals", func(t *testing.T) {
		for _, tc := range []struct{ name, value, want string }{
			{"empty", `""`, "filter cannot be empty"},
			{"blank", `"   "`, "filter cannot be empty"},
			{"number", "42", "filter must be a quoted string"},
			{"heredoc", "<<E\n\na > 0\nE", "only allowed for procedural bodies"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				_, err := Parse("strata.hcl", []byte(definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  index "ix" {
    columns = ["a"]
    filter = `+tc.value+`
  }
}
`)))
				require.Error(t, err)
				assert.Contains(t, err.Error(), tc.want)
			})
		}
	})
}

func TestConstraintActions(t *testing.T) {
	fkFile := func(extra string) string {
		return definitionFile(t, `table "orgs" {
  column "id" {
    type = "bigint"
  }
}
table "users" {
  column "id" {
    type = "bigint"
    null = false
  }
  column "org_id" {
    type = "bigint"
  }
  constraint "fk_users_org" {
    kind = "foreign key"
    columns = ["org_id"]
    target = "dbo.orgs"
    target_columns = ["id"]
`+extra+`  }
}
`)
	}

	t.Run("accepts the supported action literals", func(t *testing.T) {
		for _, action := range []string{"no_action", "cascade", "set_null", "set_default"} {
			t.Run(action, func(t *testing.T) {
				// org_id is nullable, so set_null and set_default are
				// compatible with the referencing column.
				file := fkFile("    on_delete = \"" + action + "\"\n    on_update = \"" + action + "\"\n")
				assertClean(t, file)
				doc, err := Parse("strata.hcl", []byte(file))
				require.NoError(t, err)
				cons := doc.Tables[1].Constraints[0]
				require.NotNil(t, cons.OnDelete)
				require.NotNil(t, cons.OnUpdate)
				assert.Equal(t, action, *cons.OnDelete)
				assert.Equal(t, action, *cons.OnUpdate)
			})
		}
	})

	t.Run("accepts set_default on a non-nullable column with a declared default", func(t *testing.T) {
		file := `default_schema = "dbo"
schema "dbo" {}
table "orgs" {
  column "id" {
    type = "bigint"
  }
}
table "users" {
  column "id" {
    type = "bigint"
    null = false
  }
  constraint "df_id" {
    kind = "default"
    columns = ["id"]
    expression = "0"
  }
  constraint "fk_users" {
    kind = "foreign key"
    columns = ["id"]
    target = "dbo.orgs"
    target_columns = ["id"]
    on_delete = "set_default"
  }
}
`
		assertClean(t, file)
	})

	t.Run("refuses set_null against a non-nullable referencing column", func(t *testing.T) {
		file := `default_schema = "dbo"
schema "dbo" {}
table "orgs" {
  column "id" {
    type = "bigint"
  }
}
table "users" {
  column "id" {
    type = "bigint"
    null = false
  }
  constraint "fk_users" {
    kind = "foreign key"
    columns = ["id"]
    target = "dbo.orgs"
    target_columns = ["id"]
    on_update = "set_null"
  }
}
`
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "incompatible action", `constraint "fk_users"`, "set_null", `"id"`)
	})

	t.Run("refuses set_default against a non-nullable column without a default", func(t *testing.T) {
		file := `default_schema = "dbo"
schema "dbo" {}
table "orgs" {
  column "id" {
    type = "bigint"
  }
}
table "users" {
  column "id" {
    type = "bigint"
    null = false
  }
  constraint "fk_users" {
    kind = "foreign key"
    columns = ["id"]
    target = "dbo.orgs"
    target_columns = ["id"]
    on_delete = "set_default"
  }
}
`
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "incompatible action", `constraint "fk_users"`, "set_default", `"id"`)
	})

	t.Run("refuses an unknown action", func(t *testing.T) {
		file := fkFile("    on_delete = \"set_nulll\"\n")
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported action", `constraint "fk_users_org"`, "set_nulll")
	})

	t.Run("refuses an empty action literal", func(t *testing.T) {
		file := fkFile("    on_update = \"\"\n")
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported action", `constraint "fk_users_org"`)
	})

	t.Run("does not judge actions on non-FK constraints", func(t *testing.T) {
		file := definitionFile(t, `table "t" {
  column "a" {
    type = "int"
  }
  constraint "ck" {
    kind = "check"
    expression = "a > 0"
    on_delete = "cascade"
  }
}
`)
		assertClean(t, file)
	})

	t.Run("does not judge actions against an undeclared referencing column", func(t *testing.T) {
		// FK column existence is the comparison layer's concern; the
		// action-compatibility check only judges declared columns.
		file := definitionFile(t, `table "orgs" {
  column "id" {
    type = "bigint"
  }
}
table "users" {
  column "id" {
    type = "bigint"
    null = false
  }
  constraint "fk_users" {
    kind = "foreign key"
    columns = ["ghost"]
    target = "dbo.orgs"
    target_columns = ["id"]
    on_delete = "set_null"
  }
}
`)
		assertClean(t, file)
	})

	t.Run("refuses non-string action literals", func(t *testing.T) {
		for _, attr := range []string{"on_delete", "on_update"} {
			file := fkFile("    " + attr + " = 42\n")
			_, err := Parse("strata.hcl", []byte(file))
			require.Error(t, err)
			assert.Contains(t, err.Error(), attr+" must be a quoted string")
			assert.Contains(t, err.Error(), "line")
		}
	})

	t.Run("skips nil column entries", func(t *testing.T) {
		// A hand-built document with a nil column entry must not panic
		// the action-compatibility lookup.
		doc := &Document{
			DefaultSchema: "dbo",
			Schemas:       []*Schema{{Name: "dbo"}},
			Tables: []*Table{{
				Schema: "dbo", Name: "t",
				Columns: []*Column{nil, {Name: "a", Type: "int", Null: true}},
				Constraints: []*Constraint{{
					Name: "fk", Kind: "foreign key",
					Columns: []string{"a"}, Target: "dbo.t", TargetColumns: []string{"a"},
					OnDelete: new("set_null"),
				}},
			}},
		}
		var diags []Diagnostic
		assert.NotPanics(t, func() { diags = Validate(doc) })
		assert.Empty(t, diags)
	})

	t.Run("omission stays unset", func(t *testing.T) {
		assertClean(t, fkFile(""))
		doc, err := Parse("strata.hcl", []byte(fkFile("")))
		require.NoError(t, err)
		cons := doc.Tables[1].Constraints[0]
		assert.Nil(t, cons.OnDelete)
		assert.Nil(t, cons.OnUpdate)
	})
}

func TestSequenceDataType(t *testing.T) {
	seqFile := func(dt string) string {
		return definitionFile(t, `sequence "s" {
  start = 1
  minimum = 0
  maximum = 100
  increment = 1
`+dt+`}
`)
	}

	accepted := []string{
		"tinyint", "smallint", "int", "bigint",
		"decimal(10,0)", "numeric(38,0)", "decimal(10)", "decimal", "numeric",
	}
	for _, dt := range accepted {
		t.Run("accepts "+dt, func(t *testing.T) {
			assertClean(t, seqFile("  data_type = \""+dt+"\"\n"))
			doc, err := Parse("strata.hcl", []byte(seqFile("  data_type = \""+dt+"\"\n")))
			require.NoError(t, err)
			require.NotNil(t, doc.Sequences[0].DataType)
			assert.Equal(t, dt, *doc.Sequences[0].DataType)
		})
	}

	refused := []string{
		"varchar", "nvarchar(10)", "text", "float", "real", "bit", "datetime2", "date",
		"decimal(10,2)", "numeric(5,3)", "tinyint(5)", "float(53)", "money",
		"banana", "dbo.int", ".int", "", "mydb.dbo.int", "decimal(10",
	}
	for _, dt := range refused {
		t.Run("refuses "+dt, func(t *testing.T) {
			diags := parseAndValidate(t, seqFile("  data_type = \""+dt+"\"\n"))
			requireRule(t, diags, "unsupported sequence type", `sequence "s"`)
		})
	}

	t.Run("accepts a declared alias based on a supported type", func(t *testing.T) {
		file := definitionFile(t, `schema "audit" {}
type "int_alias" {
  base = "int"
}
type "dec_alias" {
  base = "decimal(10,0)"
}
type "audit_alias" {
  schema = "audit"
  base = "bigint"
}
sequence "s1" {
  start = 1
  increment = 1
  data_type = "int_alias"
}
sequence "s2" {
  start = 1
  increment = 1
  data_type = "dec_alias"
}
sequence "s3" {
  start = 1
  increment = 1
  data_type = "audit.audit_alias"
}
sequence "s4" {
  start = 1
  increment = 1
  data_type = "[audit].[audit_alias]"
}
`)
		assertClean(t, file)
	})

	t.Run("canonicalizes a declared alias to its base", func(t *testing.T) {
		doc, err := Parse("strata.hcl", []byte(`schema "audit" {}
type "int_alias" {
  base = "int"
}
type "audit_alias" {
  schema = "audit"
  base = "bigint"
}
`))
		require.NoError(t, err)
		canonical, ok := CanonicalSequenceType(doc, "int_alias")
		assert.True(t, ok)
		assert.Equal(t, "int", canonical)
		canonical, ok = CanonicalSequenceType(doc, "audit.audit_alias")
		assert.True(t, ok)
		assert.Equal(t, "bigint", canonical)
		_, ok = CanonicalSequenceType(doc, "banana")
		assert.False(t, ok)
		canonical, ok = CanonicalSequenceType(doc, "decimal(10)")
		assert.True(t, ok)
		assert.Equal(t, "decimal(10,0)", canonical)
		canonical, ok = CanonicalSequenceType(doc, "decimal")
		assert.True(t, ok)
		assert.Equal(t, "decimal(18,0)", canonical)
	})

	t.Run("refuses an alias based on a non-integer type", func(t *testing.T) {
		file := definitionFile(t, `type "char_alias" {
  base = "varchar(50)"
}
sequence "s" {
  start = 1
  increment = 1
  data_type = "char_alias"
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported sequence type", `sequence "s"`)
	})

	t.Run("refuses an alias cycle", func(t *testing.T) {
		file := definitionFile(t, `type "seq_alias_a" {
  base = "seq_alias_b"
}
type "seq_alias_b" {
  base = "seq_alias_a"
}
sequence "s" {
  start = 1
  increment = 1
  data_type = "seq_alias_a"
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "unsupported sequence type", `sequence "s"`)
	})

	t.Run("omission stays unset", func(t *testing.T) {
		assertClean(t, seqFile(""))
		doc, err := Parse("strata.hcl", []byte(seqFile("")))
		require.NoError(t, err)
		assert.Nil(t, doc.Sequences[0].DataType)
	})

	t.Run("refuses a non-string data_type", func(t *testing.T) {
		_, err := Parse("strata.hcl", []byte(seqFile("  data_type = 42\n")))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "data_type must be a quoted string")
		assert.Contains(t, err.Error(), "line")
	})
}

func TestSequenceIntegers(t *testing.T) {
	t.Run("accepts negative sequence integers", func(t *testing.T) {
		// Scenario: negative sequence increment is valid — start = -1,
		// increment = -1, minimum = -100, maximum = 0.
		file := definitionFile(t, `sequence "s" {
  start = -1
  increment = -1
  minimum = -100
  maximum = 0
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		q := doc.Sequences[0]
		assert.Equal(t, -1, q.Start)
		require.NotNil(t, q.Increment)
		assert.Equal(t, -1, *q.Increment)
		assert.Equal(t, -100, q.Minimum)
		assert.Equal(t, 0, q.Maximum)
	})

	t.Run("omitted increment stays unset and validates", func(t *testing.T) {
		// An omitted increment is not a declared zero: the file stays
		// offline-valid — its meaning is unchanged from before the
		// presence-aware attributes — and the model keeps omission
		// distinct from a declared value.
		file := definitionFile(t, `sequence "s" {
  start = 1
}
`)
		assertClean(t, file)
		doc, err := Parse("strata.hcl", []byte(file))
		require.NoError(t, err)
		assert.Nil(t, doc.Sequences[0].Increment)
	})

	t.Run("refuses a zero increment", func(t *testing.T) {
		file := definitionFile(t, `sequence "s" {
  start = 1
  increment = 0
}
`)
		diags := parseAndValidate(t, file)
		requireRule(t, diags, "zero increment", `sequence "s"`)
	})

	t.Run("refuses wrong-shaped and overflowing literals", func(t *testing.T) {
		for _, attr := range []string{"start", "minimum", "maximum", "increment"} {
			for _, tc := range []struct{ name, value, want string }{
				{"string", `"x"`, "must be a decimal integer"},
				{"float", "1.5", "decimal integer"},
				{"overflow", "99999999999999999999", "does not fit in the platform integer range"},
			} {
				t.Run(attr+" "+tc.name, func(t *testing.T) {
					_, err := Parse("strata.hcl", []byte(definitionFile(t, `sequence "s" {
  `+attr+` = `+tc.value+`
}
`)))
					require.Error(t, err)
					assert.Contains(t, err.Error(), tc.want)
					assert.Contains(t, err.Error(), "line")
				})
			}
		}
	})
}

func TestIntegerBoundsAndOverflow(t *testing.T) {
	t.Run("overflow is rejected before engine checks", func(t *testing.T) {
		// Scenario: an overflowing integer and an unknown type name in the
		// same file — the overflow is named, the type diagnostic never
		// surfaces (parsing aborts first), and no database is contacted.
		file := `default_schema = "dbo"
schema "dbo" {}
sequence "s" {
  start = 99999999999999999999
}
table "t" {
  column "c" {
    type = "banana"
  }
}
`
		_, err := Parse("strata.hcl", []byte(file))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "99999999999999999999")
		assert.NotContains(t, err.Error(), "banana")
	})

	t.Run("platform integer extremes are accepted", func(t *testing.T) {
		file := definitionFile(t, `sequence "s" {
  start = `+fmt.Sprint(math.MinInt)+`
  minimum = `+fmt.Sprint(math.MinInt)+`
  maximum = `+fmt.Sprint(math.MaxInt)+`
  increment = 1
}
`)
		assertClean(t, file)
	})

	t.Run("negative length remains invalid", func(t *testing.T) {
		// Scenario: negative size remains invalid — length keeps its
		// non-negative domain.
		file := definitionFile(t, `table "t" {
  column "c" {
    type = "varchar(50)"
    length = -1
  }
}
`)
		_, err := Parse("strata.hcl", []byte(file))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "length")
		assert.Contains(t, err.Error(), "non-negative decimal integer")
		assert.Contains(t, err.Error(), "line")
	})
}

func TestColumnIndexConstraintSequenceOmission(t *testing.T) {
	// Scenario: existing file needs no new attributes — a valid file that
	// omits every new optional attribute validates, and no attribute is
	// inferred as an explicit desired value.
	doc, err := Parse("strata.hcl", []byte(validFile()))
	require.NoError(t, err)
	assert.Empty(t, Validate(doc))
	for _, tbl := range doc.Tables {
		for _, c := range tbl.Columns {
			assert.Nil(t, c.Collation, "column %q collation", c.Name)
			assert.Nil(t, c.IdentitySeed, "column %q identity_seed", c.Name)
			assert.Nil(t, c.IdentityIncrement, "column %q identity_increment", c.Name)
			assert.Nil(t, c.Persisted, "column %q persisted", c.Name)
		}
		for _, idx := range tbl.Indexes {
			assert.Nil(t, idx.KeyDirections, "index %q key_directions", idx.Name)
			assert.Nil(t, idx.Filter, "index %q filter", idx.Name)
		}
		for _, cons := range tbl.Constraints {
			assert.Nil(t, cons.OnDelete, "constraint %q on_delete", cons.Name)
			assert.Nil(t, cons.OnUpdate, "constraint %q on_update", cons.Name)
		}
	}
	for _, v := range doc.Views {
		for _, idx := range v.Indexes {
			assert.Nil(t, idx.KeyDirections, "view index %q key_directions", idx.Name)
			assert.Nil(t, idx.Filter, "view index %q filter", idx.Name)
		}
	}
	for _, q := range doc.Sequences {
		assert.Nil(t, q.DataType, "sequence %q data_type", q.Name)
	}
}
