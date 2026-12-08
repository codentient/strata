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
// a built-in SQL Server 2022 type, or a declared user-defined type. It
// returns nil when valid, or a diagnostic explaining the failure.
// length is the declaration's separate length fact: it is consulted only
// in the bare single-parameter built-in case, where it lifts the bare form
// to the parameterized form the built-in spec requires.
func validateTypeName(name string, doc *Document, length int) *Diagnostic {
	if strings.TrimSpace(name) == "" {
		return &Diagnostic{Rule: "required", Detail: "a type is required"}
	}
	parts := strings.Split(name, ".")
	if len(parts) > 2 {
		return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("type %q: more than a schema-qualified form (schema.type)", name)}
	}
	base := name
	if len(parts) == 2 {
		schemaPart := strings.TrimSpace(parts[0])
		if schemaPart == "" {
			return &Diagnostic{Rule: "unsupported type form", Detail: fmt.Sprintf("type %q has an empty schema qualifier", name)}
		}
		if declaredSchema(doc, schemaPart) == nil {
			return &Diagnostic{Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of type %q is not declared", schemaPart, name)}
		}
		base = strings.TrimSpace(parts[1])
	}
	typeName := base
	if open := strings.Index(typeName, "("); open != -1 {
		typeName = typeName[:open]
	}
	lower := strings.ToLower(strings.TrimSpace(typeName))

	if spec, ok := builtinTypes[lower]; ok {
		if len(parts) == 2 {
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

	// Not a built-in type — it must name a declared user-defined type.
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		if SameName(ty.Name, strings.TrimSpace(typeName)) {
			// A declared user-defined type carries no parameters.
			if strings.Contains(base, "(") {
				return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("user-defined type %q takes no parameters", base)}
			}
			return nil
		}
	}
	return &Diagnostic{Rule: "unknown type name", Detail: fmt.Sprintf("type %q is neither a built-in type nor a declared user-defined type", name)}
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

// declaredUDT returns the declared user-defined type whose name matches,
// compared with SameName, or nil.
func declaredUDT(doc *Document, name string) *Type {
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		if SameName(ty.Name, name) {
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
// length at all.
func validateLength(base string, length int, doc *Document) *Diagnostic {
	if length <= 0 {
		return nil
	}
	b := strings.TrimSpace(base)
	if strings.Contains(b, "(") {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("declared length %d is incompatible with parameterized base %s", length, b)}
	}
	parts := strings.Split(b, ".")
	if len(parts) == 2 {
		// A built-in carries no schema qualifier — the validator refuses it,
		// and the length fact is never carried by it, regardless of whether
		// the schema part is empty.
		if _, ok := builtinTypes[strings.ToLower(strings.TrimSpace(parts[1]))]; ok {
			return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("built-in type %q carries no schema qualifier", b)}
		}
	}
	name := b
	if len(parts) == 2 {
		name = strings.TrimSpace(parts[1])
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
	if declaredUDT(doc, name) != nil {
		return &Diagnostic{Rule: "invalid parameter shape", Detail: fmt.Sprintf("length is not meaningful for user-defined type %q (the type carries no parameters)", name)}
	}
	return nil
}

// ParameterizedType returns the parameterized form of a bare base carrying a
// length fact, or "" when the length cannot be carried by the base. The
// facts are the same as validateLength's: a length on a parameterized base
// is refused; a bare single-parameter built-in is lifted; two-parameter and
// no-parameter built-ins and user-defined types carry no length; an
// unrecognized base passes through unchanged so the caller can report it.
func ParameterizedType(base string, length int, doc *Document) string {
	if length <= 0 {
		return strings.TrimSpace(base)
	}
	b := strings.TrimSpace(base)
	if strings.Contains(b, "(") {
		return ""
	}
	parts := strings.Split(b, ".")
	if len(parts) == 2 {
		// A built-in carries no schema qualifier — refused, never silently rewritten.
		if _, ok := builtinTypes[strings.ToLower(strings.TrimSpace(parts[1]))]; ok {
			return ""
		}
	}
	name := b
	if len(parts) == 2 {
		name = strings.TrimSpace(parts[1])
	}
	lower := strings.ToLower(name)
	if spec, ok := builtinTypes[lower]; ok {
		if spec.paramMax != 1 || spec.optional {
			return ""
		}
		return fmt.Sprintf("%s(%d)", name, length)
	}
	if declaredUDT(doc, name) != nil {
		return ""
	}
	return ""
}

// foreignKeyTable returns the declared table whose name matches, or nil.
func foreignKeyTable(doc *Document, table string) *Table {
	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		if SameName(t.Name, table) {
			return t
		}
	}
	return nil
}

// findDeclaredObject returns the declared table, view, procedure, or
// function whose name matches, or nil.
func findDeclaredObject(doc *Document, name string) (kind, nameMatched string, found bool) {
	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		if SameName(t.Name, name) {
			return "table", t.Name, true
		}
	}
	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		if SameName(v.Name, name) {
			return "view", v.Name, true
		}
	}
	for _, p := range doc.Procedures {
		if p == nil {
			continue
		}
		if SameName(p.Name, name) {
			return "procedure", p.Name, true
		}
	}
	for _, f := range doc.Functions {
		if f == nil {
			continue
		}
		if SameName(f.Name, name) {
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
	parts := strings.Split(c.Target, ".")
	if len(parts) > 2 {
		add(Diagnostic{
			Subject: subject,
			Rule:    "unsupported foreign-key target form",
			Detail:  fmt.Sprintf("target %q: more than a schema-qualified form (schema.table)", c.Target),
		})
		return
	}
	if len(parts) == 2 {
		schemaPart := strings.TrimSpace(parts[0])
		if schemaPart == "" {
			add(Diagnostic{Subject: subject, Rule: "invalid foreign-key target form", Detail: fmt.Sprintf("target %q has an empty schema part", c.Target)})
			return
		}
		// The schema part must be declared.
		if declaredSchema(doc, schemaPart) == nil {
			// Treat an undeclared schema as an unresolvable reference.
			add(Diagnostic{Subject: subject, Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of foreign-key target %q is not declared", schemaPart, c.Target)})
			return
		}
	}
	tablePart := strings.TrimSpace(parts[len(parts)-1])
	if tablePart == "" {
		add(Diagnostic{Subject: subject, Rule: "invalid foreign-key target form", Detail: fmt.Sprintf("target %q has an empty table part", c.Target)})
		return
	}
	if foreignKeyTable(doc, tablePart) == nil {
		add(Diagnostic{
			Subject: subject,
			Rule:    "foreign key target not declared",
			Detail:  fmt.Sprintf("target %q does not name a declared table", c.Target),
		})
	}
}

func checkSynonymTarget(s *Synonym, doc *Document, add func(Diagnostic)) {
	subject := fmt.Sprintf("synonym %q target", s.Name)
	if strings.TrimSpace(s.Target) == "" {
		add(Diagnostic{Subject: subject, Rule: "required", Detail: "synonym target is required"})
		return
	}
	parts := strings.Split(s.Target, ".")
	if len(parts) > 2 {
		add(Diagnostic{
			Subject: subject,
			Rule:    "unsupported synonym target form",
			Detail:  fmt.Sprintf("target %q: more than a schema-qualified form (schema.object) — cross-database or cross-server targets are not supported", s.Target),
		})
		return
	}
	baseName := strings.TrimSpace(parts[len(parts)-1])
	if baseName == "" {
		add(Diagnostic{Subject: subject, Rule: "invalid synonym target form", Detail: fmt.Sprintf("target %q has an empty object part", s.Target)})
		return
	}
	if len(parts) == 2 {
		schemaPart := strings.TrimSpace(parts[0])
		if schemaPart == "" {
			add(Diagnostic{Subject: subject, Rule: "invalid synonym target form", Detail: fmt.Sprintf("target %q has an empty schema part", s.Target)})
			return
		}
		if declaredSchema(doc, schemaPart) == nil {
			add(Diagnostic{Subject: subject, Rule: "unresolved reference", Detail: fmt.Sprintf("schema %q of synonym target %q is not declared", schemaPart, s.Target)})
			return
		}
	}
	// The target must be a declared table, view, stored procedure,
	// or function — never a synonym chain, never an object of any
	// other kind.
	_, _, found := findDeclaredObject(doc, baseName)
	if !found {
		add(Diagnostic{
			Subject: subject,
			Rule:    "unsupported synonym target",
			Detail:  fmt.Sprintf("target %q must be a declared table, view, stored procedure, or function (SQL Server does not allow synonym chains)", s.Target),
		})
		return
	}
	// A synonym may not target another synonym — the declared-object
	// lookup above never finds synonyms, so a synonym named like a
	// declared synonym will not be found (or be rejected as unsupported),
	// which keeps synonym chains out.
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

	// Schema-scoped objects share one namespace within the default
	// schema: tables, types, sequences, synonyms, functions, procedures,
	// DML triggers, views, and constraints.
	var schemaScoped []struct {
		kind string
		name string
	}
	addScope := func(kind, name string) {
		if strings.TrimSpace(name) == "" {
			return
		}
		for _, existing := range schemaScoped {
			if SameName(existing.name, name) {
				add(Diagnostic{
					Subject: fmt.Sprintf("%s %q", kind, name),
					Rule:    "duplicate name",
					Detail:  fmt.Sprintf("declared more than once in the default schema; first seen as %s", existing.kind),
				})
				return
			}
		}
		schemaScoped = append(schemaScoped, struct {
			kind string
			name string
		}{kind, name})
	}

	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		addScope("table", t.Name)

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
			if d := validateTypeName(c.Type, doc, c.Length); d != nil {
				d.Subject = fmt.Sprintf("column %q type", c.Name)
				add(*d)
			}
			if d := validateLength(c.Type, c.Length, doc); d != nil {
				d.Subject = fmt.Sprintf("column %q length", c.Name)
				add(*d)
			}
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
		}

		// Constraints — schema-scoped, shared namespace. Also FK targets.
		for _, cons := range t.Constraints {
			if cons == nil || strings.TrimSpace(cons.Name) == "" {
				continue
			}
			addScope("constraint", cons.Name)
			if !containsFold(supportedConstraintKinds, cons.Kind) {
				add(Diagnostic{Subject: fmt.Sprintf("constraint %q kind", cons.Name), Rule: "unsupported kind", Detail: fmt.Sprintf("constraint kind %q is not supported (primary key, foreign key, check, default, unique)", cons.Kind)})
			}
			if SameName(cons.Kind, "foreign key") {
				checkForeignKeyTarget(cons, doc, add)
			}
		}
	}

	for _, v := range doc.Views {
		if v == nil {
			continue
		}
		addScope("view", v.Name)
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
		}
	}

	for _, proc := range doc.Procedures {
		if proc == nil {
			continue
		}
		addScope("procedure", proc.Name)
	}
	for _, fn := range doc.Functions {
		if fn == nil {
			continue
		}
		addScope("function", fn.Name)
	}
	for _, tr := range doc.Triggers {
		if tr == nil {
			continue
		}
		addScope("trigger", tr.Name)
	}
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		addScope("type", ty.Name)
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
		addScope("sequence", q.Name)
	}
	for _, syn := range doc.Synonyms {
		if syn == nil {
			continue
		}
		addScope("synonym", syn.Name)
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
