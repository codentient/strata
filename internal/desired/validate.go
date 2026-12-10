package desired

import (
	"fmt"
	"strconv"
	"strings"
)

// Diagnostic is a single validate-rule violation. Subject names the
// offending attribute/object, Rule names the rule it broke, Detail gives
// the specifics.
type Diagnostic struct {
	Subject string
	Rule    string
	Detail  string
}

func (d Diagnostic) String() string {
	return fmt.Sprintf("%s — %s: %s", d.Subject, d.Rule, d.Detail)
}

// engineDerivedKinds are section kinds that are derived by the engine from
// declared temporal/partitioned tables, never declared. Validate names them
// explicitly so the developer sees the right reason.
var engineDerivedKinds = []string{
	"history_table",
	"partition_function",
	"partition_scheme",
}

var supportedConstraintKinds = []string{
	"primary key",
	"foreign key",
	"check",
	"default",
	"unique",
}

var supportedIndexKinds = []string{
	"clustered",
	"nonclustered",
}

var supportedFKActions = []string{
	"no_action",
	"cascade",
	"set_null",
	"set_default",
}

// characterTypes are the SQL Server types a column collation applies to.
var characterTypes = []string{"char", "varchar", "nchar", "nvarchar", "text", "ntext"}

// builtinTypeSpec describes a SQL Server 2022 built-in scalar type: its
// parameter profile. paramMax is the maximum parameter count (0 = no
// parameters); optional=true means an empty/omitted parameter list is
// acceptable for types whose parameter has a default (decimal/float/time,
// datetime2/datetimeoffset); allowsMax=true means the single parameter may
// be the keyword "max" (length-bounded character/binary types).
type builtinTypeSpec struct {
	paramMax  int
	optional  bool
	allowsMax bool
}

var builtinTypes = map[string]builtinTypeSpec{
	"bigint":           {0, false, false},
	"int":              {0, false, false},
	"smallint":         {0, false, false},
	"tinyint":          {0, false, false},
	"bit":              {0, false, false},
	"money":            {0, false, false},
	"smallmoney":       {0, false, false},
	"real":             {0, false, false},
	"smalldatetime":    {0, false, false},
	"date":             {0, false, false},
	"datetime":         {0, false, false},
	"uniqueidentifier": {0, false, false},
	"xml":              {0, false, false},
	"sql_variant":      {0, false, false},
	"hierarchyid":      {0, false, false},
	"rowversion":       {0, false, false},
	"timestamp":        {0, false, false}, // deprecated alias of rowversion
	"sysname":          {0, false, false},
	"geometry":         {0, false, false},
	"geography":        {0, false, false},
	"decimal":          {2, true, false}, // precision, scale (scale optional)
	"numeric":          {2, true, false},
	"float":            {1, true, false},
	"time":             {1, true, false},
	"datetime2":        {1, true, false},
	"datetimeoffset":   {1, true, false},
	"char":             {1, false, false},
	"varchar":          {1, false, true},
	"text":             {0, false, false},
	"nchar":            {1, false, false},
	"nvarchar":         {1, false, true},
	"ntext":            {0, false, false},
	"binary":           {1, false, false},
	"varbinary":        {1, false, true},
	"image":            {0, false, false},
}

// validateBuiltinType checks the shape of a SQL Server 2022 built-in type.
// It returns nil when valid, or a diagnostic explaining the failure.
func validateBuiltinType(name string, spec builtinTypeSpec) *Diagnostic {
	open := strings.Index(name, "(")
	if open == -1 {
		if spec.paramMax > 0 && !spec.optional {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("type %q requires a parameter (e.g. %s(1))", name, name)}
		}
		return nil
	}
	if !strings.HasSuffix(name, ")") {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("type %q is missing the closing ')'", name)}
	}
	args := name[open+1 : len(name)-1]
	if strings.TrimSpace(args) == "" {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("type %q has empty parameters", name)}
	}
	parts := strings.Split(args, ",")
	if len(parts) > spec.paramMax {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("type %q accepts at most %d parameter(s), got %d", name, spec.paramMax, len(parts))}
	}
	for _, part := range parts {
		p := strings.TrimSpace(part)
		if spec.allowsMax && len(parts) == 1 && strings.EqualFold(p, "max") {
			return nil
		}
		if _, err := strconv.Atoi(p); err != nil {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("parameter %q of type %q is not an integer", p, name)}
		}
	}
	return nil
}

// validateTypeName checks the shape and name of a declared type string —
// a built-in SQL Server 2022 type, or a declared user-defined type in the
// resolved owner schema. It returns nil when valid, or a diagnostic
// explaining the failure. length is the declaration's separate length
// fact: it is consulted only in the bare single-parameter built-in case,
// where it lifts the bare form to the parameterized form the built-in spec
// requires.
func validateTypeName(name string, doc *Document, length int) *Diagnostic {
	if strings.TrimSpace(name) == "" {
		return &Diagnostic{Rule: "required", Detail: "a type is required"}
	}
	schema, base, qualified, problem := decodeReference(name, doc.DefaultSchema)
	if problem != nil {
		switch {
		case problem.EmptyPart == 1:
			return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("type %q has an empty schema qualifier", name)}
		case problem.TooManyParts:
			return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("type %q: more than a schema-qualified form (schema.type)", name)}
		case problem.EmptyPart == 2:
			// The name part is empty; the decoded schema still decides
			// whether the reference resolves — "int." against an
			// undeclared schema "int" is an unresolved reference.
			if declaredSchema(doc, schema) == nil {
				return &Diagnostic{Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of type %q is not declared", schema, name)}
			}
			return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("type %q has an empty type name", name)}
		default:
			return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("type %q is not a valid schema-qualified reference", name)}
		}
	}
	if qualified && declaredSchema(doc, schema) == nil {
		return &Diagnostic{Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of type %q is not declared", schema, name)}
	}
	typeName := base
	if open := strings.Index(typeName, "("); open != -1 {
		typeName = typeName[:open]
	}
	lower := strings.ToLower(strings.TrimSpace(typeName))

	if spec, ok := builtinTypes[lower]; ok {
		if qualified {
			return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("built-in type %q carries no schema qualifier", base)}
		}
		if strings.Index(base, "(") == -1 && spec.paramMax == 1 && !spec.optional && length > 0 {
			// Bare single-parameter built-in with a length fact — lifted to
			// the parameterized form; the length fills the parameter. Only the
			// length-bounded family (not optional precision types, which the
			// parameterized form alone expresses) is lifted.
			return nil
		}
		if strings.Index(base, "(") == -1 && spec.paramMax == 1 && spec.optional && length > 0 {
			// Optional precision types cannot be expressed through the length
			// fact — the parameterized form carries the parameter.
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length is not meaningful for %s (carry the parameterized form, e.g. %s(7))", base, name)}
		}
		d := validateBuiltinType(base, spec)
		if d == nil {
			return nil
		}
		d.Subject = fmt.Sprintf("type %q", name)
		return d
	}

	// Not a built-in type — it must name a declared user-defined type in
	// the resolved schema.
	if declaredUDT(doc, schema, strings.TrimSpace(typeName)) == nil {
		if qualified {
			return &Diagnostic{Rule: "unknown type name", Detail: fmt.Sprintf("type %q is not a declared user-defined type in schema %q", name, schema)}
		}
		return &Diagnostic{Rule: "unknown type name", Detail: fmt.Sprintf("type %q is neither a built-in type nor a declared user-defined type", name)}
	}
	// A declared user-defined type carries no parameters.
	if strings.Contains(base, "(") {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("user-defined type %q takes no parameters", base)}
	}
	return nil
}

// declaredSchema returns the declared schema whose name matches, compared
// with SameName — the case-insensitive duplicate-detection contract.
func declaredSchema(doc *Document, name string) *Schema {
	for _, s := range doc.Schemas {
		if s == nil {
			continue
		}
		if SameName(s.Name, name) {
			return s
		}
	}
	return nil
}

// declaredUDT returns the declared user-defined type named name in schema,
// compared with SameName, or nil.
func declaredUDT(doc *Document, schema, name string) *Type {
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		if SameName(ty.Schema, schema) && SameName(ty.Name, name) {
			return ty
		}
	}
	return nil
}

// validateLength checks the declaration's length fact against the base's
// parameter profile. A length on a parameterized base is redundant (the
// parameter is already in the base string) and is refused. A bare
// single-parameter built-in is lifted to the parameterized form by the
// length fact; two-parameter built-ins cannot carry precision and scale in
// one length; a no-parameter built-in and a user-defined type carry no
// length at all. A reference that does not decode is validateTypeName's
// to report — the length fact adds nothing to it.
func validateLength(base string, length int, doc *Document) *Diagnostic {
	if length <= 0 {
		return nil
	}
	schema, name, qualified, problem := decodeReference(base, doc.DefaultSchema)
	if problem != nil {
		return nil
	}
	if strings.Contains(name, "(") {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("declared length %d is incompatible with parameterized base %s", length, base)}
	}
	if qualified {
		// A qualified built-in is refused by validateTypeName; a qualified
		// user-defined type carries no parameters either way.
		if declaredUDT(doc, schema, name) != nil {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length is not meaningful for user-defined type %q (the type carries no parameters)", base)}
		}
		return nil
	}
	lower := strings.ToLower(name)
	if spec, ok := builtinTypes[lower]; ok {
		if spec.paramMax == 0 {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length is not meaningful for %s (no parameters)", name)}
		}
		if spec.paramMax > 1 {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length cannot carry a two-parameter type %q (e.g. %s(precision,scale))", name, name)}
		}
		if spec.optional {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length is not meaningful for %s (carry the parameterized form, e.g. %s(7))", name, name)}
		}
		return nil
	}
	if declaredUDT(doc, schema, name) != nil {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length is not meaningful for user-defined type %q (the type carries no parameters)", name)}
	}
	return nil
}

// ParameterizedType returns the parameterized form of a bare base carrying a
// length fact, or "" when the length cannot be carried by the base. The
// facts are the same as validateLength's: a length on a parameterized base
// is refused; a bare single-parameter built-in is lifted; two-parameter and
// no-parameter built-ins, user-defined types, and qualified references
// carry no length; an unrecognized base passes through unchanged so the
// caller can report it.
func ParameterizedType(base string, length int, doc *Document) string {
	if length <= 0 {
		return strings.TrimSpace(base)
	}
	schema, name, qualified, problem := decodeReference(base, doc.DefaultSchema)
	if problem != nil || qualified || strings.Contains(name, "(") {
		return ""
	}
	lower := strings.ToLower(name)
	if spec, ok := builtinTypes[lower]; ok {
		if spec.paramMax != 1 || spec.optional {
			return ""
		}
		return fmt.Sprintf("%s(%d)", name, length)
	}
	if declaredUDT(doc, schema, name) != nil {
		return ""
	}
	return ""
}

// foreignKeyTable returns the declared table named name in schema, or nil.
func foreignKeyTable(doc *Document, schema, name string) *Table {
	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		if SameName(t.Schema, schema) && SameName(t.Name, name) {
			return t
		}
	}
	return nil
}

// findDeclaredObject returns the declared table, view, procedure, or
// function named name in schema, or nil.
func findDeclaredObject(doc *Document, schema, name string) (kind, nameMatched string, found bool) {
	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		if SameName(t.Schema, schema) && SameName(t.Name, name) {
			return "table", t.Name, true
		}
	}
	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		if SameName(v.Schema, schema) && SameName(v.Name, name) {
			return "view", v.Name, true
		}
	}
	for _, p := range doc.Procedures {
		if p == nil {
			continue
		}
		if SameName(p.Schema, schema) && SameName(p.Name, name) {
			return "procedure", p.Name, true
		}
	}
	for _, f := range doc.Functions {
		if f == nil {
			continue
		}
		if SameName(f.Schema, schema) && SameName(f.Name, name) {
			return "function", f.Name, true
		}
	}
	return "", "", false
}

func checkForeignKeyTarget(c *Constraint, doc *Document, add func(Diagnostic)) {
	subject := fmt.Sprintf("constraint %q target", c.Name)
	if strings.TrimSpace(c.Target) == "" {
		add(Diagnostic{Subject: subject, Rule: "required", Detail: "foreign key target is required"})
		return
	}
	schema, name, _, problem := decodeReference(c.Target, doc.DefaultSchema)
	if problem != nil {
		if problem.TooManyParts {
			add(Diagnostic{
				Subject: subject,
				Rule:    "unsupported foreign-key target form",
				Detail:  fmt.Sprintf("target %q: more than a schema-qualified form (schema.table)", c.Target),
			})
			return
		}
		detail := fmt.Sprintf("target %q is not a valid schema-qualified reference", c.Target)
		if problem.EmptyPart == 1 {
			detail = fmt.Sprintf("target %q has an empty schema part", c.Target)
		} else if problem.EmptyPart == 2 {
			detail = fmt.Sprintf("target %q has an empty table part", c.Target)
		}
		add(Diagnostic{Subject: subject, Rule: "invalid foreign-key target form", Detail: detail})
		return
	}
	// The schema part must be declared.
	if declaredSchema(doc, schema) == nil {
		// Treat an undeclared schema as an unresolvable reference.
		add(Diagnostic{Subject: subject, Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of foreign-key target %q is not declared", schema, c.Target)})
		return
	}
	// The target resolves by qualified identity: a same-named table in
	// another schema never satisfies it.
	if foreignKeyTable(doc, schema, name) == nil {
		add(Diagnostic{
			Subject: subject,
			Rule:    "foreign key target not declared",
			Detail:  fmt.Sprintf("target %q does not name a declared table in schema %q", c.Target, schema),
		})
	}
}

func checkSynonymTarget(s *Synonym, doc *Document, add func(Diagnostic)) {
	subject := fmt.Sprintf("synonym %q target", s.Name)
	if strings.TrimSpace(s.Target) == "" {
		add(Diagnostic{Subject: subject, Rule: "required", Detail: "synonym target is required"})
		return
	}
	schema, name, _, problem := decodeReference(s.Target, doc.DefaultSchema)
	if problem != nil {
		if problem.TooManyParts {
			add(Diagnostic{
				Subject: subject,
				Rule:    "unsupported synonym target form",
				Detail:  fmt.Sprintf("target %q: more than a schema-qualified form (schema.object) — cross-database or cross-server targets are not supported", s.Target),
			})
			return
		}
		detail := fmt.Sprintf("target %q is not a valid schema-qualified reference", s.Target)
		if problem.EmptyPart == 1 {
			detail = fmt.Sprintf("target %q has an empty schema part", s.Target)
		} else if problem.EmptyPart == 2 {
			detail = fmt.Sprintf("target %q has an empty object part", s.Target)
		}
		add(Diagnostic{Subject: subject, Rule: "invalid synonym target form", Detail: detail})
		return
	}
	if declaredSchema(doc, schema) == nil {
		add(Diagnostic{Subject: subject, Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of synonym target %q is not declared", schema, s.Target)})
		return
	}
	// The target must be a declared table, view, stored procedure,
	// or function in the resolved schema — never a synonym chain, never
	// an object of any other kind, and never a namesake from another
	// schema. A synonym may not target another synonym — the
	// declared-object lookup below never finds synonyms, so a synonym
	// named like a declared synonym will not be found (or be rejected
	// as unsupported), which keeps synonym chains out.
	_, _, found := findDeclaredObject(doc, schema, name)
	if !found {
		add(Diagnostic{
			Subject: subject,
			Rule:    "unsupported synonym target",
			Detail:  fmt.Sprintf("target %q must be a declared table, view, stored procedure, or function in schema %q (SQL Server does not allow synonym chains)", s.Target, schema),
		})
	}
}

// checkTriggerParent checks a DML trigger's declared parent. `on` must
// decode, name a declared table or view, and sit in the trigger's own
// resolved schema. An omitted `on` is a legacy declaration — offline
// valid; a plan that would create or replace the trigger refuses it at
// the SQL Server planning seam, which attests the header and the live
// parent.
func checkTriggerParent(tr *Trigger, doc *Document, add func(Diagnostic)) {
	if strings.TrimSpace(tr.On) == "" {
		return
	}
	subject := fmt.Sprintf("trigger %q parent", tr.Name)
	schema, name, _, problem := decodeReference(tr.On, doc.DefaultSchema)
	if problem != nil {
		if problem.TooManyParts {
			add(Diagnostic{Subject: subject, Rule: "unsupported trigger parent form", Detail: fmt.Sprintf("on %q: more than a schema-qualified form (schema.object)", tr.On)})
			return
		}
		detail := fmt.Sprintf("on %q is not a valid schema-qualified reference", tr.On)
		if problem.EmptyPart == 1 {
			detail = fmt.Sprintf("on %q has an empty schema part", tr.On)
		} else if problem.EmptyPart == 2 {
			detail = fmt.Sprintf("on %q has an empty parent name", tr.On)
		}
		add(Diagnostic{Subject: subject, Rule: "invalid trigger parent form", Detail: detail})
		return
	}
	if declaredSchema(doc, schema) == nil {
		add(Diagnostic{Subject: subject, Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of trigger parent %q is not declared", schema, tr.On)})
		return
	}
	kind, _, found := findDeclaredObject(doc, schema, name)
	if !found || (kind != "table" && kind != "view") {
		add(Diagnostic{Subject: subject, Rule: "unresolved reference", Detail: fmt.Sprintf("trigger parent %q is not a declared table or view", tr.On)})
		return
	}
	if !SameName(schema, tr.Schema) {
		add(Diagnostic{
			Subject: fmt.Sprintf("trigger %q", tr.Name),
			Rule:    "owner mismatch",
			Detail:  fmt.Sprintf("on %q resolves to schema %q but the trigger is declared in schema %q", tr.On, schema, tr.Schema),
		})
	}
}

// checkIndexEntries refuses an index whose key or included column list
// carries an empty entry — the grammar accepts "" in a list, and the
// emission path would quote it into invalid SQL Server grammar.
func checkIndexEntries(idx *Index, add func(Diagnostic)) {
	for _, c := range idx.Columns {
		if strings.TrimSpace(c) == "" {
			add(Diagnostic{Subject: fmt.Sprintf("index %q key column", idx.Name), Rule: "required", Detail: "index key columns are required"})
			break
		}
	}
	for _, c := range idx.Included {
		if strings.TrimSpace(c) == "" {
			add(Diagnostic{Subject: fmt.Sprintf("index %q included column", idx.Name), Rule: "required", Detail: "index included columns are required"})
			break
		}
	}
}

// checkIndexKeyDirections refuses a key_directions list whose count does
// not match the index's key columns, or whose entries fall outside asc
// and desc.
func checkIndexKeyDirections(idx *Index, add func(Diagnostic)) {
	if idx.KeyDirections == nil {
		return
	}
	if len(idx.KeyDirections) != len(idx.Columns) {
		add(Diagnostic{Subject: fmt.Sprintf("index %q key_directions", idx.Name), Rule: "key direction mismatch", Detail: fmt.Sprintf("declares %d key direction(s) for %d key column(s)", len(idx.KeyDirections), len(idx.Columns))})
		return
	}
	for _, d := range idx.KeyDirections {
		if !containsFold([]string{"asc", "desc"}, d) {
			add(Diagnostic{Subject: fmt.Sprintf("index %q key_directions", idx.Name), Rule: "unsupported direction", Detail: fmt.Sprintf("key direction %q is not supported (asc or desc)", d)})
		}
	}
}

// checkIndexFilter refuses a filter on an index form that cannot carry
// one: a clustered index, or an index on an indexed view. A table's
// nonclustered index carries the literal predicate without strata
// interpreting its SQL.
func checkIndexFilter(idx *Index, parentIsView bool, add func(Diagnostic)) {
	if idx.Filter == nil {
		return
	}
	switch {
	case parentIsView:
		add(Diagnostic{Subject: fmt.Sprintf("index %q filter", idx.Name), Rule: "unsupported index form", Detail: "an indexed view index cannot declare a filter"})
	case SameName(idx.Kind, "clustered"):
		add(Diagnostic{Subject: fmt.Sprintf("index %q filter", idx.Name), Rule: "unsupported index form", Detail: "a clustered index cannot declare a filter"})
	}
}

// checkColumnCollation refuses a collation on a column whose underlying
// type is not a character type — built-in or through declared aliases.
func checkColumnCollation(c *Column, doc *Document, add func(Diagnostic)) {
	if c.Collation == nil {
		return
	}
	underlying := underlyingTypeName(doc, c.Type)
	if containsFold(characterTypes, underlying) {
		return
	}
	add(Diagnostic{
		Subject: fmt.Sprintf("column %q collation", c.Name),
		Rule:    "incompatible type",
		Detail:  fmt.Sprintf("collation requires a character type (%s); column type %q has underlying type %q", strings.Join(characterTypes, ", "), c.Type, underlying),
	})
}

// CarriesCollation reports whether the column's underlying type belongs to
// the character family a column collation applies to — built-in or through a
// declared alias.
func CarriesCollation(c *Column, doc *Document) bool {
	return containsFold(characterTypes, underlyingTypeName(doc, c.Type))
}

// checkColumnIdentityFacts refuses identity facts on a non-identity
// column, a zero identity increment, and persistence on a non-computed
// column.
func checkColumnIdentityFacts(c *Column, add func(Diagnostic)) {
	if !c.Identity {
		if c.IdentitySeed != nil {
			add(Diagnostic{Subject: fmt.Sprintf("column %q identity_seed", c.Name), Rule: "requires identity", Detail: "identity_seed applies only to an identity column"})
		}
		if c.IdentityIncrement != nil {
			add(Diagnostic{Subject: fmt.Sprintf("column %q identity_increment", c.Name), Rule: "requires identity", Detail: "identity_increment applies only to an identity column"})
		}
	}
	if c.IdentityIncrement != nil && *c.IdentityIncrement == 0 {
		add(Diagnostic{Subject: fmt.Sprintf("column %q identity_increment", c.Name), Rule: "zero increment", Detail: "identity_increment must not be zero"})
	}
	if c.Persisted != nil && strings.TrimSpace(c.Computed) == "" {
		add(Diagnostic{Subject: fmt.Sprintf("column %q persisted", c.Name), Rule: "requires computed", Detail: "persisted applies only to a computed column"})
	}
}

// checkForeignKeyActions validates the explicitly declared referential
// actions: the supported domain, and the compatibility of set_null and
// set_default with the referencing columns declared in the parent table.
// Omitted actions are not judged here — they match any live value and are
// preserved on rebuild or refused at plan time.
func checkForeignKeyActions(cons *Constraint, t *Table, add func(Diagnostic)) {
	for _, spec := range []struct {
		attr   string
		action *string
	}{
		{"on_delete", cons.OnDelete},
		{"on_update", cons.OnUpdate},
	} {
		if spec.action == nil {
			continue
		}
		action := *spec.action
		subject := fmt.Sprintf("constraint %q %s", cons.Name, spec.attr)
		if !containsFold(supportedFKActions, action) {
			add(Diagnostic{Subject: subject, Rule: "unsupported action", Detail: fmt.Sprintf("action %q is not supported (no_action, cascade, set_null, set_default)", action)})
			continue
		}
		if !SameName(action, "set_null") && !SameName(action, "set_default") {
			continue
		}
		for _, colName := range cons.Columns {
			col := declaredColumn(t, colName)
			if col == nil || col.Null {
				continue
			}
			if SameName(action, "set_null") {
				add(Diagnostic{Subject: subject, Rule: "incompatible action", Detail: fmt.Sprintf("set_null requires every referencing column to be nullable; column %q is NOT NULL", col.Name)})
				continue
			}
			if !tableHasDefault(t, colName) {
				add(Diagnostic{Subject: subject, Rule: "incompatible action", Detail: fmt.Sprintf("set_default requires a default on every non-nullable referencing column; column %q has no declared default", col.Name)})
			}
		}
	}
}

// checkSequenceFacts refuses a zero sequence increment and a data_type
// outside the supported sequence type set.
func checkSequenceFacts(q *Sequence, doc *Document, add func(Diagnostic)) {
	if q.Increment != nil && *q.Increment == 0 {
		add(Diagnostic{Subject: fmt.Sprintf("sequence %q increment", q.Name), Rule: "zero increment", Detail: "sequence increment must not be zero"})
	}
	if q.DataType != nil && !sequenceTypeOK(doc, *q.DataType) {
		add(Diagnostic{
			Subject: fmt.Sprintf("sequence %q data_type", q.Name),
			Rule:    "unsupported sequence type",
			Detail:  fmt.Sprintf("data_type %q must be tinyint, smallint, int, bigint, decimal with scale 0, numeric with scale 0, or a declared alias based on one of them", *q.DataType),
		})
	}
}

// declaredColumn returns the table's column named name, or nil.
func declaredColumn(t *Table, name string) *Column {
	for _, c := range t.Columns {
		if c == nil {
			continue
		}
		if SameName(c.Name, name) {
			return c
		}
	}
	return nil
}

// tableHasDefault reports whether the table declares a default constraint
// covering the column.
func tableHasDefault(t *Table, name string) bool {
	for _, c := range t.Constraints {
		if c == nil || !SameName(c.Kind, "default") {
			continue
		}
		if containsFold(c.Columns, name) {
			return true
		}
	}
	return false
}

// underlyingTypeName resolves a declared type string to its underlying
// built-in type name: a built-in with its parameters stripped, or — for a
// declared user-defined type — the recursive base resolution. The visited
// set stops alias cycles, which the declaration rules do not forbid. It
// returns "" when the type does not resolve to a built-in.
func underlyingTypeName(doc *Document, typeStr string) string {
	return resolveUnderlyingTypeName(doc, typeStr, map[string]bool{})
}

func resolveUnderlyingTypeName(doc *Document, typeStr string, visited map[string]bool) string {
	trimmed := strings.TrimSpace(typeStr)
	if trimmed == "" || visited[trimmed] {
		return ""
	}
	visited[trimmed] = true
	schema, name, _, problem := decodeReference(trimmed, doc.DefaultSchema)
	if problem != nil {
		return ""
	}
	base := name
	if open := strings.Index(base, "("); open != -1 {
		base = base[:open]
	}
	lower := strings.ToLower(strings.TrimSpace(base))
	if _, ok := builtinTypes[lower]; ok {
		return lower
	}
	udt := declaredUDT(doc, schema, lower)
	if udt == nil {
		return ""
	}
	return resolveUnderlyingTypeName(doc, udt.Base, visited)
}

// sequenceTypeOK reports whether a sequence data_type literal is one of
// the supported SQL Server sequence types: an integer built-in, decimal or
// numeric whose scale is 0 (a bare decimal/numeric defaults its scale to
// 0, which SQL Server accepts), or a declared alias whose underlying type
// is one of those. A schema-qualified built-in is not a sequence type.
func sequenceTypeOK(doc *Document, typeStr string) bool {
	_, ok := sequenceTypeResolve(doc, typeStr, map[string]bool{})
	return ok
}

// sequenceTypeResolve resolves a sequence data_type literal through declared
// aliases to its underlying built-in and reports whether the literal is a
// supported sequence type. The resolved literal names the underlying base,
// never an alias's own name: an alias is its base for sequence purposes.
func sequenceTypeResolve(doc *Document, typeStr string, visited map[string]bool) (string, bool) {
	trimmed := strings.TrimSpace(typeStr)
	if trimmed == "" || visited[trimmed] {
		return "", false
	}
	visited[trimmed] = true
	schema, name, qualified, problem := decodeReference(trimmed, doc.DefaultSchema)
	if problem != nil {
		return "", false
	}
	base := name
	params := ""
	if open := strings.Index(base, "("); open != -1 {
		if !strings.HasSuffix(base, ")") {
			return "", false
		}
		params = base[open+1 : len(base)-1]
		base = base[:open]
	}
	lower := strings.ToLower(strings.TrimSpace(base))
	if spec, ok := builtinTypes[lower]; ok {
		if qualified || validateBuiltinType(name, spec) != nil {
			return "", false
		}
		switch lower {
		case "tinyint", "smallint", "int", "bigint":
			return lower, true // the shape check passed; these take no parameters
		case "decimal", "numeric":
			if !sequenceScaleOK(params) {
				return "", false
			}
			return lower + "(" + normalizeDecimalParams(params) + ")", true
		default:
			return "", false
		}
	}
	udt := declaredUDT(doc, schema, lower)
	if udt == nil {
		return "", false
	}
	return sequenceTypeResolve(doc, udt.Base, visited)
}

// CanonicalSequenceType reports the underlying built-in type literal for a
// sequence data_type literal, resolving declared aliases to their base; the
// second result is false for a literal outside the supported sequence-type
// domain. The result is never an alias's own name.
func CanonicalSequenceType(doc *Document, typeStr string) (string, bool) {
	return sequenceTypeResolve(doc, typeStr, map[string]bool{})
}

// sequenceScaleOK reports whether decimal/numeric parameters leave the
// scale at 0. The parameter shape is validateBuiltinType's concern; the
// scale is the sequence type set's.
func sequenceScaleOK(params string) bool {
	trimmed := strings.TrimSpace(params)
	if trimmed == "" {
		return true // SQL Server defaults the scale to 0
	}
	parts := strings.Split(trimmed, ",")
	if len(parts) == 1 {
		return true // precision only — scale defaults to 0
	}
	scale, err := strconv.Atoi(strings.TrimSpace(parts[1]))
	return err == nil && scale == 0
}

// normalizeDecimalParams renders decimal parameters in the canonical
// parameterized form the catalog attests: precision and scale as integers
// with the scale defaulting to 0, so "decimal(10)", "decimal(010,0)", and a
// bare decimal name the same types as "decimal(10,0)" and "decimal(18,0)"
// and a declaration converges against the catalog instead of drifting from
// its own spelling.
func normalizeDecimalParams(params string) string {
	trimmed := strings.TrimSpace(params)
	if trimmed == "" {
		return "18,0"
	}
	parts := strings.Split(trimmed, ",")
	precision, _ := strconv.Atoi(strings.TrimSpace(parts[0]))
	scale := 0
	if len(parts) > 1 {
		scale, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	}
	return strconv.Itoa(precision) + "," + strconv.Itoa(scale)
}

// Validate checks a parsed document against the desired-state rules and
// returns the diagnostics it finds — an empty slice means the file validates.
// Declaration-independent order; every diagnostic names the object it
// concerns.
func Validate(doc *Document) []Diagnostic {
	if doc == nil {
		return []Diagnostic{{Subject: "document", Rule: "required", Detail: "document is required"}}
	}
	var diags []Diagnostic
	add := func(d Diagnostic) { diags = append(diags, d) }

	// default_schema must be present and name a declared schema.
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		add(Diagnostic{Subject: "default_schema", Rule: "required", Detail: "default_schema is required and must name a declared schema"})
	} else if declaredSchema(doc, doc.DefaultSchema) == nil {
		add(Diagnostic{
			Subject: "default_schema",
			Rule:    "unresolvable",
			Detail:  fmt.Sprintf("default_schema names schema %q, which is not declared", doc.DefaultSchema),
		})
	}

	// Empty names — the grammar accepts "" as a section name; refuse them up
	// front so no emission path ever sees one.
	emptyName := func(kind, name string) {
		if strings.TrimSpace(name) == "" {
			add(Diagnostic{Subject: kind, Rule: "required", Detail: fmt.Sprintf("%s name is required", kind)})
		}
	}
	for _, s := range doc.Schemas {
		if s == nil {
			continue
		}
		emptyName("schema", s.Name)
	}
	for _, tr := range doc.DDLTriggers {
		if tr == nil {
			continue
		}
		emptyName("ddl_trigger", tr.Name)
	}
	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		emptyName("table", t.Name)
		for _, c := range t.Columns {
			if c == nil {
				continue
			}
			emptyName("column", c.Name)
		}
		for _, idx := range t.Indexes {
			if idx == nil {
				continue
			}
			emptyName("index", idx.Name)
			checkIndexEntries(idx, add)
		}
		for _, cons := range t.Constraints {
			if cons == nil {
				continue
			}
			emptyName("constraint", cons.Name)
		}
	}
	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		emptyName("view", v.Name)
		for _, idx := range v.Indexes {
			if idx == nil {
				continue
			}
			emptyName("index", idx.Name)
			checkIndexEntries(idx, add)
		}
	}
	for _, proc := range doc.Procedures {
		if proc == nil {
			continue
		}
		emptyName("procedure", proc.Name)
	}
	for _, fn := range doc.Functions {
		if fn == nil {
			continue
		}
		emptyName("function", fn.Name)
	}
	for _, tr := range doc.Triggers {
		if tr == nil {
			continue
		}
		emptyName("trigger", tr.Name)
	}
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		emptyName("type", ty.Name)
	}
	for _, q := range doc.Sequences {
		if q == nil {
			continue
		}
		emptyName("sequence", q.Name)
	}
	for _, syn := range doc.Synonyms {
		if syn == nil {
			continue
		}
		emptyName("synonym", syn.Name)
	}

	// Resolved owners must name declared schemas. An omitted owner with a
	// missing default_schema stays empty — the default_schema diagnostic
	// above names it once, and no object identity is invented for it.
	ownerCheck := func(kind, name, schema string) {
		if schema == "" {
			return
		}
		if declaredSchema(doc, schema) == nil {
			add(Diagnostic{Subject: fmt.Sprintf("%s %q", kind, name), Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q is not declared", schema)})
		}
	}
	for _, t := range doc.Tables {
		if t != nil {
			ownerCheck("table", t.Name, t.Schema)
		}
	}
	for _, v := range doc.Views {
		if v != nil {
			ownerCheck("view", v.Name, v.Schema)
		}
	}
	for _, pr := range doc.Procedures {
		if pr != nil {
			ownerCheck("procedure", pr.Name, pr.Schema)
		}
	}
	for _, fn := range doc.Functions {
		if fn != nil {
			ownerCheck("function", fn.Name, fn.Schema)
		}
	}
	for _, tr := range doc.Triggers {
		if tr != nil {
			ownerCheck("trigger", tr.Name, tr.Schema)
		}
	}
	for _, ty := range doc.Types {
		if ty != nil {
			ownerCheck("type", ty.Name, ty.Schema)
		}
	}
	for _, q := range doc.Sequences {
		if q != nil {
			ownerCheck("sequence", q.Name, q.Schema)
		}
	}
	for _, syn := range doc.Synonyms {
		if syn != nil {
			ownerCheck("synonym", syn.Name, syn.Schema)
		}
	}

	// Schema duplicates — namespace is the database.
	var schemaSeen []string
	for _, s := range doc.Schemas {
		if s == nil || strings.TrimSpace(s.Name) == "" {
			continue
		}
		if containsFold(schemaSeen, s.Name) {
			add(Diagnostic{Subject: fmt.Sprintf("schema %q", s.Name), Rule: "duplicate name", Detail: "declared more than once in the database"})
			continue
		}
		schemaSeen = append(schemaSeen, s.Name)
	}

	// Database-scoped DDL triggers — own namespace.
	var ddlSeen []string
	for _, tr := range doc.DDLTriggers {
		if tr == nil || strings.TrimSpace(tr.Name) == "" {
			continue
		}
		if containsFold(ddlSeen, tr.Name) {
			add(Diagnostic{Subject: fmt.Sprintf("ddl_trigger %q", tr.Name), Rule: "duplicate name", Detail: "declared more than once in the database"})
			continue
		}
		ddlSeen = append(ddlSeen, tr.Name)
	}

	// Schema-scoped objects share one namespace per owner schema: tables,
	// types, sequences, synonyms, functions, procedures, DML triggers,
	// views, and constraints. The same name in two schemas is distinct;
	// the same name twice in one schema is a duplicate.
	var scoped []struct {
		schema string
		kind   string
		name   string
	}
	addScope := func(schema, kind, name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		if schema == "" {
			// A missing default_schema is named once above; no duplicate
			// namespace is invented for owners that could not resolve.
			return
		}
		for _, existing := range scoped {
			if SameName(existing.schema, schema) && SameName(existing.name, name) {
				add(Diagnostic{
					Subject: fmt.Sprintf("%s %q", kind, name),
					Rule:    "duplicate name",
					Detail:  fmt.Sprintf("declared more than once in schema %q; first seen as %s", schema, existing.kind),
				})
				return
			}
		}
		scoped = append(scoped, struct {
			schema string
			kind   string
			name   string
		}{schema, kind, name})
	}

	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		addScope(t.Schema, "table", t.Name)

		// Column duplicates within the table.
		var colSeen []string
		for _, c := range t.Columns {
			if c == nil || strings.TrimSpace(c.Name) == "" {
				continue
			}
			if containsFold(colSeen, c.Name) {
				add(Diagnostic{Subject: fmt.Sprintf("column %q", c.Name), Rule: "duplicate name", Detail: fmt.Sprintf("declared more than once in table %q", t.Name)})
				continue
			}
			colSeen = append(colSeen, c.Name)
			// A computed column may omit its type: SQL Server infers it and
			// the emitter renders the expression without one. A type declared
			// on a computed column still validates.
			if c.Computed == "" || strings.TrimSpace(c.Type) != "" {
				if d := validateTypeName(c.Type, doc, c.Length); d != nil {
					d.Subject = fmt.Sprintf("column %q type", c.Name)
					add(*d)
				}
				if d := validateLength(c.Type, c.Length, doc); d != nil {
					d.Subject = fmt.Sprintf("column %q length", c.Name)
					add(*d)
				}
			}
			checkColumnCollation(c, doc, add)
			checkColumnIdentityFacts(c, add)
		}

		// Index duplicates and kinds within the table.
		var idxSeen []string
		for _, idx := range t.Indexes {
			if idx == nil || strings.TrimSpace(idx.Name) == "" {
				continue
			}
			if containsFold(idxSeen, idx.Name) {
				add(Diagnostic{Subject: fmt.Sprintf("index %q", idx.Name), Rule: "duplicate name", Detail: fmt.Sprintf("declared more than once in table %q", t.Name)})
				continue
			}
			idxSeen = append(idxSeen, idx.Name)
			if !containsFold(supportedIndexKinds, idx.Kind) {
				add(Diagnostic{Subject: fmt.Sprintf("index %q kind", idx.Name), Rule: "unsupported kind", Detail: fmt.Sprintf("index kind %q is not supported (clustered or nonclustered)", idx.Kind)})
			}
			checkIndexKeyDirections(idx, add)
			checkIndexFilter(idx, false, add)
		}

		// Constraints — schema-scoped, shared namespace. Also FK targets.
		for _, cons := range t.Constraints {
			if cons == nil || strings.TrimSpace(cons.Name) == "" {
				continue
			}
			addScope(t.Schema, "constraint", cons.Name)
			if !containsFold(supportedConstraintKinds, cons.Kind) {
				add(Diagnostic{Subject: fmt.Sprintf("constraint %q kind", cons.Name), Rule: "unsupported kind", Detail: fmt.Sprintf("constraint kind %q is not supported (primary key, foreign key, check, default, unique)", cons.Kind)})
			}
			if SameName(cons.Kind, "foreign key") {
				checkForeignKeyTarget(cons, doc, add)
				checkForeignKeyActions(cons, t, add)
			}
		}
	}

	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		addScope(v.Schema, "view", v.Name)
		// Index duplicates and kinds within the view.
		var idxSeen []string
		for _, idx := range v.Indexes {
			if idx == nil || strings.TrimSpace(idx.Name) == "" {
				continue
			}
			if containsFold(idxSeen, idx.Name) {
				add(Diagnostic{Subject: fmt.Sprintf("index %q", idx.Name), Rule: "duplicate name", Detail: fmt.Sprintf("declared more than once in view %q", v.Name)})
				continue
			}
			idxSeen = append(idxSeen, idx.Name)
			if !containsFold(supportedIndexKinds, idx.Kind) {
				add(Diagnostic{Subject: fmt.Sprintf("index %q kind", idx.Name), Rule: "unsupported kind", Detail: fmt.Sprintf("index kind %q is not supported (clustered or nonclustered)", idx.Kind)})
			}
			checkIndexKeyDirections(idx, add)
			checkIndexFilter(idx, true, add)
		}
	}

	for _, proc := range doc.Procedures {
		if proc == nil {
			continue
		}
		addScope(proc.Schema, "procedure", proc.Name)
	}
	for _, fn := range doc.Functions {
		if fn == nil {
			continue
		}
		addScope(fn.Schema, "function", fn.Name)
	}
	for _, tr := range doc.Triggers {
		if tr == nil {
			continue
		}
		addScope(tr.Schema, "trigger", tr.Name)
		checkTriggerParent(tr, doc, add)
	}
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		addScope(ty.Schema, "type", ty.Name)
		if d := validateTypeName(ty.Base, doc, ty.Length); d != nil {
			d.Subject = fmt.Sprintf("type %q base", ty.Name)
			add(*d)
		}
		if d := validateLength(ty.Base, ty.Length, doc); d != nil {
			d.Subject = fmt.Sprintf("type %q length", ty.Name)
			add(*d)
		}
	}
	for _, q := range doc.Sequences {
		if q == nil {
			continue
		}
		addScope(q.Schema, "sequence", q.Name)
		checkSequenceFacts(q, doc, add)
	}
	for _, syn := range doc.Synonyms {
		if syn == nil {
			continue
		}
		addScope(syn.Schema, "synonym", syn.Name)
		checkSynonymTarget(syn, doc, add)
	}

	// Unknown / unsupported objects — named, with the engine-derived
	// rule for the kinds strata derives itself.
	for _, u := range doc.Unknown {
		if u == nil {
			continue
		}
		if containsFold(engineDerivedKinds, u.Kind) {
			add(Diagnostic{
				Subject: fmt.Sprintf("%s %q", u.Kind, u.Name),
				Rule:    "engine-derived object",
				Detail:  "history tables, partition functions, and partition schemes are derived by the engine from declared temporal/partitioned tables, never declared",
			})
			continue
		}
		add(Diagnostic{
			Subject: fmt.Sprintf("%s %q", u.Kind, u.Name),
			Rule:    "unsupported kind",
			Detail:  "declarations outside the supported scope are not allowed",
		})
	}

	return diags
}
