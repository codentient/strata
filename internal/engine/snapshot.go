// Snapshot is the one cross-engine record: the fresh, read-only view of a
// live database that the delta is computed from. The engine computes its
// Hash at build time and the artifact carries exactly that value. Never
// mutate a Snapshot after it is built.
package engine

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
)

// SchemaRecord is one live schema.
type SchemaRecord struct {
	Name string
}

// TableRecord is one live table with its temporal and partitioning facts.
type TableRecord struct {
	Schema               string
	Name                 string
	Temporal             bool
	TemporalHistoryTable string
	Partitioned          bool
	PartitionFunction    string
	PartitionScheme      string
}

// ColumnRecord is one live column with the facts the structural comparison
// (task 5.1) needs to compare it.
type ColumnRecord struct {
	Schema             string
	Table              string
	Name               string
	Type               string
	Collation          string
	Nullable           bool
	IsIdentity         bool
	IdentitySeed       int64
	IdentityIncrement  int64
	ComputedExpression string
	Persisted          bool
	Sparse             bool
	Temporal           bool
}

// IndexRecord is one live index with the facts the structural comparison
// needs (kind, key columns, key direction, included columns, clustering,
// uniqueness, filtering).
type IndexRecord struct {
	Schema           string
	Table            string
	Name             string
	Kind             string // "clustered" or "nonclustered"
	Keys             []string
	KeyDirections    []string // per-key "asc" or "desc"
	Included         []string
	IsUnique         bool
	FilterExpression string
}

// ConstraintRecord is one live constraint with the facts the structural
// comparison needs (kind, folded expression, enabled state, actions, FK
// identity).
type ConstraintRecord struct {
	Schema            string
	Table             string
	Name              string
	Kind              string // "primary key", "foreign key", "check", "default", "unique"
	Expression        string
	Enabled           bool
	Untrusted         bool
	DeleteAction      string
	UpdateAction      string
	ReferencedSchema  string
	ReferencedTable   string
	ReferencedColumns []string
	Columns           []string // the table-side columns the constraint governs
}

// TypeRecord is one live user-defined type with its underlying base. Base
// is the underlying system type definition — the parameterized form the
// catalog facts render (e.g. "varchar(50)", "decimal(19,4)"), never the
// alias's own name. MaxLength, Precision, Scale, and Nullable are the
// alias definition's size, precision, scale, and nullability as the
// catalog reports them — the facts that distinguish two aliases over the
// same system type.
type TypeRecord struct {
	Schema string
	Name   string
	Base   string
	// MaxLength is the underlying type's byte size as the catalog reports
	// it (-1 for max); Precision and Scale are the precision and scale of
	// the definition as the catalog reports them.
	MaxLength int
	Precision int
	Scale     int
	Nullable  bool
}

// SequenceRecord is one live sequence with the facts the structural
// comparison needs. DataType is the sequence's data type definition — the
// parameterized form the catalog facts render ("decimal(19,0)"), or the
// bare system type name for types that carry no parameters.
type SequenceRecord struct {
	Schema      string
	Name        string
	Start       int64
	Increment   int64
	Min         int64
	Max         int64
	Cycle       bool
	OwnerSchema string
	DataType    string
	// CurrentValue is the last value the live sequence allocated, or nil
	// when the snapshot could not attest one. Bounds changes and refusals
	// are judged against it: SQL Server rejects a bounds ALTER that would
	// leave the issued state outside the new bounds.
	CurrentValue *int64
}

// SynonymRecord is one live synonym with its base object and target form.
// TargetForm is the arity of the live target ("two-part", "three-part", or
// "four-part"); three- and four-part forms are unsupported by the plan.
type SynonymRecord struct {
	Schema     string
	Name       string
	BaseSchema string
	BaseObject string
	TargetForm string
}

// ViewRecord is one live view with its body and index names.
type ViewRecord struct {
	Schema     string
	Name       string
	Body       string
	IndexNames []string
}

// RoutineRecord is one live stored procedure or function with the body the
// comparison folds.
type RoutineRecord struct {
	Schema   string
	Name     string
	Kind     string // "procedure" or "function"
	Body     string
	Settings []string
	// Signed is true when SQL Server reports an explicit module signature.
	// The planner refuses any in-place change to a signed module because an
	// ALTER or CREATE OR ALTER path would remove the signature and the
	// permissions it supplied.
	Signed bool
}

// TriggerRecord is one live trigger (DML or DDL) with its body. Schema is
// the trigger's schema context — for a DML trigger, the parent's schema;
// for a database-scoped DDL trigger, empty: a DDL trigger is never assigned
// the default schema. ParentSchema and ParentTable are the catalog-attested
// parent identity of a DML trigger — the table or view it fires on. A
// database-scoped DDL trigger carries no parent.
type TriggerRecord struct {
	Schema       string
	Name         string
	Kind         string // "dml" or "ddl"
	ParentSchema string
	ParentTable  string
	Body         string
}

// PartitionFunctionRecord is one live partition function with its
// definition text.
type PartitionFunctionRecord struct {
	Schema     string
	Name       string
	Definition string
}

// PartitionSchemeRecord is one live partition scheme with its definition
// text and NEXT USED filegroup.
type PartitionSchemeRecord struct {
	Schema            string
	Name              string
	Definition        string
	NextUsedFilegroup string
}

// Snapshot is a fresh, complete, read-only view of a live database.
//
// The engine populates it from the catalog (never from the desired-state
// file) and computes Hash at build time. Nothing may mutate a Snapshot
// after it is built; the planner works from the frozen value.
type Snapshot struct {
	Target             string
	Schemas            []SchemaRecord
	Tables             []TableRecord
	Columns            []ColumnRecord
	Indexes            []IndexRecord
	Constraints        []ConstraintRecord
	Types              []TypeRecord
	Sequences          []SequenceRecord
	Synonyms           []SynonymRecord
	Views              []ViewRecord
	Routines           []RoutineRecord
	Triggers           []TriggerRecord
	PartitionFunctions []PartitionFunctionRecord
	PartitionSchemes   []PartitionSchemeRecord

	// Hash covers the canonical content of this snapshot — every field
	// above, in canonical order. Any change to the content changes the
	// hash; any change outside this snapshot does not.
	Hash string
}

// ComputeHash serializes the snapshot canonically and hashes it. It is
// exported so the read path (and any future artifact writer) can re-verify
// a snapshot's hash without going through any construction path.
//
// The canonical form sorts every section in a stable order — (Schema, Name)
// where the section is schema-scoped, then Table/Name for objects with a
// containing table, and Name alone for database-scoped sections — so equal
// content hashes identically regardless of the catalog's return order.
func ComputeHash(s *Snapshot) string {
	if s == nil {
		return ""
	}
	canonical := *s
	// Normalize nil sections to empty slices before canonicalizing: an
	// all-nil snapshot and an all-empty snapshot describe the same content,
	// and the hash must not distinguish them.
	if canonical.Schemas == nil {
		canonical.Schemas = []SchemaRecord{}
	}
	if canonical.Tables == nil {
		canonical.Tables = []TableRecord{}
	}
	if canonical.Columns == nil {
		canonical.Columns = []ColumnRecord{}
	}
	if canonical.Indexes == nil {
		canonical.Indexes = []IndexRecord{}
	}
	if canonical.Constraints == nil {
		canonical.Constraints = []ConstraintRecord{}
	}
	if canonical.Types == nil {
		canonical.Types = []TypeRecord{}
	}
	if canonical.Sequences == nil {
		canonical.Sequences = []SequenceRecord{}
	}
	if canonical.Synonyms == nil {
		canonical.Synonyms = []SynonymRecord{}
	}
	if canonical.Views == nil {
		canonical.Views = []ViewRecord{}
	}
	if canonical.Routines == nil {
		canonical.Routines = []RoutineRecord{}
	}
	if canonical.Triggers == nil {
		canonical.Triggers = []TriggerRecord{}
	}
	if canonical.PartitionFunctions == nil {
		canonical.PartitionFunctions = []PartitionFunctionRecord{}
	}
	if canonical.PartitionSchemes == nil {
		canonical.PartitionSchemes = []PartitionSchemeRecord{}
	}

	// Nested slices: logically-empty content must hash identically whether
	// a caller built it with nil or with an empty slice. Records are copied
	// so the caller's snapshot is never mutated.
	canonical.Indexes = normalizeIndexRecords(canonical.Indexes)
	canonical.Constraints = normalizeConstraintRecords(canonical.Constraints)
	canonical.Views = normalizeViewRecords(canonical.Views)
	canonical.Routines = normalizeRoutineRecords(canonical.Routines)

	canonical.Schemas = sortRecords(canonical.Schemas, func(a, b SchemaRecord) bool {
		return a.Name < b.Name
	})
	canonical.Tables = sortRecords(canonical.Tables, func(a, b TableRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Columns = sortRecords(canonical.Columns, func(a, b ColumnRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		return a.Name < b.Name
	})
	canonical.Indexes = sortRecords(canonical.Indexes, func(a, b IndexRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		return a.Name < b.Name
	})
	canonical.Constraints = sortRecords(canonical.Constraints, func(a, b ConstraintRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		if a.Table != b.Table {
			return a.Table < b.Table
		}
		return a.Name < b.Name
	})
	canonical.Types = sortRecords(canonical.Types, func(a, b TypeRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Sequences = sortRecords(canonical.Sequences, func(a, b SequenceRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Synonyms = sortRecords(canonical.Synonyms, func(a, b SynonymRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Views = sortRecords(canonical.Views, func(a, b ViewRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Routines = sortRecords(canonical.Routines, func(a, b RoutineRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Triggers = sortRecords(canonical.Triggers, func(a, b TriggerRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.PartitionFunctions = sortRecords(canonical.PartitionFunctions, func(a, b PartitionFunctionRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.PartitionSchemes = sortRecords(canonical.PartitionSchemes, func(a, b PartitionSchemeRecord) bool {
		if a.Schema != b.Schema {
			return a.Schema < b.Schema
		}
		return a.Name < b.Name
	})
	canonical.Hash = ""

	data, err := json.Marshal(canonical)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// normalizeIndexRecords returns a copy of records with every nested slice
// normalized to a non-nil []string.
func normalizeIndexRecords(records []IndexRecord) []IndexRecord {
	if len(records) == 0 {
		return records
	}
	out := make([]IndexRecord, len(records))
	for i, r := range records {
		if r.Keys == nil {
			r.Keys = []string{}
		}
		if r.KeyDirections == nil {
			r.KeyDirections = []string{}
		}
		if r.Included == nil {
			r.Included = []string{}
		}
		out[i] = r
	}
	return out
}

func normalizeConstraintRecords(records []ConstraintRecord) []ConstraintRecord {
	if len(records) == 0 {
		return records
	}
	out := make([]ConstraintRecord, len(records))
	for i, r := range records {
		if r.Columns == nil {
			r.Columns = []string{}
		}
		if r.ReferencedColumns == nil {
			r.ReferencedColumns = []string{}
		}
		out[i] = r
	}
	return out
}

func normalizeViewRecords(records []ViewRecord) []ViewRecord {
	if len(records) == 0 {
		return records
	}
	out := make([]ViewRecord, len(records))
	for i, r := range records {
		if r.IndexNames == nil {
			r.IndexNames = []string{}
		}
		out[i] = r
	}
	return out
}

func normalizeRoutineRecords(records []RoutineRecord) []RoutineRecord {
	if len(records) == 0 {
		return records
	}
	out := make([]RoutineRecord, len(records))
	for i, r := range records {
		if r.Settings == nil {
			r.Settings = []string{}
		}
		out[i] = r
	}
	return out
}

func sortRecords[T any](records []T, less func(a, b T) bool) []T {
	if len(records) < 2 {
		return records
	}
	copy := make([]T, 0, len(records))
	copy = append(copy, records...)
	sort.SliceStable(copy, func(i, n int) bool {
		return less(copy[i], copy[n])
	})
	return copy
}
