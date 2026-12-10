package engine

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
)

// A hand-built snapshot: content that would change the hash on any field
// edit, used to prove the hash covers the fresh content.
func sampleSnapshot() *Snapshot {
	return &Snapshot{
		Target:  "localhost",
		Schemas: []SchemaRecord{{Name: "dbo"}, {Name: "staging"}},
		Tables: []TableRecord{
			{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "users_h", Partitioned: true, PartitionFunction: "pf", PartitionScheme: "ps"},
			{Schema: "dbo", Name: "orgs", Temporal: false},
			{Schema: "staging", Name: "users", Temporal: false},
		},
		Columns: []ColumnRecord{
			{Schema: "dbo", Table: "users", Name: "id", Type: "int", Collation: "Latin1", Nullable: false, IsIdentity: true, IdentitySeed: 1, IdentityIncrement: 1, Temporal: true},
			{Schema: "dbo", Table: "users", Name: "name", Type: "nvarchar(50)", Nullable: true},
			{Schema: "dbo", Table: "orgs", Name: "id", Type: "int"},
			{Schema: "staging", Table: "users", Name: "id", Type: "bigint"},
		},
		Indexes: []IndexRecord{
			{Schema: "dbo", Table: "users", Name: "PK_users", Kind: "clustered", Keys: []string{"id"}, KeyDirections: []string{"asc"}, Included: []string{"name"}, IsUnique: true},
			{Schema: "dbo", Table: "users", Name: "IX_users_name", Kind: "nonclustered", Keys: []string{"name"}, KeyDirections: []string{"desc"}, Included: []string{"id"}},
			{Schema: "dbo", Table: "orgs", Name: "PK_orgs", Kind: "clustered", Keys: []string{"id"}},
			{Schema: "staging", Table: "users", Name: "PK_users", Kind: "clustered", Keys: []string{"id"}},
		},
		Constraints: []ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "PK_users", Kind: "primary key", Enabled: true, DeleteAction: "no action", UpdateAction: "no action", Columns: []string{"id"}},
			{Schema: "dbo", Table: "users", Name: "FK_users_orgs", Kind: "foreign key", Enabled: true, Untrusted: false, DeleteAction: "cascade", ReferencedSchema: "dbo", ReferencedTable: "orgs", ReferencedColumns: []string{"id"}, Columns: []string{"org_id"}},
			{Schema: "staging", Table: "users", Name: "PK_users", Kind: "primary key", Enabled: false, Untrusted: true, Columns: []string{"id"}},
		},
		Types: []TypeRecord{
			{Schema: "dbo", Name: "money_usd", Base: "decimal(19,4)", MaxLength: 9, Precision: 19, Scale: 4, Nullable: false},
			{Schema: "dbo", Name: "email", Base: "varchar(320)", MaxLength: 320, Nullable: true},
			{Schema: "staging", Name: "money_usd", Base: "decimal(19,4)", MaxLength: 9, Precision: 19, Scale: 4, Nullable: false},
			{Schema: "staging", Name: "bignum", Base: "bigint", MaxLength: 8, Precision: 19, Nullable: true},
		},
		Sequences: []SequenceRecord{
			{Schema: "dbo", Name: "seq_users", Start: 1, Increment: 1, Min: 1, Max: 10, Cycle: true, OwnerSchema: "dbo", DataType: "int"},
			{Schema: "dbo", Name: "seq_orgs", Start: 100, Increment: 2, Min: 100, Max: 1000, Cycle: false, OwnerSchema: "dbo", DataType: "int"},
			{Schema: "staging", Name: "seq_users", Start: 1, Increment: 3, Min: 1, Max: 100, Cycle: true, OwnerSchema: "staging", DataType: "int"},
		},
		Synonyms: []SynonymRecord{
			{Schema: "dbo", Name: "syn_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
			{Schema: "dbo", Name: "syn_orgs", BaseSchema: "dbo", BaseObject: "orgs", TargetForm: "three-part"},
			{Schema: "staging", Name: "syn_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
		},
		Views: []ViewRecord{
			{Schema: "dbo", Name: "v_users", Body: "SELECT 1", IndexNames: []string{"idx_v_users"}},
			{Schema: "staging", Name: "v_orgs", Body: "SELECT 2"},
		},
		Routines: []RoutineRecord{
			{Schema: "dbo", Name: "usp_Create", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_Create AS BEGIN END", Settings: []string{"ANSI_NULLS=ON"}},
			{Schema: "dbo", Name: "fn_Users", Kind: "function", Body: "CREATE FUNCTION dbo.fn_Users() RETURNS TABLE AS RETURN 1"},
			{Schema: "staging", Name: "usp_Staging", Kind: "procedure", Body: "CREATE PROCEDURE staging.usp_Staging AS BEGIN END"},
		},
		Triggers: []TriggerRecord{
			{Schema: "dbo", Name: "trg_users", Kind: "dml", ParentSchema: "dbo", ParentTable: "users", Body: "CREATE TRIGGER dbo.trg_users ON dbo.users AFTER INSERT AS BEGIN END"},
			{Schema: "", Name: "trg_ddl", Kind: "ddl", Body: "CREATE TRIGGER trg_ddl ON DATABASE FOR DDL_TABLE_EVENTS AS BEGIN END"},
			{Schema: "staging", Name: "trg_users", Kind: "dml", ParentSchema: "staging", ParentTable: "users", Body: "CREATE TRIGGER staging.trg_users ON staging.users AFTER INSERT AS BEGIN END"},
		},
		PartitionFunctions: []PartitionFunctionRecord{
			{Schema: "dbo", Name: "pf_users", Definition: "RANGE LEFT FOR VALUES (5)"},
			{Schema: "staging", Name: "pf_orgs", Definition: "RANGE RIGHT FOR VALUES (10)"},
		},
		PartitionSchemes: []PartitionSchemeRecord{
			{Schema: "dbo", Name: "ps_users", Definition: "PARTITION pf_users", NextUsedFilegroup: "PRIMARY"},
			{Schema: "staging", Name: "ps_orgs", Definition: "PARTITION pf_orgs", NextUsedFilegroup: "STAGING"},
		},
	}
}

func TestComputeHashCoversContent(t *testing.T) {
	base := ComputeHash(sampleSnapshot())
	assert.Len(t, base, 64)

	tampered := sampleSnapshot()
	tampered.Tables[0].Temporal = false
	assert.NotEqual(t, base, ComputeHash(tampered), "flipping one fact must change the hash")

	tampered = sampleSnapshot()
	tampered.Tables[0].Partitioned = false
	assert.NotEqual(t, base, ComputeHash(tampered))

	tampered = sampleSnapshot()
	tampered.Columns[0].Nullable = true
	assert.NotEqual(t, base, ComputeHash(tampered))
}

func TestComputeHashIsSensitiveAcrossFieldKinds(t *testing.T) {
	base := ComputeHash(sampleSnapshot())

	// A string-coded fact.
	tampered := sampleSnapshot()
	tampered.Tables[0].PartitionFunction = "different"
	assert.NotEqual(t, base, ComputeHash(tampered), "string field must be covered")

	// An int fact.
	tampered = sampleSnapshot()
	tampered.Sequences[0].Start = 99
	assert.NotEqual(t, base, ComputeHash(tampered), "int field must be covered")

	// A []string fact.
	tampered = sampleSnapshot()
	tampered.Indexes[0].Keys = []string{"id", "name"}
	assert.NotEqual(t, base, ComputeHash(tampered), "slice field must be covered")

	// A schema/name pair.
	tampered = sampleSnapshot()
	tampered.Tables[0].Schema = "dbo_other"
	assert.NotEqual(t, base, ComputeHash(tampered), "schema pair must be covered")

	// An empty-string vs non-empty fact.
	tampered = sampleSnapshot()
	tampered.Schemas = nil
	assert.NotEqual(t, base, ComputeHash(tampered), "section loss must be covered")

	// The fidelity facts the schema-fidelity change added: a filtered
	// index's predicate and key directions, a sequence's issued allocation
	// state, and a routine's captured settings and signature.
	tampered = sampleSnapshot()
	tampered.Indexes[1].FilterExpression = "[active] = 1"
	assert.NotEqual(t, base, ComputeHash(tampered), "index filter fact must be covered")

	tampered = sampleSnapshot()
	tampered.Indexes[1].KeyDirections = []string{"asc"}
	assert.NotEqual(t, base, ComputeHash(tampered), "index key directions must be covered")

	tampered = sampleSnapshot()
	issued := int64(7)
	tampered.Sequences[0].CurrentValue = &issued
	assert.NotEqual(t, base, ComputeHash(tampered), "sequence allocation state must be covered")

	tampered = sampleSnapshot()
	tampered.Routines[0].Settings = []string{"ANSI_NULLS=OFF"}
	assert.NotEqual(t, base, ComputeHash(tampered), "routine settings must be covered")

	tampered = sampleSnapshot()
	tampered.Routines[0].Signed = true
	assert.NotEqual(t, base, ComputeHash(tampered), "routine signature must be covered")
}

// TestComputeHashCoversTypeAliasFacts pins that an alias definition's
// facts — the underlying base and its size, precision, scale, and
// nullability — are part of the canonical snapshot hash.
func TestComputeHashCoversTypeAliasFacts(t *testing.T) {
	base := ComputeHash(sampleSnapshot())

	tampered := sampleSnapshot()
	tampered.Types[0].Base = "varchar(50)"
	assert.NotEqual(t, base, ComputeHash(tampered), "the underlying base must be covered")

	tampered = sampleSnapshot()
	tampered.Types[0].MaxLength = 10
	assert.NotEqual(t, base, ComputeHash(tampered), "size must be covered")

	tampered = sampleSnapshot()
	tampered.Types[0].Precision = 18
	assert.NotEqual(t, base, ComputeHash(tampered), "precision must be covered")

	tampered = sampleSnapshot()
	tampered.Types[0].Scale = 3
	assert.NotEqual(t, base, ComputeHash(tampered), "scale must be covered")

	tampered = sampleSnapshot()
	tampered.Types[0].Nullable = true
	assert.NotEqual(t, base, ComputeHash(tampered), "nullability must be covered")

	tampered = sampleSnapshot()
	tampered.Types[2].Schema = "dbo"
	tampered.Types[2].Name = "swap"
	assert.NotEqual(t, base, ComputeHash(tampered), "an alias record's identity must be covered")
}

// TestComputeHashCoversTriggerParent pins that a DML trigger's
// catalog-attested parent identity is part of the canonical snapshot hash:
// a same-name, same-kind, same-body trigger with a different parent — or
// with no parent at all — hashes differently.
func TestComputeHashCoversTriggerParent(t *testing.T) {
	base := ComputeHash(sampleSnapshot())

	tampered := sampleSnapshot()
	tampered.Triggers[0].ParentTable = "orgs"
	assert.NotEqual(t, base, ComputeHash(tampered), "the parent table must be covered")

	tampered = sampleSnapshot()
	tampered.Triggers[0].ParentSchema = "staging"
	assert.NotEqual(t, base, ComputeHash(tampered), "the parent schema must be covered")

	tampered = sampleSnapshot()
	tampered.Triggers[0].ParentTable = ""
	tampered.Triggers[0].ParentSchema = ""
	assert.NotEqual(t, base, ComputeHash(tampered), "an unattested parent must not hash as the attested one")
}

func TestComputeHashCoversTheTarget(t *testing.T) {
	base := ComputeHash(sampleSnapshot())
	differentTarget := sampleSnapshot()
	differentTarget.Target = "staging"
	assert.NotEqual(t, base, ComputeHash(differentTarget))
}

func TestComputeHashIsOrderIndependent(t *testing.T) {
	// Same content, different catalog return order → same hash.
	base := sampleSnapshot()

	// Reverse every section's record order — the content is identical,
	// only the order differs.
	altered := sampleSnapshot()
	altered.Schemas = reverse(altered.Schemas)
	altered.Tables = reverse(altered.Tables)
	altered.Columns = reverse(altered.Columns)
	altered.Indexes = reverse(altered.Indexes)
	altered.Constraints = reverse(altered.Constraints)
	altered.Types = reverse(altered.Types)
	altered.Sequences = reverse(altered.Sequences)
	altered.Synonyms = reverse(altered.Synonyms)
	altered.Views = reverse(altered.Views)
	altered.Routines = reverse(altered.Routines)
	altered.Triggers = reverse(altered.Triggers)
	altered.PartitionFunctions = reverse(altered.PartitionFunctions)
	altered.PartitionSchemes = reverse(altered.PartitionSchemes)
	assert.Equal(t, ComputeHash(base), ComputeHash(altered))
}

func reverse[T any](records []T) []T {
	out := make([]T, len(records))
	for i, v := range records {
		out[len(records)-1-i] = v
	}
	return out
}

func TestComputeHashEmptySnapshot(t *testing.T) {
	// A nil snapshot has no content to certify — no hash.
	assert.Equal(t, "", ComputeHash(nil))
	// An empty snapshot hashes deterministically: two all-empty snapshots
	// hash identically, and the target contributes to the hash.
	a := ComputeHash(&Snapshot{})
	b := ComputeHash(&Snapshot{})
	assert.Equal(t, a, b)
	assert.NotEmpty(t, a)
	assert.NotEmpty(t, ComputeHash(&Snapshot{Target: "localhost"}))
}

func TestComputeHashExcludesTheHashItself(t *testing.T) {
	// The stored Hash must never contaminate the content it certifies:
	// clearing it must not change the hash.
	snap := sampleSnapshot()
	snap.Hash = "stale-hash-that-must-not-leak"
	assert.Equal(t, ComputeHash(snap), ComputeHash(sampleSnapshot()))
}

// TestComputeHashNormalizesNilSections pins the nil-vs-empty contract: a
// caller constructing a snapshot with nil sections must hash identically to
// one with empty slices — the same content is the same snapshot.
func TestComputeHashNormalizesNilSections(t *testing.T) {
	allEmpty := &Snapshot{
		Target:  "localhost",
		Schemas: []SchemaRecord{}, Tables: []TableRecord{}, Columns: []ColumnRecord{},
		Indexes: []IndexRecord{}, Constraints: []ConstraintRecord{}, Types: []TypeRecord{},
		Sequences: []SequenceRecord{}, Synonyms: []SynonymRecord{}, Views: []ViewRecord{},
		Routines: []RoutineRecord{}, Triggers: []TriggerRecord{},
		PartitionFunctions: []PartitionFunctionRecord{}, PartitionSchemes: []PartitionSchemeRecord{},
	}
	allNil := &Snapshot{Target: "localhost"}
	assert.Equal(t, ComputeHash(allEmpty), ComputeHash(allNil), "nil and empty sections describe the same content")
	assert.NotEqual(t, ComputeHash(allNil), ComputeHash(sampleSnapshot()))
}

// TestComputeHashNormalizesNestedSlices pins nested-slice normalization:
// an index with nil Keys vs an index with empty Keys describes the same
// content, and must hash identically.
func TestComputeHashNormalizesNestedSlices(t *testing.T) {
	withAllEmpty := sampleSnapshot()
	for i := range withAllEmpty.Indexes {
		withAllEmpty.Indexes[i].Keys = []string{}
		withAllEmpty.Indexes[i].KeyDirections = []string{}
		withAllEmpty.Indexes[i].Included = []string{}
	}
	for i := range withAllEmpty.Constraints {
		withAllEmpty.Constraints[i].Columns = []string{}
		withAllEmpty.Constraints[i].ReferencedColumns = []string{}
	}
	for i := range withAllEmpty.Views {
		withAllEmpty.Views[i].IndexNames = []string{}
	}
	for i := range withAllEmpty.Routines {
		withAllEmpty.Routines[i].Settings = []string{}
	}

	withAllNil := sampleSnapshot()
	for i := range withAllNil.Indexes {
		withAllNil.Indexes[i].Keys = nil
		withAllNil.Indexes[i].KeyDirections = nil
		withAllNil.Indexes[i].Included = nil
	}
	for i := range withAllNil.Constraints {
		withAllNil.Constraints[i].Columns = nil
		withAllNil.Constraints[i].ReferencedColumns = nil
	}
	for i := range withAllNil.Views {
		withAllNil.Views[i].IndexNames = nil
	}
	for i := range withAllNil.Routines {
		withAllNil.Routines[i].Settings = nil
	}

	assert.Equal(t, ComputeHash(withAllEmpty), ComputeHash(withAllNil),
		"nested nil vs empty slices describe the same content")
}

func TestComputeHashDoesNotMutateTheSnapshot(t *testing.T) {
	// Set nested slices to nil: the hash call must not write back into the
	// caller's records (the shallow copy shares the backing arrays).
	snap := sampleSnapshot()
	snap.Indexes[0].Keys = nil
	snap.Indexes[0].KeyDirections = nil
	snap.Indexes[0].Included = nil
	snap.Routines[0].Settings = nil
	snap.Constraints[0].Columns = nil
	snap.Constraints[0].ReferencedColumns = nil
	snap.Views[0].IndexNames = nil

	before, _ := json.Marshal(snap)
	_ = ComputeHash(snap)
	after, _ := json.Marshal(snap)

	assert.Nil(t, snap.Indexes[0].Keys, "the caller's snapshot must not be mutated")
	assert.Nil(t, snap.Indexes[0].KeyDirections)
	assert.Nil(t, snap.Indexes[0].Included)
	assert.Nil(t, snap.Routines[0].Settings)
	assert.Nil(t, snap.Constraints[0].Columns)
	assert.Nil(t, snap.Constraints[0].ReferencedColumns)
	assert.Nil(t, snap.Views[0].IndexNames)
	// The whole snapshot must be byte-identical afterwards: content order,
	// nested slices, section arrays, and Hash all preserved.
	assert.JSONEq(t, string(before), string(after), "the caller's snapshot must be byte-identical after hashing")
}
