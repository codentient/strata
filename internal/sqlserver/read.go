// SQL Server metadata reads. Every section is read once over the Live seam,
// assembled into a Snapshot, then hashed over the canonical content.
// ReadSnapshot is the single entry point for the engine's metadata read.
//
// The Live seam is the only unit the engine depends on. The real adapter
// (go-mssqldb) lands behind it once a live instance is wired in; tests
// inject a scripted fake. Nothing in this file touches the network.
package sqlserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"strata/internal/engine"
)

// DefaultReadBound bounds the whole snapshot read (all thirteen sections).
// A fresh read past this bound — or a cancellation — fails the plan with a
// named diagnostic; no partial snapshot is returned. The adapter must stop
// promptly on the derived context being cancelled (locks released, the
// connection closed).
const DefaultReadBound = 30 * time.Second

// Live is the read seam: per-kind catalog reads. The real adapter issues
// read-only SQL Server catalog queries; tests inject a scripted fake.
//
// Contract: every section returns a slice. Zero records is legitimately
// represented by a nil or an empty slice — both are treated as an empty
// section. The distinguishing failure is the error return, which names the
// object it could not read (the section is named by the caller).
type Live interface {
	ReadSchemas(ctx context.Context) ([]engine.SchemaRecord, error)
	ReadTables(ctx context.Context) ([]engine.TableRecord, error)
	ReadColumns(ctx context.Context) ([]engine.ColumnRecord, error)
	ReadIndexes(ctx context.Context) ([]engine.IndexRecord, error)
	ReadConstraints(ctx context.Context) ([]engine.ConstraintRecord, error)
	ReadTypes(ctx context.Context) ([]engine.TypeRecord, error)
	ReadSequences(ctx context.Context) ([]engine.SequenceRecord, error)
	ReadSynonyms(ctx context.Context) ([]engine.SynonymRecord, error)
	ReadViews(ctx context.Context) ([]engine.ViewRecord, error)
	ReadRoutines(ctx context.Context) ([]engine.RoutineRecord, error)
	ReadTriggers(ctx context.Context) ([]engine.TriggerRecord, error)
	ReadPartitionFunctions(ctx context.Context) ([]engine.PartitionFunctionRecord, error)
	ReadPartitionSchemes(ctx context.Context) ([]engine.PartitionSchemeRecord, error)
	// ReadMetadataVisibility attests complete catalog visibility for the login.
	// It is a gate, not a section: it returns a bool rather than records, and a
	// false result means the catalog may be filtered and must not be trusted.
	ReadMetadataVisibility(ctx context.Context) (bool, error)
}

// ReadSnapshot reads a fresh, complete, read-only snapshot of the live
// database, bounded by DefaultReadBound. Every kind is read exactly once; a
// per-kind failure names the section and is returned, leaving no snapshot to
// half-apply. A section that reads nil is treated as an empty section. The
// hash is computed over the canonical content of the completed snapshot and
// covers exactly that fresh content.
func ReadSnapshot(ctx context.Context, target string, live Live) (*engine.Snapshot, error) {
	return readSnapshot(ctx, target, live, DefaultReadBound)
}

func readSnapshot(ctx context.Context, target string, live Live, bound time.Duration) (*engine.Snapshot, error) {
	// One bound for the whole snapshot: the derivation is the abort signal
	// every well-behaved adapter honors when the bound is exceeded or the
	// parent is cancelled.
	tctx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()

	snap := &engine.Snapshot{Target: target}

	// Visibility attestation: gate every section read. A login whose metadata
	// visibility is filtered — no database-level VIEW DEFINITION, not db_owner,
	// not sysadmin, or an applicable object- or schema-level VIEW DEFINITION
	// DENY — sees a partial catalog that can masquerade as an empty or complete
	// database. Refuse before reading any section rather than report a filtered
	// view as whole.
	complete, visErr := readMetadataVisibilityBounded(tctx, live)
	if visErr != nil {
		return nil, visErr
	}
	if !complete {
		return nil, fmt.Errorf("metadata visibility: cannot establish that all supported objects are visible for %s — the catalog may be filtered: the login lacks database-level VIEW DEFINITION (and is not db_owner or sysadmin), or an object- or schema-level VIEW DEFINITION DENY applies to it directly, through a role, or through PUBLIC — for a Windows-authenticated login any such DENY in the database applies, because group denials arrive through the connection token; grant VIEW DEFINITION and remove every applicable DENY so all objects are visible", target)
	}

	if err := readKind("schemas", tctx, live.ReadSchemas, func(v []engine.SchemaRecord) { snap.Schemas = v }); err != nil {
		return nil, err
	}
	if err := readKind("tables", tctx, live.ReadTables, func(v []engine.TableRecord) { snap.Tables = v }); err != nil {
		return nil, err
	}
	if err := readKind("columns", tctx, live.ReadColumns, func(v []engine.ColumnRecord) { snap.Columns = v }); err != nil {
		return nil, err
	}
	if err := readKind("indexes", tctx, live.ReadIndexes, func(v []engine.IndexRecord) { snap.Indexes = v }); err != nil {
		return nil, err
	}
	if err := readKind("constraints", tctx, live.ReadConstraints, func(v []engine.ConstraintRecord) { snap.Constraints = v }); err != nil {
		return nil, err
	}
	if err := readKind("types", tctx, live.ReadTypes, func(v []engine.TypeRecord) { snap.Types = v }); err != nil {
		return nil, err
	}
	if err := readKind("sequences", tctx, live.ReadSequences, func(v []engine.SequenceRecord) { snap.Sequences = v }); err != nil {
		return nil, err
	}
	if err := readKind("synonyms", tctx, live.ReadSynonyms, func(v []engine.SynonymRecord) { snap.Synonyms = v }); err != nil {
		return nil, err
	}
	if err := readKind("views", tctx, live.ReadViews, func(v []engine.ViewRecord) { snap.Views = v }); err != nil {
		return nil, err
	}
	if err := readKind("routines", tctx, live.ReadRoutines, func(v []engine.RoutineRecord) { snap.Routines = v }); err != nil {
		return nil, err
	}
	if err := readKind("triggers", tctx, live.ReadTriggers, func(v []engine.TriggerRecord) { snap.Triggers = v }); err != nil {
		return nil, err
	}
	if err := readKind("partition functions", tctx, live.ReadPartitionFunctions, func(v []engine.PartitionFunctionRecord) { snap.PartitionFunctions = v }); err != nil {
		return nil, err
	}
	if err := readKind("partition schemes", tctx, live.ReadPartitionSchemes, func(v []engine.PartitionSchemeRecord) { snap.PartitionSchemes = v }); err != nil {
		return nil, err
	}

	// Normalize: nil sections are empty, not an error. A fresh or empty
	// database is a valid live state and must not fail.
	if snap.Schemas == nil {
		snap.Schemas = []engine.SchemaRecord{}
	}
	if snap.Tables == nil {
		snap.Tables = []engine.TableRecord{}
	}
	if snap.Columns == nil {
		snap.Columns = []engine.ColumnRecord{}
	}
	if snap.Indexes == nil {
		snap.Indexes = []engine.IndexRecord{}
	}
	if snap.Constraints == nil {
		snap.Constraints = []engine.ConstraintRecord{}
	}
	if snap.Types == nil {
		snap.Types = []engine.TypeRecord{}
	}
	if snap.Sequences == nil {
		snap.Sequences = []engine.SequenceRecord{}
	}
	if snap.Synonyms == nil {
		snap.Synonyms = []engine.SynonymRecord{}
	}
	if snap.Views == nil {
		snap.Views = []engine.ViewRecord{}
	}
	if snap.Routines == nil {
		snap.Routines = []engine.RoutineRecord{}
	}
	if snap.Triggers == nil {
		snap.Triggers = []engine.TriggerRecord{}
	}
	if snap.PartitionFunctions == nil {
		snap.PartitionFunctions = []engine.PartitionFunctionRecord{}
	}
	if snap.PartitionSchemes == nil {
		snap.PartitionSchemes = []engine.PartitionSchemeRecord{}
	}

	// The whole snapshot is bounded: a cancellation or an elapsed bound
	// fails the plan rather than handing back an over-bound snapshot.
	if err := tctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			return nil, fmt.Errorf("cancelled: %w", err)
		}
		return nil, fmt.Errorf("stalled read: exceeded bound (%s)", bound)
	}

	// Completeness: a supported object whose facts are missing makes the
	// snapshot untrustworthy — fail naming the object rather than plan a
	// silent gap.
	if err := checkCompleteness(snap); err != nil {
		return nil, err
	}

	snap.Hash = engine.ComputeHash(snap)
	return snap, nil
}

// checkCompleteness verifies the snapshot carries every fact the planner
// needs to see the supported objects — a supported table whose named object
// does not resolve to a row in the snapshot is incomplete metadata and fails
// the plan with a named diagnostic, never silently plans with a half-visible
// object.
//
// Resolution is case-insensitive throughout, matching SQL Server's default
// identifier collation. The history table additionally resolves only within
// the parent table's schema (SQL Server creates it there). Partition
// functions and schemes resolve by bare name — they live at database scope,
// name-unique within the database, so the parent table's schema carries no
// scoping information; a half-built snapshot with two same-named schemes or
// functions in different schemas would match the wrong row and is a known
// risk, not a silently handled case.
func checkCompleteness(snap *engine.Snapshot) error {
	// Temporal history tables are always created in the parent table's
	// schema — resolve against that schema only, never a same-named table in
	// another schema.
	historyTableNames := map[string]bool{} // parentSchema.lower(historyName)
	for _, t := range snap.Tables {
		historyTableNames[strings.ToLower(t.Schema)+"."+strings.ToLower(t.Name)] = true
	}
	functionNames := map[string]bool{}
	for _, pf := range snap.PartitionFunctions {
		functionNames[strings.ToLower(pf.Name)] = true
	}
	schemeNames := map[string]bool{}
	for _, ps := range snap.PartitionSchemes {
		schemeNames[strings.ToLower(ps.Name)] = true
	}

	// A type whose underlying base cannot be read is an unverifiable kind: the
	// snapshot cannot attest what the type is, so it is neither safely
	// comparable nor verifiably outside the supported set. Refuse by name
	// rather than silently skip it.
	for _, t := range snap.Types {
		if strings.TrimSpace(t.Base) == "" {
			return fmt.Errorf("type %s.%s: underlying base type not readable — the type cannot be verified as comparable or as outside the supported set", t.Schema, t.Name)
		}
	}

	for _, t := range snap.Tables {
		if t.Temporal {
			if t.TemporalHistoryTable == "" {
				return fmt.Errorf("temporal table %s.%s: history table not reported — catalog read incomplete", t.Schema, t.Name)
			}
			key := strings.ToLower(t.Schema) + "." + strings.ToLower(t.TemporalHistoryTable)
			if !historyTableNames[key] {
				return fmt.Errorf("temporal table %s.%s: history table %s not found in the snapshot — catalog read incomplete", t.Schema, t.Name, t.TemporalHistoryTable)
			}
		}
		if t.Partitioned {
			if t.PartitionScheme == "" {
				return fmt.Errorf("partitioned table %s.%s: partition scheme not reported — catalog read incomplete", t.Schema, t.Name)
			}
			if !schemeNames[strings.ToLower(t.PartitionScheme)] {
				return fmt.Errorf("partitioned table %s.%s: partition scheme %s not found in the snapshot — catalog read incomplete", t.Schema, t.Name, t.PartitionScheme)
			}
			if t.PartitionFunction == "" {
				return fmt.Errorf("partitioned table %s.%s: partition function not reported — catalog read incomplete", t.Schema, t.Name)
			}
			if !functionNames[strings.ToLower(t.PartitionFunction)] {
				return fmt.Errorf("partitioned table %s.%s: partition function %s not found in the snapshot — catalog read incomplete", t.Schema, t.Name, t.PartitionFunction)
			}
		}
	}
	return nil
}

// readKind wraps one catalog read so it is bounded and never silently
// dropped. A read that outlasts the bound — or that errors — names the
// section it came from and leaves no snapshot behind.
//
// The read runs in a goroutine so the bound fires even for a pathologically
// slow adapter: the select returns on the bound, the derived context is
// cancelled so a well-behaved adapter stops, and the in-flight call is
// discarded rather than blocking the caller.
func readKind[T any](name string, tctx context.Context, fn func(context.Context) ([]T, error), sink func([]T)) error {
	type result struct {
		value []T
		err   error
	}
	if tctx.Err() != nil {
		if errors.Is(tctx.Err(), context.Canceled) {
			return fmt.Errorf("cancelled (%s): %w", name, tctx.Err())
		}
		return fmt.Errorf("stalled read (%s): %w", name, tctx.Err())
	}
	done := make(chan result, 1)
	go func() {
		value, err := fn(tctx)
		done <- result{value, err}
	}()

	select {
	case res := <-done:
		if res.err != nil {
			return classifyError(name, res.err)
		}
		sink(res.value)
		return nil
	case <-tctx.Done():
		if errors.Is(tctx.Err(), context.Canceled) {
			return fmt.Errorf("cancelled (%s): %w", name, tctx.Err())
		}
		return fmt.Errorf("stalled read (%s): exceeded bound — the read did not return", name)
	}
}

// classifyError maps an adapter's error onto a named, actionable diagnostic.
func classifyError(name string, err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("cancelled (%s): %w", name, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("stalled read (%s): %w", name, err)
	}
	return fmt.Errorf("metadata read failed (%s): %w", name, err)
}

// readMetadataVisibilityBounded runs the visibility attestation under the
// snapshot bound, mirroring readKind's abort shape: the attestation runs in a
// goroutine so the bound fires even for a pathologically slow adapter, and a
// cancelled or elapsed bound is a named error, never a silent pass.
func readMetadataVisibilityBounded(tctx context.Context, live Live) (bool, error) {
	if tctx.Err() != nil {
		return false, classifyVisibilityErr(tctx.Err())
	}
	type visResult struct {
		complete bool
		err      error
	}
	done := make(chan visResult, 1)
	go func() {
		complete, err := live.ReadMetadataVisibility(tctx)
		done <- visResult{complete, err}
	}()
	select {
	case res := <-done:
		if res.err != nil {
			return false, classifyError("metadata visibility", res.err)
		}
		return res.complete, nil
	case <-tctx.Done():
		return false, classifyVisibilityErr(tctx.Err())
	}
}

// classifyVisibilityErr maps a cancellation or an elapsed bound during the
// visibility attestation onto a named, actionable diagnostic.
func classifyVisibilityErr(err error) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("cancelled (metadata visibility): %w", err)
	}
	return fmt.Errorf("stalled read (metadata visibility): %w", err)
}
