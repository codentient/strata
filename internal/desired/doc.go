// Package desired implements the desired-state file format: typed
// sections for structural objects, opaque raw-text bodies for
// stored procedures, functions, triggers, and views, and the
// temporal and partitioning attributes on tables.
package desired

import (
	"fmt"
	"strings"
)

// Document is the parsed form of a strata.hcl file.
type Document struct {
	DefaultSchema string
	Schemas       []*Schema
	Tables        []*Table
	Views         []*View
	Procedures    []*Procedure
	Functions     []*Function
	Triggers      []*Trigger // DML triggers
	DDLTriggers   []*Trigger // database-scoped DDL triggers
	Types         []*Type
	Sequences     []*Sequence
	Synonyms      []*Synonym
	// Unknown collects declarations the parser could not interpret as
	// supported objects. Validate names them; the parser never drops them.
	Unknown []*UnknownObject
}

// Schema is a schema declaration.
type Schema struct {
	Name string
}

// Table is a table declaration.
type Table struct {
	Name         string
	Temporal     bool
	Partitioning string
	Columns      []*Column
	Constraints  []*Constraint
	Indexes      []*Index
}

// Column is a column declaration.
type Column struct {
	Name     string
	Type     string
	Length   int
	Null     bool
	Identity bool
	Computed string
	Sparse   bool
}

// Constraint is a constraint declaration.
type Constraint struct {
	Name          string
	Kind          string // "primary key", "foreign key", "check", "default", "unique"
	Columns       []string
	Target        string // foreign key: schema-qualified target table
	TargetColumns []string
	Expression    string // check constraint expression
}

// Index is an index declaration.
type Index struct {
	Name     string
	Kind     string // "clustered" or "nonclustered"
	Unique   bool
	Columns  []string
	Included []string
}

// View is a view declaration.
type View struct {
	Name    string
	Body    string
	Indexes []*Index
}

// Procedure is a stored procedure declaration.
type Procedure struct {
	Name string
	Body string
}

// Function is a user-defined function declaration.
type Function struct {
	Name string
	Body string
}

// Trigger is a DML or DDL trigger declaration.
type Trigger struct {
	Name string
	Body string
}

// Type is a user-defined type declaration.
type Type struct {
	Name   string
	Base   string
	Length int
}

// Sequence is a sequence declaration.
type Sequence struct {
	Name      string
	Start     int
	Minimum   int
	Maximum   int
	Increment int
	Cycle     bool
}

// Synonym is a synonym declaration.
type Synonym struct {
	Name   string
	Target string
}

// UnknownObject is a declaration the parser could not interpret as a
// supported object kind.
type UnknownObject struct {
	Kind string
	Name string
	Line int
}

// Serialize writes the document back in the canonical declarative form.
// Unknown declarations are omitted; they cannot be re-emitted faithfully.
func (d *Document) Serialize() string {
	var b strings.Builder
	b.WriteString(`default_schema = "`)
	b.WriteString(escape(d.DefaultSchema))
	b.WriteString("\"\n")
	for _, s := range d.Schemas {
		b.WriteString("\nschema \"")
		b.WriteString(escape(s.Name))
		b.WriteString("\"\n")
	}
	for _, t := range d.Tables {
		serializeTable(&b, t)
	}
	for _, v := range d.Views {
		serializeView(&b, v)
	}
	for _, p := range d.Procedures {
		serializeBody(&b, "procedure", p.Name, p.Body)
	}
	for _, f := range d.Functions {
		serializeBody(&b, "function", f.Name, f.Body)
	}
	for _, t := range d.Triggers {
		serializeBody(&b, "trigger", t.Name, t.Body)
	}
	for _, t := range d.DDLTriggers {
		serializeBody(&b, "ddl_trigger", t.Name, t.Body)
	}
	for _, t := range d.Types {
		serializeType(&b, t)
	}
	for _, q := range d.Sequences {
		serializeSequence(&b, q)
	}
	for _, s := range d.Synonyms {
		serializeSynonym(&b, s)
	}
	return b.String()
}

func escape(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\t", `\t`)
	return r.Replace(s)
}

func serializeTable(b *strings.Builder, t *Table) {
	b.WriteString("\ntable \"")
	b.WriteString(escape(t.Name))
	b.WriteString("\" {\n")
	if t.Temporal {
		b.WriteString("  temporal = true\n")
	}
	if t.Partitioning != "" {
		b.WriteString("  partitioning = \"")
		b.WriteString(escape(t.Partitioning))
		b.WriteString("\"\n")
	}
	for _, c := range t.Columns {
		b.WriteString("  column \"")
		b.WriteString(escape(c.Name))
		b.WriteString("\" {\n")
		b.WriteString("    type = \"")
		b.WriteString(escape(c.Type))
		b.WriteString("\"\n")
		if c.Length > 0 {
			fmt.Fprintf(b, "    length = %d\n", c.Length)
		}
		if !c.Null {
			b.WriteString("    null = false\n")
		}
		if c.Identity {
			b.WriteString("    identity = true\n")
		}
		if c.Computed != "" {
			b.WriteString("    computed = \"")
			b.WriteString(escape(c.Computed))
			b.WriteString("\"\n")
		}
		if c.Sparse {
			b.WriteString("    sparse = true\n")
		}
		b.WriteString("  }\n")
	}
	for _, c := range t.Constraints {
		serializeConstraint(b, c)
	}
	for _, idx := range t.Indexes {
		serializeIndex(b, idx)
	}
	b.WriteString("}\n")
}

func serializeConstraint(b *strings.Builder, c *Constraint) {
	b.WriteString("  constraint \"")
	b.WriteString(escape(c.Name))
	b.WriteString("\" {\n")
	b.WriteString("    kind = \"")
	b.WriteString(escape(c.Kind))
	b.WriteString("\"\n")
	if len(c.Columns) > 0 {
		b.WriteString("    columns = [")
		writeStringList(b, c.Columns)
		b.WriteString("]\n")
	}
	if c.Target != "" {
		b.WriteString("    target = \"")
		b.WriteString(escape(c.Target))
		b.WriteString("\"\n")
	}
	if len(c.TargetColumns) > 0 {
		b.WriteString("    target_columns = [")
		writeStringList(b, c.TargetColumns)
		b.WriteString("]\n")
	}
	if c.Expression != "" {
		b.WriteString("    expression = \"")
		b.WriteString(escape(c.Expression))
		b.WriteString("\"\n")
	}
	b.WriteString("  }\n")
}

func serializeIndex(b *strings.Builder, idx *Index) {
	b.WriteString("  index \"")
	b.WriteString(escape(idx.Name))
	b.WriteString("\" {\n")
	b.WriteString("    kind = \"")
	b.WriteString(escape(idx.Kind))
	b.WriteString("\"\n")
	if idx.Unique {
		b.WriteString("    unique = true\n")
	}
	if len(idx.Columns) > 0 {
		b.WriteString("    columns = [")
		writeStringList(b, idx.Columns)
		b.WriteString("]\n")
	}
	if len(idx.Included) > 0 {
		b.WriteString("    include = [")
		writeStringList(b, idx.Included)
		b.WriteString("]\n")
	}
	b.WriteString("  }\n")
}

func writeStringList(b *strings.Builder, items []string) {
	for i, s := range items {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString("\"")
		b.WriteString(escape(s))
		b.WriteString("\"")
	}
}

func serializeView(b *strings.Builder, v *View) {
	b.WriteString("\nview \"")
	b.WriteString(escape(v.Name))
	b.WriteString("\" {\n")
	b.WriteString("  body = \"\"\"")
	b.WriteString(v.Body)
	b.WriteString("\"\"\"\n")
	for _, idx := range v.Indexes {
		serializeIndex(b, idx)
	}
	b.WriteString("}\n")
}

func serializeBody(b *strings.Builder, kind, name, body string) {
	b.WriteString("\n")
	b.WriteString(kind)
	b.WriteString(" \"")
	b.WriteString(escape(name))
	b.WriteString("\" {\n")
	b.WriteString("  body = \"\"\"")
	b.WriteString(body)
	b.WriteString("\"\"\"\n")
	b.WriteString("}\n")
}

func serializeType(b *strings.Builder, t *Type) {
	b.WriteString("\ntype \"")
	b.WriteString(escape(t.Name))
	b.WriteString("\" {\n")
	b.WriteString("  base = \"")
	b.WriteString(escape(t.Base))
	b.WriteString("\"\n")
	if t.Length > 0 {
		fmt.Fprintf(b, "  length = %d\n", t.Length)
	}
	b.WriteString("}\n")
}

func serializeSequence(b *strings.Builder, q *Sequence) {
	b.WriteString("\nsequence \"")
	b.WriteString(escape(q.Name))
	b.WriteString("\" {\n")
	fmt.Fprintf(b, "  start = %d\n", q.Start)
	fmt.Fprintf(b, "  minimum = %d\n", q.Minimum)
	fmt.Fprintf(b, "  maximum = %d\n", q.Maximum)
	fmt.Fprintf(b, "  increment = %d\n", q.Increment)
	b.WriteString("  cycle = ")
	if q.Cycle {
		b.WriteString("true")
	} else {
		b.WriteString("false")
	}
	b.WriteString("\n}\n")
}

func serializeSynonym(b *strings.Builder, s *Synonym) {
	b.WriteString("\nsynonym \"")
	b.WriteString(escape(s.Name))
	b.WriteString("\" {\n")
	b.WriteString("  target = \"")
	b.WriteString(escape(s.Target))
	b.WriteString("\"\n}\n")
}
