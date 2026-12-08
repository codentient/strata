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
//   - Facts the declaration cannot carry (collation, seed/increment,
//     PERSISTED, index filter/direction, owner schema, the result type of a
//     computed column, sequence data type) cannot drift — the declared side
//     simply has no fact to compare against. They are never invented and
//     never flagged.
//   - A declared base that already carries parameters (e.g. "decimal(18,2)")
//     is emitted as-is; a declared `length` on top of it is incompatible and
//     is flagged in the delta reason rather than silently dropped.
//   - Delta order is kind-grouped (tables, then types, then sequences) —
//     per-kind declaration order is preserved within each group.
package sqlserver

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
)

// Op is the kind of operation a delta's emitted statements perform. A delta
// whose only content is a refusal carries OpAlter — the planner sees the
// reason and refuses the plan; Op describes what IS emitted, not what the
// comparison wants to do.
type Op string

const (
	OpCreate       Op = "create"        // the declared object is missing live
	OpAdd          Op = "add"           // only adds are emitted
	OpAlter        Op = "alter"         // existing object with drifting facts
	OpDropRecreate Op = "drop-recreate" // some fact requires drop and re-create
)

// ObjectRef identifies one compared object: schema-qualified.
type ObjectRef struct {
	Schema string
	Name   string
	Kind   string // "table", "index", "type", "sequence"
}

func (o ObjectRef) String() string { return o.Schema + "." + o.Name }

// Delta is the computed drift for one structural object.
type Delta struct {
	Object ObjectRef
	Op     Op
	Reason string
	SQL    string
}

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
	schema := doc.DefaultSchema
	out := []Delta{}

	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		if d, ok := compareTable(schema, t, snap, doc); ok {
			out = append(out, d)
		}
	}
	for _, ty := range doc.Types {
		if ty == nil {
			continue
		}
		if d, ok := compareType(schema, ty, snap, doc); ok {
			out = append(out, d)
		}
	}
	for _, q := range doc.Sequences {
		if q == nil {
			continue
		}
		if d, ok := compareSequence(schema, q, snap); ok {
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

func compareTable(defaultSchema string, declared *desired.Table, snap *engine.Snapshot, doc *desired.Document) (Delta, bool) {
	ref := ObjectRef{Schema: defaultSchema, Name: declared.Name, Kind: "table"}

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

	live := findTable(snap, defaultSchema, declared.Name)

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
			bad = append(bad, columnProblems(c, doc)...)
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
		liveCol := findColumn(snap, defaultSchema, declared.Name, c.Name)
		if liveCol == nil {
			problems := columnProblems(c, doc)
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
		// Identity/computed/sparse cannot be altered in place — drop and add.
		// An identity column cannot be re-ALTERed in place for ANY fact drift
		// (type, nullability, ...), so identity-declared columns take the same
		// path rather than an in-place ALTER that SQL Server would reject.
		if c.Identity != liveCol.IsIdentity || c.Computed != liveCol.ComputedExpression || c.Sparse != liveCol.Sparse || (c.Identity && len(drifts) > 0) {
			stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" DROP COLUMN "+quoteIdent(c.Name))
			stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" ADD "+columnDefinition(c, doc))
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
		stmts = append(stmts, "ALTER TABLE "+fmtTable(ref)+" ALTER COLUMN "+quoteIdent(c.Name)+" "+declaredType(c, doc)+" "+nullClause(c.Null))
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
		if !strings.EqualFold(col.Schema, defaultSchema) || !strings.EqualFold(col.Table, declared.Name) {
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
		liveIx := findIndex(snap, defaultSchema, declared.Name, ix.Name)
		if liveIx == nil {
			reasons = append(reasons, fmt.Sprintf("index %s missing", ix.Name))
			stmts = append(stmts, indexDefinition(ref, ix))
			anyAdd = true
			continue
		}
		if drifts := indexDrifts(ix, liveIx); len(drifts) > 0 {
			reasons = append(reasons, fmt.Sprintf("index %s drifted: %s", ix.Name, strings.Join(drifts, "; ")))
			stmts = append(stmts, dropIndexStatement(ref, ix.Name))
			stmts = append(stmts, indexDefinition(ref, ix))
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
	// SQL Server grammar: a computed column is "name AS expression" — it has
	// no data type, no nullability, no identity, no sparse (a computed
	// column cannot be SPARSE per docs, and cannot be IDENTITY).
	if c.Computed != "" {
		return quoteIdent(c.Name) + " AS " + c.Computed
	}
	parts := []string{quoteIdent(c.Name), declaredType(c, doc)}
	// Sparse columns cannot carry IDENTITY and must be nullable. A sparse
	// column must be nullable by construction — callers refuse (comment-only)
	// a sparse column with Null=false before this function is reached.
	if c.Sparse {
		parts = append(parts, "SPARSE")
		return strings.Join(parts, " ")
	}
	if c.Identity {
		parts = append(parts, "IDENTITY")
	}
	if !c.Null {
		parts = append(parts, "NOT NULL")
	}
	return strings.Join(parts, " ")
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
	for _, c := range ix.Columns {
		keyCols = append(keyCols, quoteIdent(c))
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
	return def
}

func dropIndexStatement(ref ObjectRef, name string) string {
	return "DROP INDEX " + quoteIdent(name) + " ON " + fmtTable(ref)
}

// columnProblems returns a reason fragment for every nonsensical declaration
// on a column — facts that cannot both hold given SQL Server's rules. The
// declaration is never silently emitted in a broken form.
func columnProblems(c *desired.Column, doc *desired.Document) []string {
	var bad []string
	if c.Computed != "" {
		// Computed columns have no data type in the declaration and cannot be
		// SPARSE or IDENTITY; NOT NULL requires PERSISTED, which the
		// declaration cannot carry. Type/length are likewise uncarried facts.
		if c.Identity {
			bad = append(bad, "column "+c.Name+": computed column cannot be identity")
		}
		if c.Sparse {
			bad = append(bad, "column "+c.Name+": computed column cannot be sparse")
		}
		if !c.Null {
			bad = append(bad, "column "+c.Name+": computed column cannot be NOT NULL (the declaration carries no PERSISTED)")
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
// the declaration cannot carry (collation, seed/increment, persistence) are
// never flagged — the declaration simply has no fact to compare.
func columnDrifts(declared *desired.Column, live *engine.ColumnRecord, doc *desired.Document) []string {
	var drifts []string
	drifts = append(drifts, columnProblems(declared, doc)...)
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
	if declared.Computed != live.ComputedExpression {
		drifts = append(drifts, "computed expression "+quoteOrEmpty(declared.Computed)+" vs live "+quoteOrEmpty(live.ComputedExpression))
	}
	if declared.Sparse != live.Sparse {
		drifts = append(drifts, fmt.Sprintf("sparse %t vs live %t", declared.Sparse, live.Sparse))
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

// --- types -------------------------------------------------------------------

func compareType(defaultSchema string, declared *desired.Type, snap *engine.Snapshot, doc *desired.Document) (Delta, bool) {
	ref := ObjectRef{Schema: defaultSchema, Name: declared.Name, Kind: "type"}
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
		live := findType(snap, defaultSchema, declared.Name)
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

	live := findType(snap, defaultSchema, declared.Name)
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
// increment == 0, start outside [min, max]). The sequence is never
// silently emitted in a broken form.
func sequenceProblems(s *desired.Sequence) []string {
	var bad []string
	if s.Increment == 0 {
		bad = append(bad, "sequence "+s.Name+": increment must not be zero")
	}
	if s.Minimum > s.Maximum {
		bad = append(bad, "sequence "+s.Name+": minimum "+strconv.Itoa(s.Minimum)+" exceeds maximum "+strconv.Itoa(s.Maximum))
	}
	if s.Minimum <= s.Maximum && (s.Start < s.Minimum || s.Start > s.Maximum) {
		bad = append(bad, "sequence "+s.Name+": start "+strconv.Itoa(s.Start)+" is outside ["+strconv.Itoa(s.Minimum)+", "+strconv.Itoa(s.Maximum)+"]")
	}
	return bad
}

func compareSequence(defaultSchema string, declared *desired.Sequence, snap *engine.Snapshot) (Delta, bool) {
	ref := ObjectRef{Schema: defaultSchema, Name: declared.Name, Kind: "sequence"}

	if strings.TrimSpace(declared.Name) == "" {
		reason := "sequence name is required"
		return Delta{Object: ref, Op: OpAlter, Reason: reason, SQL: "/* not realized: " + commentSafe(reason) + " */"}, true
	}

	if problems := sequenceProblems(declared); len(problems) > 0 {
		reason := strings.Join(problems, "; ")
		live := findSequence(snap, defaultSchema, declared.Name)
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

	live := findSequence(snap, defaultSchema, declared.Name)
	if live == nil {
		return Delta{
			Object: ref,
			Op:     OpCreate,
			Reason: "sequence not found in the live database",
			SQL:    sequenceDefinition(ref, declared),
		}, true
	}

	var drifts []string
	if int64(declared.Start) != live.Start {
		drifts = append(drifts, "start "+strconv.Itoa(declared.Start)+" vs live "+strconv.FormatInt(live.Start, 10))
	}
	if int64(declared.Increment) != live.Increment {
		drifts = append(drifts, "increment "+strconv.Itoa(declared.Increment)+" vs live "+strconv.FormatInt(live.Increment, 10))
	}
	if int64(declared.Minimum) != live.Min {
		drifts = append(drifts, "min "+strconv.Itoa(declared.Minimum)+" vs live "+strconv.FormatInt(live.Min, 10))
	}
	if int64(declared.Maximum) != live.Max {
		drifts = append(drifts, "max "+strconv.Itoa(declared.Maximum)+" vs live "+strconv.FormatInt(live.Max, 10))
	}
	if live.Cycle != declared.Cycle {
		drifts = append(drifts, fmt.Sprintf("cycle %t vs live %t", declared.Cycle, live.Cycle))
	}
	if len(drifts) == 0 {
		return Delta{}, false
	}
	return Delta{
		Object: ref,
		Op:     OpDropRecreate,
		Reason: strings.Join(drifts, "; "),
		SQL:    "DROP SEQUENCE " + fmtSequence(ref) + ";\n" + sequenceDefinition(ref, declared),
	}, true
}

func fmtSequence(ref ObjectRef) string { return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name) }

func sequenceDefinition(ref ObjectRef, declared *desired.Sequence) string {
	cycle := "NO CYCLE"
	if declared.Cycle {
		cycle = "CYCLE"
	}
	// The declaration carries no data type for the sequence, so the AS clause
	// is omitted rather than fabricated — SQL Server chooses the default,
	// which is the honest answer for an unasserted fact.
	return fmt.Sprintf("CREATE SEQUENCE %s START WITH %d INCREMENT BY %d MINVALUE %d MAXVALUE %d %s",
		fmtSequence(ref),
		declared.Start, declared.Increment, declared.Minimum, declared.Maximum, cycle)
}
