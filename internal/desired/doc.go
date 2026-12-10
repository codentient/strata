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

// Table is a table declaration. Schema is the resolved owner schema — the
// declared `schema` attribute, or the document default when omitted. Parse
// resolves it; a document built by hand must set it.
type Table struct {
	Schema       string
	Name         string
	Temporal     bool
	Partitioning string
	Columns      []*Column
	Constraints  []*Constraint
	Indexes      []*Index
}

// Column is a column declaration. Columns inherit their parent table's
// owner schema and never declare one. The optional definition facts are
// presence-aware: a nil pointer means the attribute was omitted — it
// matches any live value, takes the SQL Server default on creation, and is
// preserved from the live definition on an unrelated rebuild. false, zero,
// and an empty literal never collapse into omission.
type Column struct {
	Name     string
	Type     string
	Length   int
	Null     bool
	Identity bool
	Computed string
	Sparse   bool
	// Collation is the declared `collation` — a character-type collation
	// name, declared only when the column carries the attribute.
	Collation *string
	// IdentitySeed and IdentityIncrement are the declared `identity_seed`
	// and `identity_increment` — the only integer declaration facts that
	// may be negative.
	IdentitySeed      *int
	IdentityIncrement *int
	// Persisted is the declared `persisted` flag of a computed column.
	Persisted *bool
}

// Constraint is a constraint declaration. Constraints inherit their parent
// table's owner schema and never declare one. OnDelete and OnUpdate are
// the declared `on_delete` and `on_update` referential actions of a
// foreign key; nil means omitted — the action matches any live value and
// is preserved on rebuild or refused.
type Constraint struct {
	Name          string
	Kind          string // "primary key", "foreign key", "check", "default", "unique"
	Columns       []string
	Target        string // foreign key: schema-qualified target table
	TargetColumns []string
	Expression    string // check constraint expression
	OnDelete      *string
	OnUpdate      *string
}

// Index is an index declaration. Indexes inherit their parent table's or
// view's owner schema and never declare one. KeyDirections is the declared
// `key_directions` — one asc or desc direction per key column, nil when
// omitted. Filter is the declared `filter` predicate of a table's
// nonclustered index; a nil pointer means omitted, never an empty
// predicate.
type Index struct {
	Name          string
	Kind          string // "clustered" or "nonclustered"
	Unique        bool
	Columns       []string
	Included      []string
	KeyDirections []string
	Filter        *string
}

// View is a view declaration. Schema is the resolved owner schema.
type View struct {
	Schema  string
	Name    string
	Body    string
	Indexes []*Index
}

// Procedure is a stored procedure declaration. Schema is the resolved
// owner schema.
type Procedure struct {
	Schema string
	Name   string
	Body   string
}

// Function is a user-defined function declaration. Schema is the resolved
// owner schema.
type Function struct {
	Schema string
	Name   string
	Body   string
}

// Trigger is a DML or DDL trigger declaration. For a DML trigger, Schema
// is the resolved owner schema and On is the declared parent reference
// from `on` — empty when a legacy declaration omits it. A database-scoped
// DDL trigger carries neither: it is never assigned the default schema and
// has no DML parent.
type Trigger struct {
	Schema string
	On     string
	Name   string
	Body   string
}

// Type is a user-defined type declaration. Schema is the resolved owner
// schema.
type Type struct {
	Schema string
	Name   string
	Base   string
	Length int
}

// Sequence is a sequence declaration. Schema is the resolved owner schema.
// Start, Minimum, Maximum, and Increment carry signed declaration integers
// — the only sequence facts that may be negative. Increment is
// presence-aware: nil means the attribute was omitted, which is not a
// declared zero. DataType is the declared `data_type`, nil when omitted.
type Sequence struct {
	Schema    string
	Name      string
	Start     int
	Minimum   int
	Maximum   int
	Increment *int
	Cycle     bool
	DataType  *string
}

// Synonym is a synonym declaration. Schema is the resolved owner schema.
type Synonym struct {
	Schema string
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
