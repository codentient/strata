// Package desired implements the desired-state file format: typed
// sections for structural objects, opaque raw-text bodies for
// stored procedures, functions, triggers, and views, and the
// temporal and partitioning attributes on tables.
package desired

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
