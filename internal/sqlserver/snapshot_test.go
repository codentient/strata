package sqlserver

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/engine"
)

// fakeLive is a scripted Live seam: each read returns a canned slice (or a
// canned error) and nothing else. It makes a complete snapshot trivial to
// construct without a real database.
type fakeLive struct {
	schemas            []engine.SchemaRecord
	tables             []engine.TableRecord
	columns            []engine.ColumnRecord
	indexes            []engine.IndexRecord
	constraints        []engine.ConstraintRecord
	types              []engine.TypeRecord
	sequences          []engine.SequenceRecord
	synonyms           []engine.SynonymRecord
	views              []engine.ViewRecord
	routines           []engine.RoutineRecord
	triggers           []engine.TriggerRecord
	partitionFunctions []engine.PartitionFunctionRecord
	partitionSchemes   []engine.PartitionSchemeRecord

	// errorKind, when set, makes the read for that kind fail — the named
	// kind must come back in the error.
	errorKind string
	errorMsg  error

	// visibilityIncomplete, when set, makes the visibility attestation report
	// the login's catalog as filtered — the snapshot read must refuse rather
	// than treat the partial view as complete.
	visibilityIncomplete bool
}

func (f *fakeLive) read(kind string) error {
	if f.errorKind == kind {
		return f.errorMsg
	}
	return nil
}

func (f *fakeLive) ReadSchemas(ctx context.Context) ([]engine.SchemaRecord, error) {
	if err := f.read("schemas"); err != nil {
		return nil, err
	}
	return f.schemas, nil
}
func (f *fakeLive) ReadTables(ctx context.Context) ([]engine.TableRecord, error) {
	if err := f.read("tables"); err != nil {
		return nil, err
	}
	return f.tables, nil
}
func (f *fakeLive) ReadColumns(ctx context.Context) ([]engine.ColumnRecord, error) {
	if err := f.read("columns"); err != nil {
		return nil, err
	}
	return f.columns, nil
}
func (f *fakeLive) ReadIndexes(ctx context.Context) ([]engine.IndexRecord, error) {
	if err := f.read("indexes"); err != nil {
		return nil, err
	}
	return f.indexes, nil
}
func (f *fakeLive) ReadConstraints(ctx context.Context) ([]engine.ConstraintRecord, error) {
	if err := f.read("constraints"); err != nil {
		return nil, err
	}
	return f.constraints, nil
}
func (f *fakeLive) ReadTypes(ctx context.Context) ([]engine.TypeRecord, error) {
	if err := f.read("types"); err != nil {
		return nil, err
	}
	return f.types, nil
}
func (f *fakeLive) ReadSequences(ctx context.Context) ([]engine.SequenceRecord, error) {
	if err := f.read("sequences"); err != nil {
		return nil, err
	}
	return f.sequences, nil
}
func (f *fakeLive) ReadSynonyms(ctx context.Context) ([]engine.SynonymRecord, error) {
	if err := f.read("synonyms"); err != nil {
		return nil, err
	}
	return f.synonyms, nil
}
func (f *fakeLive) ReadViews(ctx context.Context) ([]engine.ViewRecord, error) {
	if err := f.read("views"); err != nil {
		return nil, err
	}
	return f.views, nil
}
func (f *fakeLive) ReadRoutines(ctx context.Context) ([]engine.RoutineRecord, error) {
	if err := f.read("routines"); err != nil {
		return nil, err
	}
	return f.routines, nil
}
func (f *fakeLive) ReadTriggers(ctx context.Context) ([]engine.TriggerRecord, error) {
	if err := f.read("triggers"); err != nil {
		return nil, err
	}
	return f.triggers, nil
}
func (f *fakeLive) ReadPartitionFunctions(ctx context.Context) ([]engine.PartitionFunctionRecord, error) {
	if err := f.read("partition functions"); err != nil {
		return nil, err
	}
	return f.partitionFunctions, nil
}
func (f *fakeLive) ReadPartitionSchemes(ctx context.Context) ([]engine.PartitionSchemeRecord, error) {
	if err := f.read("partition schemes"); err != nil {
		return nil, err
	}
	return f.partitionSchemes, nil
}

func (f *fakeLive) ReadMetadataVisibility(ctx context.Context) (bool, error) {
	if err := f.read("metadata visibility"); err != nil {
		return false, err
	}
	return !f.visibilityIncomplete, nil
}

func validFake() *fakeLive {
	return &fakeLive{
		schemas:            []engine.SchemaRecord{{Name: "dbo"}, {Name: "staging"}},
		tables:             []engine.TableRecord{{Schema: "dbo", Name: "users"}, {Schema: "staging", Name: "orgs"}},
		columns:            []engine.ColumnRecord{{Schema: "dbo", Table: "users", Name: "id", Type: "int", Nullable: false}, {Schema: "staging", Table: "orgs", Name: "id", Type: "bigint"}},
		indexes:            []engine.IndexRecord{{Schema: "dbo", Table: "users", Name: "PK_users", Kind: "clustered", Keys: []string{"id"}, IsUnique: true}, {Schema: "staging", Table: "orgs", Name: "PK_orgs", Kind: "clustered", Keys: []string{"id"}}},
		constraints:        []engine.ConstraintRecord{{Schema: "dbo", Table: "users", Name: "PK_users", Kind: "primary key", Columns: []string{"id"}, Enabled: true}, {Schema: "staging", Table: "orgs", Name: "PK_orgs", Kind: "primary key", Columns: []string{"id"}, Enabled: true}},
		types:              []engine.TypeRecord{{Schema: "dbo", Name: "money_usd", Base: "decimal(19,4)"}, {Schema: "staging", Name: "bignum", Base: "bigint"}},
		sequences:          []engine.SequenceRecord{{Schema: "dbo", Name: "seq_users", Start: 1, Increment: 1, Min: 1, Max: 9223372036854775807, DataType: "int"}, {Schema: "staging", Name: "seq_orgs", Start: 100, Increment: 2, Min: 100, Max: 1000, DataType: "int"}},
		synonyms:           []engine.SynonymRecord{{Schema: "dbo", Name: "syn_users", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"}, {Schema: "staging", Name: "syn_orgs", BaseSchema: "dbo", BaseObject: "orgs", TargetForm: "two-part"}},
		views:              []engine.ViewRecord{{Schema: "dbo", Name: "v_users", Body: "SELECT 1"}, {Schema: "staging", Name: "v_orgs", Body: "SELECT 2"}},
		routines:           []engine.RoutineRecord{{Schema: "dbo", Name: "usp_Create", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_Create AS BEGIN END"}, {Schema: "staging", Name: "usp_Staging", Kind: "procedure", Body: "CREATE PROCEDURE staging.usp_Staging AS BEGIN END"}},
		triggers:           []engine.TriggerRecord{{Schema: "dbo", Name: "trg_users", Kind: "dml", Body: "CREATE TRIGGER dbo.trg_users ON dbo.users AFTER INSERT AS BEGIN END"}, {Schema: "staging", Name: "trg_orgs", Kind: "dml", Body: "CREATE TRIGGER staging.trg_orgs ON staging.orgs AFTER INSERT AS BEGIN END"}},
		partitionFunctions: []engine.PartitionFunctionRecord{{Schema: "dbo", Name: "pf_users", Definition: "RANGE LEFT FOR VALUES (5)"}, {Schema: "staging", Name: "pf_orgs", Definition: "RANGE RIGHT FOR VALUES (10)"}},
		partitionSchemes:   []engine.PartitionSchemeRecord{{Schema: "dbo", Name: "ps_users", Definition: "PARTITION pf_users", NextUsedFilegroup: "PRIMARY"}, {Schema: "staging", Name: "ps_orgs", Definition: "PARTITION pf_orgs", NextUsedFilegroup: "STAGING"}},
	}
}

// reversed returns a copy of every slice in backwards order — the same
// content in a different catalog return order, so a hash that ignores
// catalog order cannot verify this.
func reversed(f *fakeLive) *fakeLive {
	copy := *f
	copy.schemas = reverse(f.schemas)
	copy.tables = reverse(f.tables)
	copy.columns = reverse(f.columns)
	copy.indexes = reverse(f.indexes)
	copy.constraints = reverse(f.constraints)
	copy.types = reverse(f.types)
	copy.sequences = reverse(f.sequences)
	copy.synonyms = reverse(f.synonyms)
	copy.views = reverse(f.views)
	copy.routines = reverse(f.routines)
	copy.triggers = reverse(f.triggers)
	copy.partitionFunctions = reverse(f.partitionFunctions)
	copy.partitionSchemes = reverse(f.partitionSchemes)
	return &copy
}

func reverse[T any](records []T) []T {
	out := make([]T, len(records))
	for i, v := range records {
		out[len(records)-1-i] = v
	}
	return out
}

func TestReadSnapshotHappyPath(t *testing.T) {
	snap, err := ReadSnapshot(context.Background(), "localhost", validFake())
	require.NoError(t, err)
	require.NotNil(t, snap)

	// Every kind was read; the snapshot covers the target.
	assert.Equal(t, "localhost", snap.Target)
	assert.Len(t, snap.Schemas, 2)
	assert.Len(t, snap.Tables, 2)
	assert.Len(t, snap.Columns, 2)
	assert.Len(t, snap.Indexes, 2)
	assert.Len(t, snap.Constraints, 2)
	assert.Len(t, snap.Types, 2)
	assert.Len(t, snap.Sequences, 2)
	assert.Len(t, snap.Synonyms, 2)
	assert.Len(t, snap.Views, 2)
	assert.Len(t, snap.Routines, 2)
	assert.Len(t, snap.Triggers, 2)
	assert.Len(t, snap.PartitionFunctions, 2)
	assert.Len(t, snap.PartitionSchemes, 2)

	// The hash covers the fresh snapshot and nothing else.
	assert.Equal(t, engine.ComputeHash(snap), snap.Hash)
	assert.Len(t, snap.Hash, 64)
}

func TestReadSnapshotHashIsDeterministic(t *testing.T) {
	// Identical content, reordered at the catalog level → identical hash.
	f1 := validFake()
	f2 := reversed(validFake())

	s1, err := ReadSnapshot(context.Background(), "localhost", f1)
	require.NoError(t, err)
	s2, err := ReadSnapshot(context.Background(), "localhost", f2)
	require.NoError(t, err)

	assert.Equal(t, s1.Hash, s2.Hash, "identical content must hash identically")
}

func TestReadSnapshotHashChangesWithContent(t *testing.T) {
	s1, err := ReadSnapshot(context.Background(), "localhost", validFake())
	require.NoError(t, err)

	// Mutate one fact and re-read — the hash must change.
	f2 := validFake()
	f2.columns[0] = engine.ColumnRecord{
		Schema: "dbo", Table: "users", Name: "id", Type: "bigint", Nullable: false,
	}
	s2, err := ReadSnapshot(context.Background(), "localhost", f2)
	require.NoError(t, err)
	assert.NotEqual(t, s1.Hash, s2.Hash, "any content change must change the hash")
}

func TestReadSnapshotHashChangesWithTarget(t *testing.T) {
	s1, err := ReadSnapshot(context.Background(), "localhost", validFake())
	require.NoError(t, err)

	f2 := validFake()
	s2, err := ReadSnapshot(context.Background(), "staging", f2)
	require.NoError(t, err)
	assert.NotEqual(t, s1.Hash, s2.Hash, "the target is part of the snapshot hash")
}

func TestReadSnapshotNamesAFailingKind(t *testing.T) {
	f := validFake()
	f.errorKind = "indexes"
	f.errorMsg = fmt.Errorf("permission denied")
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "indexes")
	assert.Contains(t, err.Error(), "permission denied")
}

func TestEngineSnapshotRequiresConnectionString(t *testing.T) {
	// New() — the registration path — wires the live adapter, which reads
	// the connection string lazily. With STRATA_MSSQL_DSN unset, the snapshot
	// fails honestly rather than pretending a read happened.
	t.Setenv("STRATA_MSSQL_DSN", "")
	eng := New()
	snap, err := eng.Snapshot(context.Background(), "localhost")
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "no connection string")
}

func TestEngineSnapshotWithFakeLive(t *testing.T) {
	eng := NewFromLive(validFake())
	snap, err := eng.Snapshot(context.Background(), "localhost")
	require.NoError(t, err)
	assert.Equal(t, "localhost", snap.Target)
	assert.Len(t, snap.Hash, 64)
}

// An all-nil-sections read is a valid-but-empty snapshot, not a failure:
// a fresh or empty database is a legitimate live state.
func TestReadSnapshotNormalizesNilSectionsToEmpty(t *testing.T) {
	f := &fakeLive{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.NoError(t, err)
	require.NotNil(t, snap)
	// The deployed path must hand out non-nil per-section slices — nil is an
	// incomplete/undefined value, not a valid normalized one.
	assert.NotNil(t, snap.Schemas)
	assert.NotNil(t, snap.Tables)
	assert.NotNil(t, snap.Columns)
	assert.NotNil(t, snap.Indexes)
	assert.NotNil(t, snap.Constraints)
	assert.NotNil(t, snap.Types)
	assert.NotNil(t, snap.Sequences)
	assert.NotNil(t, snap.Synonyms)
	assert.NotNil(t, snap.Views)
	assert.NotNil(t, snap.Routines)
	assert.NotNil(t, snap.Triggers)
	assert.NotNil(t, snap.PartitionFunctions)
	assert.NotNil(t, snap.PartitionSchemes)
	assert.Len(t, snap.Schemas, 0)
	assert.Len(t, snap.Tables, 0)
	assert.Len(t, snap.Columns, 0)
	assert.Len(t, snap.Indexes, 0)
	assert.Len(t, snap.Constraints, 0)
	assert.Len(t, snap.Types, 0)
	assert.Len(t, snap.Sequences, 0)
	assert.Len(t, snap.Synonyms, 0)
	assert.Len(t, snap.Views, 0)
	assert.Len(t, snap.Routines, 0)
	assert.Len(t, snap.Triggers, 0)
	assert.Len(t, snap.PartitionFunctions, 0)
	assert.Len(t, snap.PartitionSchemes, 0)
	assert.Len(t, snap.Hash, 64)
}

// TestReadSnapshotNamesEachKindError verifies every kind's read path through
// the reader — each section reads once and each failure names the section.
func TestReadSnapshotNamesEachKindError(t *testing.T) {
	kinds := []struct {
		kind string
		set  func(f *fakeLive)
	}{
		{"schemas", func(f *fakeLive) { f.errorKind = "schemas" }},
		{"tables", func(f *fakeLive) { f.errorKind = "tables" }},
		{"columns", func(f *fakeLive) { f.errorKind = "columns" }},
		{"indexes", func(f *fakeLive) { f.errorKind = "indexes" }},
		{"constraints", func(f *fakeLive) { f.errorKind = "constraints" }},
		{"types", func(f *fakeLive) { f.errorKind = "types" }},
		{"sequences", func(f *fakeLive) { f.errorKind = "sequences" }},
		{"synonyms", func(f *fakeLive) { f.errorKind = "synonyms" }},
		{"views", func(f *fakeLive) { f.errorKind = "views" }},
		{"routines", func(f *fakeLive) { f.errorKind = "routines" }},
		{"triggers", func(f *fakeLive) { f.errorKind = "triggers" }},
		{"partition functions", func(f *fakeLive) { f.errorKind = "partition functions" }},
		{"partition schemes", func(f *fakeLive) { f.errorKind = "partition schemes" }},
	}
	for _, tc := range kinds {
		t.Run(tc.kind, func(t *testing.T) {
			f := validFake()
			tc.set(f)
			f.errorMsg = fmt.Errorf("read failure")
			snap, err := ReadSnapshot(context.Background(), "localhost", f)
			require.Error(t, err)
			assert.Nil(t, snap)
			assert.Contains(t, err.Error(), tc.kind)
		})
	}
}

// blockingLive simulates a live adapter whose read stalls: it blocks until
// its derived context is cancelled, like a well-behaved adapter must.
type blockingLive struct {
	fakeLive
	cancelled chan context.Context
}

func (f *blockingLive) ReadTables(ctx context.Context) ([]engine.TableRecord, error) {
	<-ctx.Done()
	f.cancelled <- ctx
	return nil, ctx.Err()
}

func TestReadSnapshotStalledReadAbortsTheInFlightRead(t *testing.T) {
	f := &blockingLive{fakeLive: *validFake(), cancelled: make(chan context.Context, 1)}

	start := time.Now()
	snap, err := readSnapshot(context.Background(), "localhost", f, 5*time.Millisecond)
	elapsed := time.Since(start)

	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "stalled read")
	assert.Contains(t, err.Error(), "tables")
	assert.Less(t, elapsed, time.Second, "the bound must fire, not the sentinel default")
	// The whole point of the bound: the in-flight read was aborted.
	assert.NotNil(t, <-f.cancelled, "the stalled read must have been cancelled")
}

func TestReadSnapshotBoundIsWholeSnapshotNotPerRead(t *testing.T) {
	// Two slow reads, each just under the bound — the whole-snapshot bound
	// still fires.
	f := &slowFake{fakeLive: *validFake(), delay: 10 * time.Millisecond}
	snap, err := readSnapshot(context.Background(), "localhost", f, 15*time.Millisecond)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "stalled read")
}

// slowFake returns its slices only after a delay, so reads consume the bound
// across the thirteen sections.
type slowFake struct {
	fakeLive
	delay time.Duration
}

func (f *slowFake) delayRead() {
	time.Sleep(f.delay)
}

func (f *slowFake) ReadSchemas(ctx context.Context) ([]engine.SchemaRecord, error) {
	f.delayRead()
	return f.fakeLive.ReadSchemas(ctx)
}
func (f *slowFake) ReadTables(ctx context.Context) ([]engine.TableRecord, error) {
	f.delayRead()
	return f.fakeLive.ReadTables(ctx)
}

func TestReadSnapshotCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	snap, err := readSnapshot(ctx, "localhost", validFake(), time.Minute)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "cancelled")
}

func TestReadSnapshotUnreachableDatabase(t *testing.T) {
	f := validFake()
	f.errorKind = "tables"
	f.errorMsg = fmt.Errorf("dial tcp 127.0.0.1:1433: connection refused")
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "tables")
	assert.Contains(t, err.Error(), "connection refused")
}

func TestReadSnapshotTemporalTableMissingHistoryTableIsIncomplete(t *testing.T) {
	f := validFake()
	f.tables = []engine.TableRecord{{Schema: "dbo", Name: "users", Temporal: true}}
	f.columns = []engine.ColumnRecord{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "dbo.users")
	assert.Contains(t, err.Error(), "history table")
}

func TestReadSnapshotPartitionedTableMissingSchemeIsIncomplete(t *testing.T) {
	f := validFake()
	f.tables = []engine.TableRecord{{Schema: "dbo", Name: "users", Partitioned: true, PartitionFunction: "pf_users"}}
	f.columns = []engine.ColumnRecord{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "dbo.users")
	assert.Contains(t, err.Error(), "partition scheme")
}

func TestReadSnapshotPartitionedTableMissingFunctionIsIncomplete(t *testing.T) {
	f := validFake()
	f.tables = []engine.TableRecord{{Schema: "dbo", Name: "users", Partitioned: true, PartitionScheme: "ps_users"}}
	f.columns = []engine.ColumnRecord{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "dbo.users")
	assert.Contains(t, err.Error(), "partition function")
}

func TestReadSnapshotIsFreshOnEveryCall(t *testing.T) {
	f := validFake()
	first, err := ReadSnapshot(context.Background(), "localhost", f)
	require.NoError(t, err)
	require.NotNil(t, first)

	// A live database that drifts produces a different snapshot on the next
	// call — the read is never served from a cache.
	f.schemas = []engine.SchemaRecord{{Name: "dbo"}, {Name: "staging"}, {Name: "new_schema"}}
	second, err := ReadSnapshot(context.Background(), "localhost", f)
	require.NoError(t, err)
	require.NotNil(t, second)
	assert.Equal(t, 3, len(second.Schemas))
	assert.NotEqual(t, first.Hash, second.Hash)
}

// A mid-flight cancellation: the adapter cancels the parent context while a
// read is in flight and the read itself succeeds — the plan must report
// the cancellation, not a phantom snapshot.
type parentCancelMidRead struct {
	fakeLive
	cancel context.CancelFunc
}

func (f *parentCancelMidRead) ReadPartitionSchemes(ctx context.Context) ([]engine.PartitionSchemeRecord, error) {
	f.cancel()
	return f.fakeLive.ReadPartitionSchemes(ctx)
}

func TestReadSnapshotParentCancelledMidRead(t *testing.T) {
	parentCtx, cancel := context.WithCancel(context.Background())
	f := &parentCancelMidRead{fakeLive: *validFake(), cancel: cancel}
	snap, err := readSnapshot(parentCtx, "localhost", f, time.Minute)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "cancelled")
}

func TestReadSnapshotAdapterDeadlineExceededIsStalled(t *testing.T) {
	f := validFake()
	f.errorKind = "types"
	f.errorMsg = context.DeadlineExceeded
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "stalled read")
	assert.Contains(t, err.Error(), "types")
}

func TestReadSnapshotAdapterCanceledIsCancelled(t *testing.T) {
	f := validFake()
	f.errorKind = "types"
	f.errorMsg = context.Canceled
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "cancelled")
	assert.Contains(t, err.Error(), "types")
}

func TestReadSnapshotMetadataVisibilityNotAttestedIsRejected(t *testing.T) {
	// A login whose catalog is filtered — no VIEW DEFINITION, not db_owner, not
	// sysadmin — must be refused rather than handed a snapshot built from a
	// partial view that can masquerade as an empty database.
	f := validFake()
	f.visibilityIncomplete = true
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "metadata visibility")
	assert.Contains(t, err.Error(), "VIEW DEFINITION")
}

func TestReadSnapshotMetadataVisibilityReadErrorIsNamed(t *testing.T) {
	// A failure of the attestation itself is a named error, never a silent pass.
	f := validFake()
	f.errorKind = "metadata visibility"
	f.errorMsg = fmt.Errorf("connection reset during handshake")
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "metadata visibility")
}

func TestReadSnapshotCompletenessUnverifiableTypeBase(t *testing.T) {
	// A type whose underlying base cannot be read is an unverifiable kind: the
	// snapshot refuses by name rather than silently skipping it.
	f := validFake()
	f.types = []engine.TypeRecord{{Schema: "dbo", Name: "clr_type", Base: ""}}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "dbo.clr_type")
	assert.Contains(t, err.Error(), "base type not readable")
}

// slowVisibilityLive outlasts the snapshot bound during the visibility
// attestation — a pathologically slow adapter that ignores the context, so the
// gate's bound, not the adapter, ends the read.
type slowVisibilityLive struct {
	fakeLive
}

func (f *slowVisibilityLive) ReadMetadataVisibility(ctx context.Context) (bool, error) {
	time.Sleep(50 * time.Millisecond)
	return true, nil
}

func TestReadSnapshotVisibilityBoundIsStalled(t *testing.T) {
	f := &slowVisibilityLive{fakeLive: *validFake()}
	snap, err := readSnapshot(context.Background(), "localhost", f, 5*time.Millisecond)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "stalled read")
	assert.Contains(t, err.Error(), "metadata visibility")
}

func TestReadMetadataVisibilityOpenErrorIsNamed(t *testing.T) {
	// An empty connection string fails closed at the gate with a named error,
	// never a silent "no visibility" attestation.
	t.Setenv("STRATA_MSSQL_DSN", "")
	_, err := (&liveSQL{}).ReadMetadataVisibility(context.Background())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no connection string")
}

func TestReadSnapshotTemporalTableUnresolvableHistoryTableIsIncomplete(t *testing.T) {
	f := validFake()
	f.tables = []engine.TableRecord{
		{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "users_Hist"},
		// the history table row is missing — catalog visibility for it failed
	}
	f.columns = []engine.ColumnRecord{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "users_Hist")
	assert.Contains(t, err.Error(), "not found in the snapshot")
}

func TestReadSnapshotPartitionedTableUnresolvableSchemeIsIncomplete(t *testing.T) {
	f := validFake()
	f.tables = []engine.TableRecord{
		{Schema: "dbo", Name: "users", Partitioned: true, PartitionScheme: "ps_missing", PartitionFunction: "pf_users"},
	}
	f.columns = []engine.ColumnRecord{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "ps_missing")
	assert.Contains(t, err.Error(), "not found in the snapshot")
}

func TestReadSnapshotPartitionedTableUnresolvableFunctionIsIncomplete(t *testing.T) {
	f := validFake()
	f.tables = []engine.TableRecord{
		{Schema: "dbo", Name: "users", Partitioned: true, PartitionScheme: "ps_users", PartitionFunction: "pf_missing"},
	}
	f.columns = []engine.ColumnRecord{}
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.Error(t, err)
	assert.Nil(t, snap)
	assert.Contains(t, err.Error(), "pf_missing")
	assert.Contains(t, err.Error(), "not found in the snapshot")
}

func TestReadSnapshotPassesResolvableTables(t *testing.T) {
	// Temporal and partitioned tables whose named objects resolve in the
	// snapshot — with a case-variant name — pass the completeness gate.
	f := validFake()
	f.tables = []engine.TableRecord{
		{Schema: "dbo", Name: "users", Temporal: true, TemporalHistoryTable: "USERS_HIST"},
		{Schema: "dbo", Name: "users_Hist"},
		{Schema: "staging", Name: "orgs", Partitioned: true, PartitionScheme: "PS_ORGS", PartitionFunction: "PF_ORGS"},
	}
	// validFake's partition sections carry the staging rows in lowercase —
	// the case-variant names must resolve.
	snap, err := ReadSnapshot(context.Background(), "localhost", f)
	require.NoError(t, err)
	require.NotNil(t, snap)
	// the stored hash equals a recomputation over this snapshot's content
	assert.Equal(t, engine.ComputeHash(snap), snap.Hash)
}
