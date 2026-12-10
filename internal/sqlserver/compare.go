// Structural comparison (task 5.1). The planner's first gate: compare the
// declared target state against the live snapshot and return one additive
// delta per drifting object (table layouts, indexes, data types, sequences).
//
// The comparison layer is deliberately thin — the planner (6.x) decides
// ordering, rendering, and destructive classification. This layer produces
// legible deltas: one per object, with a reason and additive SQL carrying
// the facts the drift actually changes.
//
// Scope, honestly stated:
//   - Only DECLARED objects are compared for drift. Live-only columns are
//     removals: the comparison layer emits a DROP COLUMN statement and the
//     planner classifies it destructive (6.2). Live-only indexes, tables,
//     types, and sequences are NOT rendered here — they are out of scope for
//     v0.1. An aligned declared object produces no delta — unless the
//     declaration itself is nonsensical (e.g. a computed column with
//     identity/sparse/NOT NULL, an incompatible length), in which case the
//     delta carries the reason and a comment-only SQL.
//   - Facts the declaration cannot carry (index filter/direction, owner
//     schema, the result type of a computed column, sequence data type)
//     cannot drift — the declared side simply has no fact to compare against.
//     They are never invented and never flagged. Column collation, identity
//     seed/increment, and computed persistence are carried: declared when
//     present, preserved from the live column on a rebuild otherwise.
//   - A declared base that already carries parameters (e.g. "decimal(18,2)")
//     is emitted as-is; a declared `length` on top of it is incompatible and
//     is flagged in the delta reason rather than silently dropped.
//   - Delta order is kind-grouped (tables, then types, then sequences) —
//     per-kind declaration order is preserved within each group.
package sqlserver

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
)

// The comparison data types live in the engine package so the Engine
// interface can expose Compare without this package; the aliases keep the
// SQL Server-side names.
type (
	Op        = engine.Op
	ObjectRef = engine.ObjectRef
	Delta     = engine.Delta
)

const (
	OpCreate       = engine.OpCreate
	OpAdd          = engine.OpAdd
	OpAlter        = engine.OpAlter
	OpDropRecreate = engine.OpDropRecreate
)

// CompareStructural compares the declared document against the live
// snapshot. Every drift produces exactly one delta; aligned objects
// produce none — unless the declaration itself is nonsensical (e.g. a
// computed+sparse column, an incompatible length), in which case the
// delta carries a reason and a comment-only SQL. The delta order is
// kind-grouped: tables, then types, then sequences; per-kind declaration
// order is preserved within each group.
func CompareStructural(doc *desired.Document, snap *engine.Snapshot) []Delta {
	if doc == nil || snap == nil {
		return nil
	}
	// An empty default schema is refused up front: every emitted identifier
	// carries it, and "[].[name]" is not SQL Server grammar.
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		reason := "default_schema is required"
		return []Delta{{Object: ObjectRef{Kind: "document"}, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}}
	}
	out := []Delta{}

	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		if d, ok := compareTable(t, snap, doc); ok {
			out = append(out, d)
		}
	}
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		if d, ok := compareType(ty, snap, doc); ok {
			out = append(out, d)
		}
	}
	for _, q := range doc.Sequences {
		if q == nil {
			continue
		}
		if d, ok := compareSequence(q, snap, doc); ok {
			out = append(out, d)
		}
	}
	return out
}

// --- shared lookups ---------------------------------------------------------

func findTable(snap *engine.Snapshot, schema, name string) *engine.TableRecord {
	for i := range snap.Tables {
		t := &snap.Tables[i]
		if strings.EqualFold(t.Schema, schema) && strings.EqualFold(t.Name, name) {
			return t
		}
	}
	return nil
}

func findType(snap *engine.Snapshot, schema, name string) *engine.TypeRecord {
	for i := range snap.Types {
		t := &snap.Types[i]
		if strings.EqualFold(t.Schema, schema) && strings.EqualFold(t.Name, name) {
			return t
		}
	}
	return nil
}

func findSequence(snap *engine.Snapshot, schema, name string) *engine.SequenceRecord {
	for i := range snap.Sequences {
		q := &snap.Sequences[i]
		if strings.EqualFold(q.Schema, schema) && strings.EqualFold(q.Name, name) {
			return q
		}
	}
	return nil
}

func findColumn(snap *engine.Snapshot, schema, table, name string) *engine.ColumnRecord {
	for i := range snap.Columns {
		c := &snap.Columns[i]
		if strings.EqualFold(c.Schema, schema) && strings.EqualFold(c.Table, table) && strings.EqualFold(c.Name, name) {
			return c
		}
	}
	return nil
}

func findIndex(snap *engine.Snapshot, schema, table, name string) *engine.IndexRecord {
	for i := range snap.Indexes {
		ix := &snap.Indexes[i]
		if strings.EqualFold(ix.Schema, schema) && strings.EqualFold(ix.Table, table) && strings.EqualFold(ix.Name, name) {
			return ix
		}
	}
	return nil
}

func fmtTable(ref ObjectRef) string { return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name) }

func declaredType(c *desired.Column, doc *desired.Document) string {
	return desired.ParameterizedType(c.Type, c.Length, doc)
}

// --- tables -----------------------------------------------------------------

// systemVersioningEnableSQL emits the enabling statement that creates the
// history table in the same delta — the history table is derived by the
// engine, never declared, so the delta names it explicitly rather than
// re-declaring it. The name is deterministic: <table>History.
func systemVersioningEnableSQL(ref ObjectRef) string {
	history := ref.Name + "History"
	return "ALTER TABLE " + fmtTable(ref) + " SET (SYSTEM_VERSIONING = ON (HISTORY_TABLE = " + quoteIdent(ref.Schema) + "." + quoteIdent(history) + "))"
}

func compareTable(declared *desired.Table, snap *engine.Snapshot, doc *desired.Document) (Delta, bool) {
	ref := ObjectRef{Schema: declared.Schema, Name: declared.Name, Kind: "table"}

	// An empty name is refused before any live lookup — the delta would
	// emit a name that is not SQL Server grammar.
	if strings.TrimSpace(declared.Name) == "" {
		reason := "table name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	// Consumer-violation refusal applies to every declared partitioning
	// table, missing live or not.
	if exclusions := partitionConsumerExclusions(doc, snap, declared); len(exclusions) > 0 {
		reason := exclusions[0]
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	live := findTable(snap, declared.Schema, declared.Name)

	if live == nil {
		// Table missing live — but a nonsensical declaration is refused
		// honestly: reason + comment SQL, no emitted broken SQL. The
		// partitioning declaration is parsed FIRST - an unreadable
		// declaration is refused before any column/index analysis, so the
		// reason names the fundamental problem.
		if declared.Partitioning != "" {
			if _, _, _, ok := parsePartitionFunction(declared.Partitioning); !ok {
				reason := "table not found in the live database; partitioning is not a CREATE PARTITION FUNCTION statement"
				return Delta{
					Object: ref,
					Op:     OpAlter,
					Reason: reason,
					SQL:    "/* not realized: " + commentSafe(reason) + " */",
				}, true
			}
		}
		var bad []string
		realized := 0
		for _, c := range declared.Columns {
			if c != nil {
				realized++
			}
		}
		if realized == 0 {
			bad = append(bad, "table "+declared.Name+" has no columns")
		}
		for _, c := range declared.Columns {
			if c == nil {
				continue
			}
			if strings.TrimSpace(c.Name) == "" {
				bad = append(bad, "column name is required")
				continue
			}
			bad = append(bad, columnProblems(c, doc, resolvedPersisted(c, nil))...)
		}
		for _, ix := range declared.Indexes {
			if ix == nil {
				continue
			}
			if strings.TrimSpace(ix.Name) == "" {
				bad = append(bad, "index name is required")
				continue
			}
			bad = append(bad, indexProblems(ix)...)
		}
		if len(bad) > 0 {
			reason := "table not found in the live database; " + strings.Join(bad, "; ")
			return Delta{
				Object: ref,
				Op:     OpAlter,
				Reason: reason,
				SQL:    "/* not realized: " + commentSafe(reason) + " */",
			}, true
		}
		// Table missing live — a full CREATE delta. Statements are
		// semicolon-terminated so the delta is one batch. The partition
		// function and scheme are engine-derived from the declaration: the
		// function is reused on match and emitted verbatim otherwise; the
		// scheme is derived (deterministic name, PRIMARY).
		var stmts []string
		var b strings.Builder
		b.WriteString("CREATE TABLE " + fmtTable(ref) + " (\n")
		first := true
		for _, c := range declared.Columns {
			if c == nil {
				continue
			}
			if !first {
				b.WriteString(",\n")
			}
			first = false
			b.WriteString("  " + columnDefinition(c, doc))
		}
		b.WriteString("\n)")
		var partitionStmts []string
		if declared.Partitioning != "" {
			partitionStatements, partitionReason := partitionTableStatements(declared, snap)
			if partitionReason != "" {
				reason := "table not found in the live database; " + partitionReason
				return Delta{
					Object: ref,
					Op:     OpAlter,
					Reason: reason,
					SQL:    "/* not realized: " + commentSafe(reason) + " */",
				}, true
			}
			partitionStmts = partitionStatements
			b.WriteString(partitionTableAttach(declared))
		}
		stmts = append(stmts, partitionStmts...)
		stmts = append(stmts, b.String())
		if declared.Temporal {
			stmts = append(stmts, systemVersioningEnableSQL(ref))
		}
		for _, ix := range declared.Indexes {
			if ix == nil {
				continue
			}
			stmts = append(stmts, indexDefinition(ref, ix))
		}
		reason := "table not found in the live database"
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: reason,
			SQL:    strings.Join(stmts, ";\n") + ";",
		}, true
	}

	var reasons []string
	var stmts []string
	anyAdd := false
	anyAlter := false
	dropRecreate := false

	// A zero-column table is nonsensical — refuse it honestly.
	realized := 0
	for _, c := range declared.Columns {
		if c != nil {
			realized++
		}
	}
	if realized == 0 {
		reason := "table " + declared.Name + " has no columns"
		return Delta{
			Object: ref,
			Op:     OpAlter,
			Reason: reason,
			SQL:    "/* not realized: " + commentSafe(reason) + " */",
		}, true
	}

	// Table-level facts the declaration carries.
	if declared.Temporal != live.Temporal {
		if declared.Temporal {
			// Additive: enabling system versioning is legal. The history
			// table is created by the same statement — never a separate
			// declared object, never dropped (history rows are never lost).
			reasons = append(reasons, "temporal declared; live has no system versioning")
			stmts = append(stmts, systemVersioningEnableSQL(ref))
		} else {
			// Disabling SYSTEM_VERSIONING is refused (no plan SHALL disable it).
			// The reason carries the fact; the planner refuses the plan.
			reasons = append(reasons, "temporal declared off but live is temporal — disabling SYSTEM_VERSIONING is refused")
			stmts = append(stmts, "/* refused: disabling SYSTEM_VERSIONING is not allowed */")
		}
	}
	if declared.Partitioning != "" {
		// An unreadable declaration is refused honestly - never emitted as
		// if aligned. Both the reuse match and the NEXT USED pass depend on
		// the parsed definition, so there is no honest way to continue.
		funcSchema, funcName, funcBody, parseOk := parsePartitionFunction(declared.Partitioning)
		if !parseOk {
			reason := "partitioning is not a CREATE PARTITION FUNCTION statement"
			return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
		}
		if !live.Partitioned {
			// Partitioning cannot be enabled by an ALTER COLUMN-like statement;
			// the partition function/scheme must be derived first (task 5.6).
			reasons = append(reasons, "partitioning declared ("+declared.Partitioning+"); live table is not partitioned")
			stmts = append(stmts, "/* partition scheme is derived by the engine (task 5.6) — not realized here */")
		} else {
			// Both declared and live partitioned. The function is reused on
			// match - nothing is emitted. A declared definition that differs
			// from the live one requires a function change: the SPLIT RANGE
			// itself is rendered by the planner (task 6.1), so this layer
			// emits the honest NEXT USED fragments for the attached schemes and
			// refuses the plan when a scheme has no NEXT USED.
			normalized := normalizeDefinition(funcBody)
			if matchingLiveFunction(snap, funcName, normalized) == nil {
				schemeFragments, refused := nextUsedFragments(snap, funcName)
				if refused != "" {
					reasons = append(reasons, "partition function "+funcSchema+".["+funcName+"] must change (declared definition differs from the live definition): "+refused)
					stmts = append(stmts, "/* refused: "+commentSafe(refused)+" */")
				} else {
					reasons = append(reasons, "partition function "+funcSchema+".["+funcName+"] must change (declared definition differs from the live definition)")
					stmts = append(stmts, schemeFragments...)
				}
			}
		}
	} else if live.Partitioned {
		// Reverting partitioning requires DROP+CREATE (destructive).
		reasons = append(reasons, "live table is partitioned; the declaration does not declare partitioning")
		stmts = append(stmts, "/* refused: reverting partitioning requires drop+recreate — planner refuses */")
	}

	// Columns: missing → ADD; drifted → ALTER COLUMN (type/nullability only)
	// or DROP COLUMN + ADD (identity/computed/sparse). Neither is a stub:
	// the emitted statement realizes exactly the facts the reason names.
	for _, c := range declared.Columns {
		if c == nil {
			continue
		}
		liveCol := findColumn(snap, declared.Schema, declared.Name, c.Name)
		if liveCol == nil {
			problems := columnProblems(c, doc, resolvedPersisted(c, nil))
			if strings.TrimSpace(c.Name) == "" {
				problems = append(problems, "column name is required")
			}
			reason := fmt.Sprintf("column %s missing", c.Name)
			if len(problems) > 0 {
				reason += "; " + strings.Join(problems, "; ")
				reasons = append(reasons, reason)
				stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
				continue
			}
			reasons = append(reasons, reason)
			stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" ADD "+columnDefinition(c, doc))
			anyAdd = true
			continue
		}
		// An empty name is refused honestly — the declaration is
		// nonsensical, even when every other fact is aligned.
		if strings.TrimSpace(c.Name) == "" {
			reason := "column name is required"
			reasons = append(reasons, reason)
			stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
			continue
		}
		drifts := columnDrifts(c, liveCol, doc)
		if len(drifts) == 0 {
			continue
		}
		reasons = append(reasons, fmt.Sprintf("column %s drifted: %s", c.Name, strings.Join(drifts, "; ")))
		// Split the drifts: contradictions (the declaration is nonsensical)
		// versus real fact drifts. Contradictions are never realized — the
		// reason carries both kinds; only real facts may emit SQL.
		var problems []string
		for _, d := range drifts {
			if strings.HasPrefix(d, "column ") {
				problems = append(problems, d)
			}
		}
		if len(problems) > 0 {
			stmts = append(stmts, "/* not realized: "+commentSafe(strings.Join(drifts, "; "))+" */")
			continue
		}
		// An identity fact change on an existing identity column cannot be
		// realized without dropping the column's row data (SQL Server has no
		// in-place identity edit), so the planner refuses instead of
		// silently destroying the column's contents.
		if (liveCol.IsIdentity && (identityFactsDrifted(c, liveCol) || !c.Identity)) || (c.Identity && !liveCol.IsIdentity) {
			reason := "column " + c.Name + ": "
			switch {
			case !c.Identity:
				reason += "removing identity from an existing identity column would drop row data"
			case !liveCol.IsIdentity:
				reason += "adding identity to an existing column would drop row data"
			default:
				reason += "changing identity seed/increment on an existing identity column would drop row data"
			}
			reasons = append(reasons, reason)
			stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
			continue
		}
		// Any other drift on an existing identity column is refused, not
		// realized: drop-and-add would destroy the column's row data, and
		// the in-place ALTER SQL Server allows only when no dependent object
		// accesses the column (live-probed: Msg 4922 once a computed column
		// depends on it). The reason names the lost facts.
		if liveCol.IsIdentity && c.Identity {
			reason := "column " + c.Name + ": changing an existing identity column is refused — SQL Server only allows an in-place ALTER when no dependent object accesses the column, and drop-and-add would destroy row data"
			reasons = append(reasons, reason)
			stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
			continue
		}
		// Identity/computed/sparse cannot be altered in place — drop and add.
		// Omitted facts (collation, persistence) carry over from the live
		// column so the rebuild preserves them.
		if c.Computed != liveCol.ComputedExpression || c.Sparse != liveCol.Sparse || persistedDrifted(c, liveCol) {
			stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" DROP COLUMN "+quoteIdent(c.Name))
			stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" ADD "+columnDefinitionLive(c, doc, liveCol))
			dropRecreate = true
			continue
		}
		// Type/nullability-only drift — realized in place for a coherent
		// stored column. Sparse and computed columns cannot be re-ALTERed
		// honestly: a sparse column's type drift would silently re-create
		// it non-sparse, and a computed column carries no data type to emit.
		if c.Sparse || c.Computed != "" {
			stmts = append(stmts, "/* not realized: "+commentSafe(strings.Join(drifts, "; "))+" */")
			continue
		}
		collation := ""
		if c.Collation != nil {
			collation = *c.Collation
		} else if desired.CarriesCollation(c, doc) {
			collation = liveCol.Collation
		}
		stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" ALTER COLUMN "+quoteIdent(c.Name)+" "+declaredType(c, doc)+collClause(collation)+" "+nullClause(c.Null))
		anyAlter = true
	}

	// Live-only columns — a column in the live table that the declaration no
	// longer carries — are removed. This is a drop, which the planner must
	// classify destructive; the comparison layer emits the DROP COLUMN and a
	// reason naming the dropped column.
	declaredColNames := map[string]bool{}
	for _, c := range declared.Columns {
		if c == nil {
			continue
		}
		declaredColNames[strings.ToLower(strings.TrimSpace(c.Name))] = true
	}
	for i := range snap.Columns {
		col := &snap.Columns[i]
		if !strings.EqualFold(col.Schema, declared.Schema) || !strings.EqualFold(col.Table, declared.Name) {
			continue
		}
		if declaredColNames[strings.ToLower(strings.TrimSpace(col.Name))] {
			continue
		}
		reasons = append(reasons, "column "+col.Name+" removed from the declaration")
		stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" DROP COLUMN "+quoteIdent(col.Name))
	}

	// An index whose name collides with a declared constraint on the same
	// table is a guaranteed apply-time failure: the constraint's backing
	// index is engine-implied and never reported as an index, so the
	// declared index looks "missing", yet SQL Server refuses a CREATE INDEX
	// with the constraint's name. Refuse at plan time instead.
	declaredConstraintNames := map[string]bool{}
	for _, c := range declared.Constraints {
		if c == nil {
			continue
		}
		declaredConstraintNames[strings.ToLower(strings.TrimSpace(c.Name))] = true
	}

	// Indexes: missing → CREATE; drifted → drop + re-create.
	for _, ix := range declared.Indexes {
		if ix == nil {
			continue
		}
		if strings.TrimSpace(ix.Name) == "" {
			reason := "index name is required"
			reasons = append(reasons, reason)
			stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
			continue
		}
		if declaredConstraintNames[strings.ToLower(strings.TrimSpace(ix.Name))] {
			reason := "index " + ix.Name + " collides with a declared constraint on table " + declared.Name
			reasons = append(reasons, reason)
			stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
			continue
		}
		if problems := indexProblems(ix); len(problems) > 0 {
			reason := strings.Join(problems, "; ")
			reasons = append(reasons, reason)
			stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
			continue
		}
		liveIx := findIndex(snap, declared.Schema, declared.Name, ix.Name)
		if liveIx == nil {
			reasons = append(reasons, fmt.Sprintf("index %s missing", ix.Name))
			stmts = append(stmts, indexDefinition(ref, ix))
			anyAdd = true
			continue
		}
		if drifts := indexDrifts(ix, liveIx); len(drifts) > 0 {
			reasons = append(reasons, fmt.Sprintf("index %s drifted: %s", ix.Name, strings.Join(drifts, "; ")))
			if ix.KeyDirections == nil && equalStrings(ix.Columns, liveIx.Keys) && len(liveIx.KeyDirections) != len(ix.Columns) {
				reason := "index " + ix.Name + ": key direction cannot be preserved from the live index — the snapshot carries " + fmt.Sprintf("%d direction(s) for %d key column(s)", len(liveIx.KeyDirections), len(ix.Columns))
				reasons = append(reasons, reason)
				stmts = append(stmts, "/* not realized: "+commentSafe(reason)+" */")
				continue
			}
			stmts = append(stmts, dropIndexStatement(ref, ix.Name))
			stmts = append(stmts, indexDefinition(ref, resolveIndexFacts(ix, liveIx)))
			dropRecreate = true
		}
	}

	// A missing column or index with no live match is an add; existing
	// declarations with drift are alters. Nonsensical declarations surface
	// via the drift path (columnProblems prepends to every column's drifts).
	if len(reasons) == 0 {
		return Delta{}, false
	}
	op := OpAlter
	if dropRecreate {
		op = OpDropRecreate
	} else if anyAdd && !anyAlter {
		op = OpAdd
	}
	return Delta{
		Object: ref,
		Op:     op,
		Reason: strings.Join(reasons, "; "),
		SQL:    strings.Join(stmts, ";\n"),
	}, true
}

func columnDefinition(c *desired.Column, doc *desired.Document) string {
	return columnDefinitionLive(c, doc, nil)
}

// columnDefinitionLive emits one column definition. Omitted optional facts
// (collation, identity seed/increment, persistence) carry over from the live
// column on a rebuild; with live == nil (a create or an added column) the
// declaration alone is emitted and SQL Server supplies its defaults.
func columnDefinitionLive(c *desired.Column, doc *desired.Document, live *engine.ColumnRecord) string {
	// SQL Server grammar: a computed column is "name AS expression" — it has
	// no data type, no identity, no sparse (a computed column cannot be
	// SPARSE per docs, and cannot be IDENTITY), and the live-probed clause
	// order puts PERSISTED before NOT NULL ("NOT NULL PERSISTED" is Msg 102).
	if c.Computed != "" {
		def := quoteIdent(c.Name) + " AS " + c.Computed
		if resolvedPersisted(c, live) {
			def += " PERSISTED"
		}
		if !c.Null {
			def += " NOT NULL"
		}
		return def
	}
	parts := []string{quoteIdent(c.Name), declaredType(c, doc)}
	if clause := collClause(columnCollation(c, live, doc)); clause != "" {
		parts = append(parts, clause)
	}
	// Sparse columns cannot carry IDENTITY and must be nullable. A sparse
	// column must be nullable by construction — callers refuse (comment-only)
	// a sparse column with Null=false before this function is reached.
	if c.Sparse {
		parts = append(parts, "SPARSE")
		return strings.Join(parts, " ")
	}
	if c.Identity {
		seed, increment := 1, 1
		if c.IdentitySeed != nil {
			seed = *c.IdentitySeed
		}
		if c.IdentityIncrement != nil {
			increment = *c.IdentityIncrement
		}
		if seed == 1 && increment == 1 {
			parts = append(parts, "IDENTITY")
		} else {
			parts = append(parts, fmt.Sprintf("IDENTITY(%d,%d)", seed, increment))
		}
	}
	if !c.Null {
		parts = append(parts, "NOT NULL")
	}
	return strings.Join(parts, " ")
}

// columnCollation resolves the collation a column definition must carry: the
// declaration when present, otherwise the live column's only when the declared
// type belongs to the character family collations apply to.
func columnCollation(c *desired.Column, live *engine.ColumnRecord, doc *desired.Document) string {
	if c.Collation != nil {
		return *c.Collation
	}
	if live != nil && desired.CarriesCollation(c, doc) {
		return live.Collation
	}
	return ""
}

// indexProblems returns a reason fragment for a nonsensical index
// declaration — an index with no key columns is invalid SQL Server.
func indexProblems(ix *desired.Index) []string {
	var problems []string
	if len(ix.Columns) == 0 {
		problems = append(problems, "index "+ix.Name+" has no key columns")
	}
	if strings.TrimSpace(ix.Kind) == "" {
		problems = append(problems, "index "+ix.Name+" has an empty kind")
	}
	for _, c := range ix.Columns {
		if strings.TrimSpace(c) == "" {
			problems = append(problems, "index "+ix.Name+" has an empty key column")
			break
		}
	}
	for _, c := range ix.Included {
		if strings.TrimSpace(c) == "" {
			problems = append(problems, "index "+ix.Name+" has an empty included column")
			break
		}
	}
	return problems
}

func indexDefinition(ref ObjectRef, ix *desired.Index) string {
	keyCols := make([]string, 0, len(ix.Columns))
	for i, c := range ix.Columns {
		col := quoteIdent(c)
		if i < len(ix.KeyDirections) && strings.EqualFold(ix.KeyDirections[i], "desc") {
			col += " DESC"
		}
		keyCols = append(keyCols, col)
	}
	kind := ""
	if ix.Unique {
		kind = "UNIQUE "
	}
	if strings.EqualFold(ix.Kind, "clustered") {
		kind += "CLUSTERED "
	}
	def := "CREATE " + kind + "INDEX " + quoteIdent(ix.Name) + " ON " + fmtTable(ref) + " (" + strings.Join(keyCols, ", ") + ")"
	if len(ix.Included) > 0 {
		cols := make([]string, 0, len(ix.Included))
		for _, c := range ix.Included {
			cols = append(cols, quoteIdent(c))
		}
		def += " INCLUDE (" + strings.Join(cols, ", ") + ")"
	}
	if ix.Filter != nil && strings.TrimSpace(*ix.Filter) != "" {
		def += " WHERE " + *ix.Filter
	}
	return def
}

// resolveIndexFacts carries omitted index key directions and filter from the
// live index into a copy of the declaration, so a rebuild never replaces live
// facts with SQL Server defaults. Key directions carry over only when the key
// columns are position-identical; the filter is expression-level and carries
// whenever the live index has one.
func resolveIndexFacts(ix *desired.Index, live *engine.IndexRecord) *desired.Index {
	if live == nil {
		return ix
	}
	resolved := *ix
	if ix.KeyDirections == nil && equalStrings(ix.Columns, live.Keys) {
		resolved.KeyDirections = append([]string{}, live.KeyDirections...)
	}
	if ix.Filter == nil && strings.TrimSpace(live.FilterExpression) != "" {
		f := live.FilterExpression
		resolved.Filter = &f
	}
	return &resolved
}

func dropIndexStatement(ref ObjectRef, name string) string {
	return "DROP INDEX " + quoteIdent(name) + " ON " + fmtTable(ref)
}

// columnProblems returns a reason fragment for every nonsensical declaration
// on a column — facts that cannot both hold given SQL Server's rules. The
// declaration is never silently emitted in a broken form.
func columnProblems(c *desired.Column, doc *desired.Document, persisted bool) []string {
	var bad []string
	if c.Computed != "" {
		// Computed columns have no data type in the declaration and cannot be
		// SPARSE or IDENTITY; NOT NULL requires PERSISTED, which the
		// declaration carries optionally (an omission resolves against the
		// live column on a rebuild). Type/length are likewise uncarried facts.
		if c.Identity {
			bad = append(bad, "column "+c.Name+": computed column cannot be identity")
		}
		if c.Sparse {
			bad = append(bad, "column "+c.Name+": computed column cannot be sparse")
		}
		if !c.Null && !persisted {
			bad = append(bad, "column "+c.Name+": computed NOT NULL requires persisted")
		}
		if c.Type != "" || c.Length > 0 {
			bad = append(bad, "column "+c.Name+": computed column cannot carry a data type (the declaration carries only the expression)")
		}
		return bad
	}
	if strings.TrimSpace(c.Type) == "" {
		// A stored column must carry a data type.
		bad = append(bad, "column "+c.Name+": no data type declared")
	}
	if c.Sparse {
		// Sparse columns are ordinary nullable columns; they cannot carry
		// IDENTITY or a default, and cannot be computed (checked above).
		if c.Identity {
			bad = append(bad, "column "+c.Name+": sparse column cannot be identity")
		}
		if !c.Null {
			bad = append(bad, "column "+c.Name+": sparse column must be nullable")
		}
	}
	if c.Identity && c.Null {
		// Identity columns are NOT NULL by construction — an explicit
		// null = true on an identity column contradicts SQL Server's rule.
		bad = append(bad, "column "+c.Name+": identity column cannot be nullable")
	}
	if c.Length > 0 && strings.Contains(c.Type, "(") {
		bad = append(bad, fmt.Sprintf("column %s: declared length %d is incompatible with parameterized base %s", c.Name, c.Length, c.Type))
	} else if c.Length > 0 && desired.ParameterizedType(c.Type, c.Length, doc) == "" {
		bad = append(bad, fmt.Sprintf("column %s: declared length %d is incompatible with base %s", c.Name, c.Length, c.Type))
	}
	return bad
}

// columnDrifts compares the declared facts against the live column. Facts
// the declaration omits are flagged only when explicitly declared; on a
// rebuild the emission path carries them forward from the live column.
// Contradictions inside the declaration (columnProblems) are resolved
// against the persistence the declaration or the live column provides.
func columnDrifts(declared *desired.Column, live *engine.ColumnRecord, doc *desired.Document) []string {
	var drifts []string
	drifts = append(drifts, columnProblems(declared, doc, resolvedPersisted(declared, live))...)
	// A computed declaration carries no data type — unlike a stored column,
	// the live record's type is the computed expression's result type and is
	// never the right fact to compare against.
	if declared.Computed == "" {
		declaredTypeStr := declaredType(declared, doc)
		if !strings.EqualFold(declaredTypeStr, live.Type) {
			if isTypeNarrowing(declaredTypeStr, live.Type) {
				drifts = append(drifts, "type narrowed: "+declaredTypeStr+" vs live "+displayType(live.Type))
			} else {
				drifts = append(drifts, "type "+declaredTypeStr+" vs live "+displayType(live.Type))
			}
		}
	}
	if declared.Null != live.Nullable {
		drifts = append(drifts, fmt.Sprintf("nullability %t vs live %t", declared.Null, live.Nullable))
	}
	if declared.Identity != live.IsIdentity {
		drifts = append(drifts, fmt.Sprintf("identity %t vs live %t", declared.Identity, live.IsIdentity))
	}
	if foldComputedExpression(declared.Computed) != foldComputedExpression(live.ComputedExpression) {
		drifts = append(drifts, "computed expression "+quoteOrEmpty(declared.Computed)+" vs live "+quoteOrEmpty(live.ComputedExpression))
	}
	if declared.Sparse != live.Sparse {
		drifts = append(drifts, fmt.Sprintf("sparse %t vs live %t", declared.Sparse, live.Sparse))
	}
	liveCollation := live.Collation
	if liveCollation == "" {
		liveCollation = "(none)"
	}
	if declared.Collation != nil && declared.Computed == "" && !strings.EqualFold(*declared.Collation, live.Collation) {
		drifts = append(drifts, "collation "+*declared.Collation+" vs live "+liveCollation)
	}
	if declared.Identity && live.IsIdentity {
		if declared.IdentitySeed != nil && int64(*declared.IdentitySeed) != live.IdentitySeed {
			drifts = append(drifts, fmt.Sprintf("identity seed %d vs live %d", *declared.IdentitySeed, live.IdentitySeed))
		}
		if declared.IdentityIncrement != nil && int64(*declared.IdentityIncrement) != live.IdentityIncrement {
			drifts = append(drifts, fmt.Sprintf("identity increment %d vs live %d", *declared.IdentityIncrement, live.IdentityIncrement))
		}
	}
	if persistedDrifted(declared, live) {
		drifts = append(drifts, fmt.Sprintf("persisted %t vs live %t", *declared.Persisted, live.Persisted))
	}
	return drifts
}

// isTypeNarrowing reports whether moving from the live type to the declared
// type narrows the column's storage — a redefinition the planner must
// classify destructive. Both types must belong to the same family (integer,
// character, decimal/numeric, datetime) for the comparison to be meaningful;
// across families the drift is neither narrowing nor widening and falls
// through as ordinary type drift.
func isTypeNarrowing(declared, live string) bool {
	dFamily, lFamily := narrowingFamily(declared), narrowingFamily(live)
	if dFamily == "" || dFamily != lFamily {
		return false
	}
	d, dOk := narrowingRank(declared)
	l, lOk := narrowingRank(live)
	if !dOk || !lOk {
		return false
	}
	return d < l
}

// narrowingFamily classifies a type into the comparison families the ranker
// understands: "int", "char", "decimal", "datetime". Unknown types return "".
func narrowingFamily(t string) string {
	u := strings.ToUpper(strings.TrimSpace(t))
	switch {
	case u == "TINYINT" || u == "SMALLINT" || u == "INT" || u == "INTEGER" || u == "BIGINT":
		return "int"
	case strings.HasPrefix(u, "VARCHAR(") || strings.HasPrefix(u, "NVARCHAR(") ||
		strings.HasPrefix(u, "CHAR(") || strings.HasPrefix(u, "NCHAR(") ||
		u == "VARCHAR" || u == "NVARCHAR" || u == "CHAR" || u == "NCHAR":
		return "char"
	case strings.HasPrefix(u, "DECIMAL(") || strings.HasPrefix(u, "NUMERIC("):
		return "decimal"
	case strings.HasPrefix(u, "DATETIME(") || strings.HasPrefix(u, "DATETIME2("):
		return "datetime"
	}
	return ""
}

// narrowingRank returns a comparable "width" for a type within its family —
// higher is wider. A valid rank reports (rank, true); a type the ranker
// does not understand reports (0, false) — never treated as narrowing.
func narrowingRank(t string) (int, bool) {
	family := narrowingFamily(t)
	if family == "" {
		return 0, false
	}
	u := strings.ToUpper(strings.TrimSpace(t))
	if family == "int" {
		switch u {
		case "TINYINT":
			return 1, true
		case "SMALLINT":
			return 2, true
		case "INT", "INTEGER":
			return 3, true
		case "BIGINT":
			return 4, true
		}
		return 0, false
	}
	if n, ok := parenInt(u); ok {
		// Typed character/decimal/datetime: the length/precision is the rank.
		// A zero length/precision is a valid rank (narrowest), not unknown.
		return n, true
	}
	if family == "char" && !strings.Contains(u, "(") {
		// Untyped character type carries no declared length — treat it as the
		// widest so a shrink to it (or from it) is a detected redefinition.
		return 8000, true
	}
	return 0, false
}

// parenInt extracts the first integer inside the first pair of parens in a type
// string — e.g. "decimal(10,2)" → 10, "varchar(50)" → 50. A valid parse
// reports (n, true) — a zero value is a valid precision/length, not unknown —
// while an unparseable or absent length reports (0, false).
func parenInt(t string) (int, bool) {
	start := strings.Index(t, "(")
	if start < 0 {
		return 0, false
	}
	end := strings.Index(t[start:], ")")
	if end < 0 {
		return 0, false
	}
	inner := t[start+1 : start+end]
	// Precision is the part before the scale comma.
	if comma := strings.Index(inner, ","); comma >= 0 {
		inner = inner[:comma]
	}
	n, err := strconv.Atoi(strings.TrimSpace(inner))
	if err != nil {
		return 0, false
	}
	return n, true
}

func displayType(t string) string {
	if t == "" {
		return "<unknown>"
	}
	return t
}

func quoteOrEmpty(s string) string {
	if s == "" {
		return "<none>"
	}
	return "\"" + s + "\""
}

func indexDrifts(declared *desired.Index, live *engine.IndexRecord) []string {
	var drifts []string
	if !strings.EqualFold(declared.Kind, live.Kind) {
		drifts = append(drifts, "kind "+declared.Kind+" vs live "+live.Kind)
	}
	if declared.Unique != live.IsUnique {
		drifts = append(drifts, fmt.Sprintf("uniqueness %t vs live %t", declared.Unique, live.IsUnique))
	}
	if !equalStrings(declared.Columns, live.Keys) {
		drifts = append(drifts, "key columns "+strings.Join(declared.Columns, ", ")+" vs live "+strings.Join(live.Keys, ", "))
	}
	if !equalStringsAsSet(declared.Included, live.Included) {
		drifts = append(drifts, "included columns vs live "+strings.Join(live.Included, ", "))
	}
	if declared.KeyDirections != nil {
		for i, d := range declared.KeyDirections {
			if i < len(live.KeyDirections) && !strings.EqualFold(d, live.KeyDirections[i]) {
				drifts = append(drifts, "key direction "+declared.Columns[i]+" "+strings.ToUpper(d)+" vs live "+strings.ToUpper(live.KeyDirections[i]))
			}
		}
	}
	if declared.Filter != nil && strings.TrimSpace(*declared.Filter) != "" {
		if foldComputedExpression(*declared.Filter) != foldComputedExpression(live.FilterExpression) {
			drifts = append(drifts, "filter "+quoteOrEmpty(*declared.Filter)+" vs live "+quoteOrEmpty(live.FilterExpression))
		}
	}
	return drifts
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}

func equalStringsAsSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	as := append([]string{}, a...)
	bs := append([]string{}, b...)
	sort.Slice(as, func(i, j int) bool { return strings.ToLower(as[i]) < strings.ToLower(as[j]) })
	sort.Slice(bs, func(i, j int) bool { return strings.ToLower(bs[i]) < strings.ToLower(bs[j]) })
	return equalStrings(as, bs)
}

func nullClause(null bool) string {
	if null {
		return "NULL"
	}
	return "NOT NULL"
}

// identityFactsDrifted reports whether the declared identity seed or
// increment differs from a live identity column's — a change SQL Server
// cannot realize without dropping the column's row data.
func identityFactsDrifted(c *desired.Column, live *engine.ColumnRecord) bool {
	if !c.Identity {
		return false
	}
	if c.IdentitySeed != nil && int64(*c.IdentitySeed) != live.IdentitySeed {
		return true
	}
	return c.IdentityIncrement != nil && int64(*c.IdentityIncrement) != live.IdentityIncrement
}

// resolvedPersisted reports the persistence a computed column resolves to:
// the declaration when present, otherwise the live column's on a rebuild.
func resolvedPersisted(c *desired.Column, live *engine.ColumnRecord) bool {
	if c.Persisted != nil {
		return *c.Persisted
	}
	return live != nil && live.Persisted
}

// persistedDrifted reports whether a declared persistence flag differs from
// the live column's.
func persistedDrifted(c *desired.Column, live *engine.ColumnRecord) bool {
	return c.Persisted != nil && *c.Persisted != live.Persisted
}

// collClause renders a COLLATE clause for a column definition or an in-place
// ALTER COLUMN, empty when the column carries no collation. Collation names
// are emitted bare: SQL Server rejects a delimited collation identifier
// (live-probed Msg 102), and collation names contain no spaces.
func collClause(collation string) string {
	if strings.TrimSpace(collation) == "" {
		return ""
	}
	return " COLLATE " + collation
}

// foldComputedExpression normalizes a computed-column expression the way
// SQL Server's definition() does, so a declared expression compares equal to
// the catalog's normalized form: identifier brackets and whitespace outside
// string literals are quoting and spacing noise, letter case outside literals
// carries no meaning, and the parentheses the server wraps around every
// operand — and around the whole expression — are noise exactly when the
// operand's own binding already orders it that way. Precedence parentheses
// survive: "(a+b)*c" never folds to "a+b*c". A declared CAST is rewritten to
// the CONVERT form the catalog stores; other server-side rewrites report
// drift, conservatively.
func foldComputedExpression(s string) string {
	out := stripFoldNoise(foldCasts(stripFoldComments(s)))
	for {
		before := out
		// Strip the outermost parentheses only when they truly wrap the
		// whole expression: "(a)*(b)" is two operands, not one wrapped one.
		if len(out) >= 2 && out[0] == '(' {
			if j, ok := matchFoldParen(out, 0); ok && j == len(out)-1 {
				out = out[1 : len(out)-1]
			}
		}
		out = collapseFoldAtoms(out)
		out = collapseFoldGroups(out)
		if out == before {
			return out
		}
	}
}

// stripFoldNoise removes identifier brackets, insignificant whitespace, and
// letter case outside string literals (comments are already gone — stripFoldComments
// runs first). A doubled closing bracket ("]]", the escape for a literal "]"
// inside a delimited identifier) becomes a sentinel byte, so an identifier
// with "]" in its name never folds alike to one without.
func stripFoldNoise(s string) string {
	var b strings.Builder
	inQuote := false
	inBracket := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			if !inBracket {
				inQuote = !inQuote
			}
			b.WriteByte(c)
		case c == ']':
			switch {
			case inQuote:
				b.WriteByte(c)
			case inBracket && i+1 < len(s) && s[i+1] == ']':
				// a doubled bracket inside a delimited identifier is an
				// escaped ']': the sentinel keeps it distinct from a lone one
				b.WriteByte(0x01)
				i++
			case inBracket:
				inBracket = false
			case i+1 < len(s) && s[i+1] == ']':
				b.WriteByte(0x01)
				i++
			}
		case c == '[':
			switch {
			case inQuote:
				b.WriteByte(c)
			case inBracket:
				// a literal '[' inside a delimited identifier is part of the
				// name: a sentinel keeps it distinct from other names and
				// inert to the paren scanners downstream
				b.WriteByte(0x02)
			default:
				inBracket = true
				// dropped: bracket quoting carries no meaning
			}
		case inQuote:
			b.WriteByte(c)
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			// whitespace outside literals carries no meaning
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c + 32)
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// foldCasts rewrites CAST(expr AS type) to the CONVERT(type, expr) form the
// catalog stores, so a declared CAST compares equal to its rewritten catalog
// form instead of drifting on every plan.
func foldCasts(out string) string {
	for {
		start, open, ok := indexFoldCastParen(out)
		if !ok {
			return out
		}
		j, ok := matchFoldParen(out, open)
		if !ok {
			return out
		}
		inner := out[open+1 : j]
		as := splitFoldTopAs(inner)
		if as < 0 {
			return out
		}
		out = out[:start] + "convert(" + inner[as+2:] + "," + foldComputedExpression(inner[:as]) + ")" + out[j+1:]
	}
}

// indexFoldCastParen returns the start of a bare "cast" keyword and the index
// of its opening parenthesis — optional whitespace between the two is legal
// T-SQL — or ok=false when no cast sits outside string literals.
func indexFoldCastParen(out string) (int, int, bool) {
	inQuote := false
	inBracket := false
	for i := 0; i+4 <= len(out); i++ {
		switch out[i] {
		case '\'':
			if !inBracket {
				inQuote = !inQuote
			}
			continue
		case '[':
			if !inQuote {
				inBracket = true
			}
		case ']':
			if inBracket {
				if i+1 < len(out) && out[i+1] == ']' {
					i++
				} else {
					inBracket = false
				}
			}
		}
		if i+4 > len(out) {
			// the doubled-bracket skip above can land past the window
			break
		}
		if inQuote || inBracket {
			// a delimited identifier carries its own bytes: a "cast" inside
			// brackets is part of the name, never a CAST to rewrite
			continue
		}
		if i > 0 && isFoldIdentByte(out[i-1]) {
			continue
		}
		if !strings.EqualFold(out[i:i+4], "cast") {
			continue
		}
		open := i + 4
		for open < len(out) && (out[open] == ' ' || out[open] == '\t') {
			open++
		}
		if open < len(out) && out[open] == '(' {
			return i, open, true
		}
	}
	return 0, 0, false
}

// stripFoldComments removes -- and /* */ comments outside string literals and
// bracket-delimited identifiers, keeping everything else byte-for-byte, so
// cast rewriting still sees the whitespace and parentheses it needs.
func stripFoldComments(s string) string {
	var b strings.Builder
	inQuote := false
	inBracket := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '\'':
			if !inBracket {
				inQuote = !inQuote
			}
			b.WriteByte(c)
		case c == '[':
			if !inQuote {
				inBracket = true
			}
			b.WriteByte(c)
		case c == ']':
			if inBracket && i+1 < len(s) && s[i+1] == ']' {
				b.WriteByte(c)
				b.WriteByte(c)
				i++
			} else {
				if inBracket {
					inBracket = false
				}
				b.WriteByte(c)
			}
		case inQuote || inBracket:
			b.WriteByte(c)
		case c == '-' && i+1 < len(s) && s[i+1] == '-':
			for i+1 < len(s) && s[i+1] != '\n' {
				i++
			}
		case c == '/' && i+1 < len(s) && s[i+1] == '*':
			for i+2 < len(s) && !(s[i+1] == '*' && s[i+2] == '/') {
				i++
			}
			i += 2
		default:
			b.WriteByte(c)
		}
	}
	return b.String()
}

// splitFoldTopAs returns the index of the AS keyword binding at the top level
// of s, or -1.
func splitFoldTopAs(s string) int {
	depth := 0
	inQuote := false
	inBracket := false
	for i := 0; i+2 <= len(s); i++ {
		switch s[i] {
		case '\'':
			if !inBracket {
				inQuote = !inQuote
			}
		case '[':
			if !inQuote {
				inBracket = true
			}
		case ']':
			if inBracket {
				if i+1 < len(s) && s[i+1] == ']' {
					i++
				} else {
					inBracket = false
				}
			}
		case '(':
			depth++
		case ')':
			depth--
		case 'a', 'A':
			if depth == 0 && !inQuote && !inBracket && strings.EqualFold(s[i:i+2], "as") {
				if i == 0 || !foldIdentOrBracketByte(s[i-1]) {
					if i+2 == len(s) || !foldIdentOrBracketByte(s[i+2]) {
						return i
					}
				}
			}
		}
	}
	return -1
}

// foldIdentOrBracketByte reports whether c binds to an identifier. Brackets
// count, so an "as" inside [as] is part of the identifier and not the cast's
// AS keyword.
func foldIdentOrBracketByte(c byte) bool {
	return isFoldIdentByte(c) || c == '[' || c == ']'
}

// collapseFoldAtoms removes parentheses wrapping a single atom: (1), (name).
func collapseFoldAtoms(out string) string {
	for i := 0; i < len(out); i++ {
		if out[i] != '(' {
			continue
		}
		if i > 0 && isFoldIdentByte(out[i-1]) && !foldPrecededByKeyword(out, i) {
			// a call parenthesis: f(x) is not the atom x
			continue
		}
		j := i + 1
		for j < len(out) && isFoldIdentByte(out[j]) {
			j++
		}
		if j > i+1 && j < len(out) && out[j] == ')' {
			out = out[:i] + out[i+1:j] + out[j+1:]
		}
	}
	return out
}

// foldPrecededByKeyword reports whether the identifier word ending right
// before position i is a T-SQL keyword. A keyword before "(" introduces an
// operand — the catalog wraps operands in parentheses — while an identifier
// before "(" is a function call, whose parentheses carry meaning.
func foldPrecededByKeyword(out string, i int) bool {
	j := i
	for j > 0 && out[j-1] >= 'a' && out[j-1] <= 'z' {
		j--
	}
	switch out[j:i] {
	// Only expression-level keywords introduce a wrapped operand; computed
	// columns admit no subqueries, so query-clause words stay out: a bracketed
	// identifier named after one would otherwise masquerade as a keyword
	// before call parens.
	case "case", "when", "then", "else", "end", "and", "or", "not", "in", "is",
		"like", "between":
		return true
	}
	return false
}

// collapseFoldGroups removes parentheses that wrap an operand whose own
// binding already orders it the same way: SQL Server wraps every operand, so
// (b*c) as the right operand of + and (a*b) as the left operand of + are
// noise, while (a+b) as the left operand of * is precedence and survives.
func collapseFoldGroups(out string) string {
	for {
		changed := false
		for i := 0; i < len(out); i++ {
			if out[i] != '(' {
				continue
			}
			j, ok := matchFoldParen(out, i)
			if !ok {
				continue
			}
			g := out[i+1 : j]
			pg := foldPrecedence(g)
			if pg == 0 {
				continue
			}
			pBefore, pAfter := 0, 0
			if i > 0 {
				pBefore = foldPrecByte(out[i-1])
			}
			if j+1 < len(out) {
				pAfter = foldPrecByte(out[j+1])
			}
			if (pAfter > 0 && pg >= pAfter) || (pBefore > 0 && pg > pBefore) {
				out = out[:i] + g + out[j+1:]
				changed = true
				break
			}
		}
		if !changed {
			return out
		}
	}
}

// matchFoldParen returns the index of the parenthesis closing the group that
// opens at i, skipping string literals.
func matchFoldParen(out string, i int) (int, bool) {
	depth := 0
	inBracket := false
	for j := i; j < len(out); j++ {
		switch out[j] {
		case '[':
			inBracket = true
		case ']':
			if inBracket {
				if j+1 < len(out) && out[j+1] == ']' {
					j++
				} else {
					inBracket = false
				}
			}
		case '\'':
			if inBracket {
				break
			}
			// a quote with no closing partner is a bare identifier byte
			// (bracket quoting was already dropped), not a literal start
			k := j + 1
			for k < len(out) && out[k] != '\'' {
				k++
			}
			if k == len(out) {
				break
			}
			j = k
		case '(':
			if inBracket {
				break
			}
			depth++
		case ')':
			if inBracket {
				break
			}
			depth--
			if depth == 0 {
				return j, true
			}
		}
	}
	return 0, false
}

func foldPrecByte(c byte) int {
	switch c {
	case '*', '/', '%':
		return 3
	case '+', '-':
		// + - and the bitwise ops form ONE left-associative precedence level
		// on this engine (live-probed: (5|2)&3=3, 1&2|4=4, 1&2^3=3, 2+1&4=0);
		// comparison binds looser than all of them.
		return 2
	case '&', '^', '|':
		return 2
	case '>', '<', '=':
		return 1
	}
	return 0
}

// foldPrecedence returns the lowest precedence of an operator binding at the
// top level of g — the precedence a parenthesized copy of g must keep.
func foldPrecedence(g string) int {
	prec := 0
	depth := 0
	for i := 0; i < len(g); i++ {
		switch g[i] {
		case '\'':
			for i++; i < len(g) && g[i] != '\''; i++ {
			}
		case '(':
			depth++
		case ')':
			depth--
		case '*', '/', '%', '+', '-', '&', '^', '|', '>', '<', '=':
			if depth == 0 && (prec == 0 || foldPrecByte(g[i]) < prec) {
				prec = foldPrecByte(g[i])
			}
		}
	}
	return prec
}

func isFoldIdentByte(c byte) bool {
	return c == '_' || c == '@' || c == '#' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '$' || c == '.'
}

// --- types -------------------------------------------------------------------

func compareType(declared *desired.Type, snap *engine.Snapshot, doc *desired.Document) (Delta, bool) {
	ref := ObjectRef{Schema: declared.Schema, Name: declared.Name, Kind: "type"}
	if strings.TrimSpace(declared.Name) == "" {
		reason := "type name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}
	// Nonsensical declarations are refused honestly: reason + comment SQL,
	// never a broken statement.
	var problems []string
	if strings.TrimSpace(declared.Base) == "" {
		problems = append(problems, "type "+declared.Name+": no base declared")
	}
	base := desired.ParameterizedType(declared.Base, declared.Length, doc)
	if base == "" && len(problems) == 0 {
		if strings.Contains(strings.TrimSpace(declared.Base), "(") {
			problems = append(problems, fmt.Sprintf("declared length %d is incompatible with parameterized base %s", declared.Length, declared.Base))
		} else {
			problems = append(problems, fmt.Sprintf("declared length %d is incompatible with base %s", declared.Length, declared.Base))
		}
	}
	if len(problems) > 0 {
		live := findType(snap, declared.Schema, declared.Name)
		reason := strings.Join(problems, "; ")
		if live == nil {
			reason = "type not found in the live database; " + reason
		}
		return Delta{
			Object: ref,
			Op:     OpAlter,
			Reason: reason,
			SQL:    "/* not realized: " + commentSafe(reason) + " */",
		}, true
	}

	live := findType(snap, declared.Schema, declared.Name)
	if live == nil {
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: "type not found in the live database",
			SQL:    "CREATE TYPE " + fmtTypeObject(ref) + " FROM " + base,
		}, true
	}

	if !strings.EqualFold(live.Base, base) {
		return Delta{
			Object: ref,
			Op:     OpDropRecreate,
			Reason: "base definition drifted: declared " + base + " vs live " + displayType(live.Base),
			SQL:    "DROP TYPE " + fmtTypeObject(ref) + ";\nCREATE TYPE " + fmtTypeObject(ref) + " FROM " + base,
		}, true
	}
	return Delta{}, false
}

func fmtTypeObject(ref ObjectRef) string { return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name) }

// --- sequences ----------------------------------------------------------------

// sequenceProblems returns a reason fragment for every nonsensical
// sequence declaration — facts that cannot hold together (min > max,
// missing or zero increment, start outside [min, max]). The sequence is never
// silently emitted in a broken form.
func sequenceProblems(s *desired.Sequence) []string {
	var bad []string
	if s.Increment == nil {
		bad = append(bad, "sequence "+s.Name+": increment is required")
	} else if *s.Increment == 0 {
		bad = append(bad, "sequence "+s.Name+": increment must not be zero")
	}
	if s.Minimum >= s.Maximum {
		bad = append(bad, "sequence "+s.Name+": minimum "+strconv.Itoa(s.Minimum)+" must be less than maximum "+strconv.Itoa(s.Maximum))
	}
	if s.Minimum <= s.Maximum && (s.Start < s.Minimum || s.Start > s.Maximum) {
		bad = append(bad, "sequence "+s.Name+": start "+strconv.Itoa(s.Start)+" is outside ["+strconv.Itoa(s.Minimum)+", "+strconv.Itoa(s.Maximum)+"]")
	}
	return bad
}

func compareSequence(declared *desired.Sequence, snap *engine.Snapshot, doc *desired.Document) (Delta, bool) {
	ref := ObjectRef{Schema: declared.Schema, Name: declared.Name, Kind: "sequence"}

	if strings.TrimSpace(declared.Name) == "" {
		reason := "sequence name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	if problems := sequenceProblems(declared); len(problems) > 0 {
		reason := strings.Join(problems, "; ")
		live := findSequence(snap, declared.Schema, declared.Name)
		if live == nil {
			reason = "sequence not found in the live database; " + reason
		}
		// Never emit invalid SQL for a nonsensical declaration.
		return Delta{
			Object: ref,
			Op:     OpAlter,
			Reason: reason,
			SQL:    "/* not realized: " + commentSafe(reason) + " */",
		}, true
	}

	// The declared type resolves to its canonical base before anything is
	// emitted: an alias is its base, and an unqualified alias in an AS
	// clause would bind to the applying login's default schema rather than
	// the declaration's.
	canonical := ""
	declaredFolded := ""
	if declared.DataType != nil {
		var ok bool
		canonical, ok = desired.CanonicalSequenceType(doc, *declared.DataType)
		if !ok {
			reason := "sequence \"" + declared.Name + "\": data_type \"" + *declared.DataType + "\" is not a supported sequence type"
			return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
		}
		declaredFolded = foldSeqType(canonical)
		if problem := sequenceTypeBoundsProblem(declared, declaredFolded); problem != "" {
			return Delta{Object: ref, Op: OpAlter, Reason: "sequence \"" + declared.Name + "\": " + problem, SQL: "/* not realized: " + commentSafe(problem) + " */"}, true
		}
	}

	live := findSequence(snap, declared.Schema, declared.Name)
	if live == nil {
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: "sequence not found in the live database",
			SQL:    sequenceDefinition(ref, declared, canonical),
		}, true
	}

	startDrift := int64(declared.Start) != live.Start
	incrementDrift := int64(*declared.Increment) != live.Increment
	minDrift := int64(declared.Minimum) != live.Min
	maxDrift := int64(declared.Maximum) != live.Max
	cycleDrift := live.Cycle != declared.Cycle

	typeDrift := declaredFolded != "" && declaredFolded != foldSeqType(live.DataType)

	// The live allocation state, named in every refusal: a type or bounds
	// change is judged against what the sequence has actually issued.
	state := "allocation state unattested"
	if live.CurrentValue != nil {
		state = "last issued value " + strconv.FormatInt(*live.CurrentValue, 10)
	}

	var drifts []string
	if startDrift {
		drifts = append(drifts, "start "+strconv.Itoa(declared.Start)+" vs live "+strconv.FormatInt(live.Start, 10))
	}
	if incrementDrift {
		drifts = append(drifts, "increment "+strconv.Itoa(*declared.Increment)+" vs live "+strconv.FormatInt(live.Increment, 10))
	}
	if minDrift {
		drifts = append(drifts, "min "+strconv.Itoa(declared.Minimum)+" vs live "+strconv.FormatInt(live.Min, 10))
	}
	if maxDrift {
		drifts = append(drifts, "max "+strconv.Itoa(declared.Maximum)+" vs live "+strconv.FormatInt(live.Max, 10))
	}
	if cycleDrift {
		drifts = append(drifts, fmt.Sprintf("cycle %t vs live %t", declared.Cycle, live.Cycle))
	}
	if typeDrift {
		drifts = append(drifts, "data type drifted: declared "+declaredFolded+" vs live "+foldSeqType(live.DataType))
	}
	if len(drifts) == 0 {
		return Delta{}, false
	}

	// Only the facts an ALTER SEQUENCE can carry become an ALTER, which
	// leaves the allocation state — the last issued value and the next
	// allocation — untouched. A type or start change forces a drop and
	// re-create, and SQL Server cannot carry allocation state across it:
	// ALTER SEQUENCE accepts neither AS nor START WITH, RESTART WITH
	// rewrites the start value, and a sequence that has never issued is
	// indistinguishable from one that issued exactly once (its current
	// value equals its start value), so preservation cannot be proved.
	// Refuse, naming the sequence and its state, rather than restart an
	// issued sequence or fake preservation.
	if typeDrift || startDrift {
		fact := "start value"
		if typeDrift {
			fact = "data type"
		}
		reason := "sequence \"" + declared.Name + "\": " + strings.Join(drifts, "; ") + "; the declared " + fact + " change requires a drop and re-create, which cannot preserve the sequence's allocation state (live " + state + ") — refusing instead of restarting an issued sequence"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	// SQL Server rejects a bounds ALTER that would leave the live allocation
	// state outside the new bounds, so a bounds change excluding the issued
	// state is refused, naming that state, rather than published as SQL that
	// fails at apply.
	if live.CurrentValue != nil && (*live.CurrentValue < int64(declared.Minimum) || *live.CurrentValue > int64(declared.Maximum)) {
		reason := "sequence \"" + declared.Name + "\": " + strings.Join(drifts, "; ") + "; the declared bounds exclude the live " + state + ", which SQL Server rejects — refusing instead of publishing an unexecutable ALTER"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	// An omitted type inherits the live type, so bounds the live type
	// cannot hold would fail at apply (SQL Server Msg 11708); they refuse
	// too, naming the live type and the offending bounds.
	if declared.DataType == nil && (minDrift || maxDrift) && foldSeqType(live.DataType) != "" {
		lo, hi := sequenceTypeRange(foldSeqType(live.DataType))
		if int64(declared.Minimum) < lo || int64(declared.Maximum) > hi {
			reason := "sequence \"" + declared.Name + "\": " + strings.Join(drifts, "; ") + "; the declared bounds fall outside the range the live " + foldSeqType(live.DataType) + " sequence can hold"
			return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
		}
	}

	var opts []string
	if incrementDrift {
		opts = append(opts, "INCREMENT BY "+strconv.Itoa(*declared.Increment))
	}
	if minDrift {
		opts = append(opts, "MINVALUE "+strconv.Itoa(declared.Minimum))
	}
	if maxDrift {
		opts = append(opts, "MAXVALUE "+strconv.Itoa(declared.Maximum))
	}
	if cycleDrift {
		if declared.Cycle {
			opts = append(opts, "CYCLE")
		} else {
			opts = append(opts, "NO CYCLE")
		}
	}
	return Delta{
		Object: ref,
		Op:     OpAlter,
		Reason: strings.Join(drifts, "; "),
		SQL:    "ALTER SEQUENCE " + fmtSequence(ref) + " " + strings.Join(opts, " "),
	}, true
}

// foldSeqType normalizes a sequence data type for comparison: lower case
// with no spaces, numeric folded to decimal (the catalog attests either
// spelling for the same type), and a bare decimal/numeric expanded to the
// default form the catalog's own rendering collapses — "decimal(18,0)" is
// displayed as bare "decimal" — so declared and catalog forms compare
// equal without faking drift.
func foldSeqType(s string) string {
	trimmed := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(s), " ", ""))
	open := strings.Index(trimmed, "(")
	if open == -1 {
		if trimmed == "decimal" || trimmed == "numeric" {
			return "decimal(18,0)"
		}
		return trimmed
	}
	base := trimmed[:open]
	if base == "numeric" {
		base = "decimal"
	}
	return base + "(" + strings.TrimSuffix(trimmed[open+1:], ")") + ")"
}

// sequenceTypeBoundsProblem names a declared fact the resolved sequence type
// cannot hold: a decimal precision beyond SQL Server's maximum, or bounds
// outside the type's own value range. The empty string means the type holds
// everything the declaration asks of it.
func sequenceTypeBoundsProblem(s *desired.Sequence, folded string) string {
	if strings.HasPrefix(folded, "decimal(") {
		params := strings.TrimSuffix(strings.TrimPrefix(folded, "decimal("), ")")
		precision, _ := strconv.Atoi(strings.TrimSpace(params[:strings.Index(params, ",")]))
		if precision > 38 {
			return "data_type " + folded + " exceeds the maximum precision SQL Server allows (38)"
		}
	}
	lo, hi := sequenceTypeRange(folded)
	if int64(s.Minimum) < lo || int64(s.Maximum) > hi {
		return "minimum " + strconv.Itoa(s.Minimum) + " and maximum " + strconv.Itoa(s.Maximum) + " fall outside the range a " + folded + " sequence can hold"
	}
	return ""
}

// sequenceTypeRange returns the inclusive value bounds a folded sequence
// type can hold. The canonical resolved form is always one of the shapes
// below, so the range is total.
func sequenceTypeRange(folded string) (lo, hi int64) {
	switch folded {
	case "tinyint":
		return 0, 255
	case "smallint":
		return -32768, 32767
	case "int":
		return math.MinInt32, math.MaxInt32
	case "bigint":
		return math.MinInt64, math.MaxInt64
	}
	const prefix = "decimal("
	if !strings.HasPrefix(folded, prefix) {
		return math.MinInt64, math.MaxInt64
	}
	params := strings.TrimSuffix(strings.TrimPrefix(folded, prefix), ")")
	prec := params
	if comma := strings.Index(params, ","); comma != -1 {
		prec = params[:comma]
	}
	precision, _ := strconv.Atoi(strings.TrimSpace(prec))
	if precision >= 19 {
		return math.MinInt64, math.MaxInt64
	}
	bound := int64(1)
	for i := 0; i < precision; i++ {
		bound *= 10
	}
	return -(bound - 1), bound - 1
}

func fmtSequence(ref ObjectRef) string { return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name) }

func sequenceDefinition(ref ObjectRef, declared *desired.Sequence, asType string) string {
	cycle := "NO CYCLE"
	if declared.Cycle {
		cycle = "CYCLE"
	}
	// The AS clause carries the declaration's data type when declared; an
	// omitted type is left to SQL Server's default rather than fabricated.
	as := ""
	if strings.TrimSpace(asType) != "" {
		as = " AS " + strings.TrimSpace(asType)
	}
	return fmt.Sprintf("CREATE SEQUENCE %s%s START WITH %d INCREMENT BY %d MINVALUE %d MAXVALUE %d %s",
		fmtSequence(ref), as,
		declared.Start, *declared.Increment, declared.Minimum, declared.Maximum, cycle)
}
