// Package plan is the dependency-ordered plan renderer: it composes the
// comparison layer's deltas, resolves the declared dependency graph, and
// renders the GO-separated payload. It owns ordering and rendering only —
// comparisons live behind the SQL Server engine — and it never emits SQL the
// comparison layers refused.
package plan

import (
	"fmt"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/sqlserver"
)

// RefusalError names a refused plan. The CLI prints it and exits non-zero;
// no artifact is written and no batch is executed.
type RefusalError struct {
	Reason string
}

func (e *RefusalError) Error() string { return e.Reason }

// StepPhase identifies the role a step plays in the plan. Auxiliary steps
// are the once-per-plan teardown/restore of dependents forced by a change;
// primary steps are the comparison layer's deltas; removed steps drop a
// live-only dependent that is no longer declared.
type StepPhase string

const (
	PhasePrimary  StepPhase = "primary"
	PhaseTeardown StepPhase = "teardown"
	PhaseRestore  StepPhase = "restore"
	PhaseRemoved  StepPhase = "removed"
)

// Step is one object-boundary batch of SQL — the unit of the rendered plan.
type Step struct {
	Object      sqlserver.ObjectRef
	SQL         string
	Reason      string
	Phase       StepPhase
	Destructive bool
}

// Rendered is a fully ordered, GO-separated plan. The Payload carries one
// GO separator per object boundary — never between statements of one object.
type Rendered struct {
	Steps       []Step
	Payload     string
	Skipped     []sqlserver.SkippedSynonym
	Destructive bool
}

// qualifiedKey is the case-insensitive (schema, name) identity key: the
// comparison layer matches declared objects against live ones by their
// declared schema, so a live object in another schema whose name happens to
// match a declaration is a different object, never its counterpart.
func qualifiedKey(schema, name string) string {
	return strings.ToLower(strings.TrimSpace(schema)) + "." + strings.ToLower(strings.TrimSpace(name))
}

// declaredSchemaOf resolves a declared object's schema the way the parser
// does: an omitted schema is the file's default schema.
func declaredSchemaOf(schema, defaultSchema string) string {
	if s := strings.TrimSpace(schema); s != "" {
		return s
	}
	return strings.TrimSpace(defaultSchema)
}

// declaredName returns the declared counterpart's name when the live object
// has one, else the live name — the restore ref is the declared object's
// identity, not the live record's.
func declaredName(obj liveObject) string {
	if obj.vDecl != nil {
		return obj.vDecl.Name
	}
	if obj.pDecl != nil {
		return obj.pDecl.Name
	}
	if obj.fDecl != nil {
		return obj.fDecl.Name
	}
	if obj.tDecl != nil {
		return obj.tDecl.Name
	}
	if obj.dDecl != nil {
		return obj.dDecl.Name
	}
	return obj.name
}

// liveObject is one live procedural object (view, procedure, function, or
// trigger) with its declared counterpart and drift delta, so the planner can
// tell a dependent that is unchanged apart from one that drifted apart from
// one that is not declared at all.
type liveObject struct {
	kind          string // declared kind: "view" | "procedure" | "function" | "trigger" | "ddl_trigger"
	liveKind      string // live kind: "view" | "procedure" | "function" | "trigger" | "ddl_trigger" (drives the DROP)
	name          string
	schema        string
	defaultSchema string // the file's default schema — the declared object's schema
	pDecl         *desired.Procedure
	fDecl         *desired.Function
	tDecl         *desired.Trigger
	dDecl         *desired.Trigger
	vDecl         *desired.View
	settings      []string
	driftIdx      int // index into deltas of the drift delta, or -1
}

func (o liveObject) declared() bool {
	return o.vDecl != nil || o.pDecl != nil || o.fDecl != nil || o.tDecl != nil || o.dDecl != nil
}

// declaredSchema returns the declared counterpart's resolved schema — the
// identity the restore re-creates under — falling back to the file's default
// schema when the object has no declared counterpart.
func (o liveObject) declaredSchema(defaultSchema string) string {
	switch {
	case o.vDecl != nil:
		return declaredSchemaOf(o.vDecl.Schema, defaultSchema)
	case o.pDecl != nil:
		return declaredSchemaOf(o.pDecl.Schema, defaultSchema)
	case o.fDecl != nil:
		return declaredSchemaOf(o.fDecl.Schema, defaultSchema)
	case o.tDecl != nil:
		return declaredSchemaOf(o.tDecl.Schema, defaultSchema)
	default:
		return strings.TrimSpace(defaultSchema)
	}
}

// Render composes the comparison layer's deltas into an ordered, renderable
// plan. It refuses the whole plan on a synonym blocker, on any delta that
// carries a refusal fragment (a "/* not realized" comment), or when the
// declared dependency graph cannot be ordered.
func Render(doc *desired.Document, snap *engine.Snapshot, deltas []sqlserver.Delta, synonym sqlserver.SynonymResult) (*Rendered, error) {
	// Phase 0 — refusals. The first refusal wins: the CLI names exactly one
	// actionable reason before anything is rendered.
	if doc == nil {
		return nil, &RefusalError{Reason: "desired-state document is nil"}
	}
	if synonym.Blocker != nil {
		return nil, &RefusalError{Reason: synonym.Blocker.Reason}
	}
	for _, d := range deltas {
		upper := strings.ToUpper(d.SQL)
		if strings.Contains(upper, "/* NOT REALIZED") || strings.Contains(upper, "/* REFUSED") {
			return nil, &RefusalError{Reason: d.Reason}
		}
	}
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		return nil, &RefusalError{Reason: "default_schema is required"}
	}

	// A signed routine cannot be changed in place: ALTER or CREATE OR ALTER
	// removes its signature and the permissions it supplied. Refuse before
	// rendering anything.
	if snap != nil {
		for _, r := range snap.Routines {
			if !r.Signed {
				continue
			}
			for _, d := range deltas {
				if !strings.EqualFold(strings.TrimSpace(d.Object.Schema), strings.TrimSpace(r.Schema)) ||
					!strings.EqualFold(strings.TrimSpace(d.Object.Name), strings.TrimSpace(r.Name)) {
					continue
				}
				// Only a routine-kind delta can touch the signed module — a
				// view or trigger delta with a matching name never modifies it.
				// Kind-mismatched deltas (e.g. a kind-drifted procedure whose
				// SQL drops the signed function) still touch the module and refuse.
				deltaKind := strings.ToLower(strings.TrimSpace(d.Object.Kind))
				if deltaKind != "procedure" && deltaKind != "function" {
					continue
				}
				// Any operation that rewrites the definition — an ALTER, a
				// CREATE OR ALTER, or a drop-and-recreate (kind drift) — drops
				// the signature. The snapshot carries only a Signed flag, not
				// the certificate, so the plan cannot re-sign it: refuse rather
				// than silently lose the permissions the signature supplied.
				if d.Op == sqlserver.OpAlter || d.Op == sqlserver.OpDropRecreate || strings.Contains(strings.ToUpper(d.SQL), "CREATE OR ALTER") {
					return nil, &RefusalError{Reason: fmt.Sprintf("module %s.%s is signed — changes to signed modules are refused because the plan cannot preserve its signature", r.Schema, r.Name)}
				}
			}
		}
	}

	// Teardown trigger: a table delta that drops a column. Any opaque body
	// might reference the dropped column, so every live procedural object is
	// torn down once, before the change, and restored after it. The bracket
	// check happens on bracket-stripped SQL — a bracket-quoted identifier
	// that merely contains the phrase (e.g. a column named "drop column [x")
	// must not fire the trigger.
	teardownTrigger := false
	for _, d := range deltas {
		if d.Object.Kind == "table" && strings.Contains(strings.ToUpper(stripBracketQuoted(d.SQL)), "DROP COLUMN") {
			teardownTrigger = true
			break
		}
	}

	// Live procedural objects are the dependents. Declared ones restore to
	// their declared definition; live-only ones are dropped by their own
	// delta; unchanged declared ones are never primary deltas.
	defaultSchema := strings.TrimSpace(doc.DefaultSchema)
	declaredViews := map[string]*desired.View{}
	for _, v := range doc.Views {
		if v != nil && strings.TrimSpace(v.Name) != "" {
			declaredViews[qualifiedKey(declaredSchemaOf(v.Schema, defaultSchema), v.Name)] = v
		}
	}
	declaredProcs := map[string]*desired.Procedure{}
	for _, p := range doc.Procedures {
		if p != nil && strings.TrimSpace(p.Name) != "" {
			declaredProcs[qualifiedKey(declaredSchemaOf(p.Schema, defaultSchema), p.Name)] = p
		}
	}
	declaredFuncs := map[string]*desired.Function{}
	for _, f := range doc.Functions {
		if f != nil && strings.TrimSpace(f.Name) != "" {
			declaredFuncs[qualifiedKey(declaredSchemaOf(f.Schema, defaultSchema), f.Name)] = f
		}
	}
	// DML triggers match their live counterpart under the qualified
	// (schema, name) identity; the by-name index exists only for the
	// cross-kind rule — a live DDL trigger matching a declared DML trigger
	// by name, which carries no schema of its own.
	declaredTriggers := map[string]*desired.Trigger{}
	declaredTriggersByName := map[string]*desired.Trigger{}
	for _, t := range doc.Triggers {
		if t != nil && strings.TrimSpace(t.Name) != "" {
			declaredTriggers[qualifiedKey(declaredSchemaOf(t.Schema, defaultSchema), t.Name)] = t
			declaredTriggersByName[strings.ToLower(strings.TrimSpace(t.Name))] = t
		}
	}
	declaredDDLTriggers := map[string]*desired.Trigger{}
	for _, t := range doc.DDLTriggers {
		if t != nil && strings.TrimSpace(t.Name) != "" {
			declaredDDLTriggers[strings.ToLower(strings.TrimSpace(t.Name))] = t
		}
	}

	findDriftDelta := func(kind, schema, name string) int {
		for i, d := range deltas {
			if d.Object.Kind != kind {
				continue
			}
			if strings.EqualFold(strings.TrimSpace(d.Object.Schema), strings.TrimSpace(schema)) &&
				strings.EqualFold(strings.TrimSpace(d.Object.Name), strings.TrimSpace(name)) {
				return i
			}
		}
		return -1
	}

	var live []liveObject
	if snap != nil {
		for _, v := range snap.Views {
			obj := liveObject{
				kind:          "view",
				liveKind:      "view",
				name:          v.Name,
				schema:        v.Schema,
				defaultSchema: defaultSchema,
				driftIdx:      -1,
			}
			obj.vDecl = declaredViews[qualifiedKey(v.Schema, v.Name)]
			if obj.vDecl != nil {
				// The delta carries the declared name and kind — even on a kind
				// drift — so match on the declared counterpart.
				obj.driftIdx = findDriftDelta("view", declaredSchemaOf(obj.vDecl.Schema, defaultSchema), obj.vDecl.Name)
			}
			live = append(live, obj)
		}
		for _, r := range snap.Routines {
			liveKind := strings.ToLower(r.Kind) // "procedure" | "function"
			obj := liveObject{
				kind:          liveKind, // default: the live kind until declared below
				liveKind:      liveKind,
				name:          r.Name,
				schema:        r.Schema,
				settings:      r.Settings,
				defaultSchema: defaultSchema,
				driftIdx:      -1,
			}
			qk := qualifiedKey(r.Schema, r.Name)
			obj.pDecl = declaredProcs[qk]
			obj.fDecl = declaredFuncs[qk]
			if obj.pDecl != nil || obj.fDecl != nil {
				// The declared kind drives the graph and the step's ObjectRef;
				// the live kind still drives the DROP — a kind drift restores
				// the declared function from a live procedure.
				declaredName := r.Name
				declaredSchema := declaredSchemaOf(r.Schema, defaultSchema)
				declaredKind := liveKind
				if obj.pDecl != nil {
					declaredName = obj.pDecl.Name
					declaredSchema = declaredSchemaOf(obj.pDecl.Schema, defaultSchema)
					declaredKind = "procedure"
				} else {
					declaredName = obj.fDecl.Name
					declaredSchema = declaredSchemaOf(obj.fDecl.Schema, defaultSchema)
					declaredKind = "function"
				}
				obj.kind = declaredKind
				obj.driftIdx = findDriftDelta(declaredKind, declaredSchema, declaredName)
			}
			live = append(live, obj)
		}
		for _, t := range snap.Triggers {
			liveKind := strings.ToLower(t.Kind) // "dml" | "ddl"
			nameKey := strings.ToLower(strings.TrimSpace(t.Name))
			obj := liveObject{
				kind:          "trigger",
				liveKind:      "trigger",
				name:          t.Name,
				schema:        t.Schema,
				defaultSchema: defaultSchema,
				driftIdx:      -1,
			}
			if liveKind == "ddl" {
				obj.kind = "ddl_trigger"
				obj.liveKind = "ddl_trigger"
			}
			// Kind drift and schema identity are handled exactly like the
			// comparison layer: a live DML trigger matches a declared DML
			// trigger under the qualified (schema, name) identity; DDL
			// triggers are schema-free and match by name, across kinds.
			if liveKind == "ddl" {
				// A live DDL trigger — DDL triggers are schema-free — match
				// both declaration maps: the DML map by name (the
				// cross-kind rule), the DDL map by name alone.
				obj.dDecl = declaredDDLTriggers[nameKey]
				obj.tDecl = declaredTriggersByName[nameKey]
			} else {
				// A live DML trigger — the declared DML counterpart matches
				// under the qualified (schema, name) identity; a declared DDL
				// counterpart matches by name (the comparison layer's
				// kind-drift rule).
				obj.tDecl = declaredTriggers[qualifiedKey(t.Schema, t.Name)]
				obj.dDecl = declaredDDLTriggers[nameKey]
			}
			if obj.tDecl != nil || obj.dDecl != nil {
				// The delta carries the declared name and kind — even on a kind
				// drift — so match on the declared counterpart. The matched
				// ref kind is the declared counterpart's kind; a double
				// declaration of the same name is refused below.
				declaredName := t.Name
				declaredSchema := ""
				if obj.tDecl != nil {
					declaredName = obj.tDecl.Name
					declaredSchema = declaredSchemaOf(obj.tDecl.Schema, defaultSchema)
					obj.kind = "trigger"
				} else {
					declaredName = obj.dDecl.Name
					declaredSchema = ""
					obj.kind = "ddl_trigger"
				}
				obj.driftIdx = findDriftDelta(obj.kind, declaredSchema, declaredName)
			}
			live = append(live, obj)
		}
	}

	// A live trigger matching both declaration maps — the file declares the
	// same name as both a DML and a DDL trigger — is not renderable: the
	// restore would re-create only one of the two. Refuse loudly.
	for _, obj := range live {
		if obj.tDecl != nil && obj.dDecl != nil {
			return nil, &RefusalError{Reason: fmt.Sprintf("live trigger %q is declared as both a DML and a DDL trigger — not renderable", obj.name)}
		}
	}

	// Trigger headers must realize the planned operation: a body whose
	// CREATE/ALTER header disagrees with the declared name, parent, or
	// scope, with the live catalog parent, or with the verb the plan needs
	// refuses before any artifact or publication record is written.
	if reason := sqlserver.AttestTriggers(doc, snap, deltas, teardownTrigger); reason != "" {
		return nil, &RefusalError{Reason: reason}
	}

	// A dependent teardown that would tear down a signed module loses its
	// signature permanently — the snapshot carries only a Signed flag, not
	// the certificate needed to re-sign it. Refuse before rendering.
	if teardownTrigger && snap != nil {
		for _, obj := range live {
			if obj.liveKind != "procedure" && obj.liveKind != "function" {
				continue
			}
			if isSignedRoutine(snap, obj.schema, obj.name) {
				return nil, &RefusalError{Reason: fmt.Sprintf("module %s.%s is signed — the dependency teardown would drop its signature, which the plan cannot preserve", obj.schema, obj.name)}
			}
		}
	}

	// Assemble the teardown/restore set, once per plan.
	eliminated := map[int]bool{}
	var teardownSteps []Step
	var restoreSteps []Step
	var removedSteps []Step

	if teardownTrigger {
		for _, obj := range live {
			// The teardown/removed step ref carries the LIVE kind — the object
			// actually dropped; the restore ref carries the DECLARED kind — the
			// object actually restored. The graph keys off the ref kind, so a
			// kind-drift restore of a function orders as a function.
			liveRef := sqlserver.ObjectRef{Schema: obj.schema, Name: obj.name, Kind: obj.liveKind}
			declaredRef := sqlserver.ObjectRef{Schema: obj.declaredSchema(defaultSchema), Name: declaredName(obj), Kind: obj.kind}
			if obj.kind == "ddl_trigger" {
				// DDL triggers are schema-free in SQL Server — never carry a schema.
				declaredRef.Schema = ""
			}
			// A drift delta belongs to a changed declared object — the restore
			// supersedes it, so the delta is eliminated from the plan.
			if obj.driftIdx >= 0 {
				eliminated[obj.driftIdx] = true
			}

			if !obj.declared() {
				// Live-only dependent — dropped by its own delta, never restored.
				removedSteps = append(removedSteps, Step{
					Object: liveRef,
					SQL:    teardownSQL(obj.liveKind, obj.schema, obj.name),
					Reason: fmt.Sprintf("live %s %s is no longer declared — removed", obj.liveKind, fmtObjectRef(liveRef)),
					Phase:  PhaseRemoved,
				})
				continue
			}

			teardownSteps = append(teardownSteps, Step{
				Object: liveRef,
				SQL:    teardownSQL(obj.liveKind, obj.schema, obj.name),
				Reason: fmt.Sprintf("dependency teardown: %s %s", obj.liveKind, fmtObjectRef(liveRef)),
				Phase:  PhaseTeardown,
			})
			restoreBatch, restoreRefusal := restoreSQL(obj, snap)
			if restoreRefusal != "" {
				// A refusal is a refusal before publication: the plan may
				// not drop a dependent and restore it under settings or a
				// definition it cannot preserve — the whole plan refuses.
				return nil, &RefusalError{Reason: fmt.Sprintf("dependency restore: %s %s — not restored: %s", obj.kind, fmtObjectRef(declaredRef), restoreRefusal)}
			}
			restoreOutcome := fmt.Sprintf("restored to its declared definition%s%s", indexRemovalNote(obj)+settingsPreservationNote(obj), "")
			restoreSteps = append(restoreSteps, Step{
				Object: declaredRef,
				SQL:    restoreBatch,
				Reason: fmt.Sprintf("dependency restore: %s %s — %s", obj.kind, fmtObjectRef(declaredRef), restoreOutcome),
				Phase:  PhaseRestore,
			})
		}
	}

	// Primary steps — the comparison layer's deltas, minus the eliminated
	// changed-dependent deltas.
	var primarySteps []Step
	for i, d := range deltas {
		if eliminated[i] {
			continue
		}
		primarySteps = append(primarySteps, Step{
			Object: d.Object,
			SQL:    d.SQL,
			Reason: d.Reason,
			Phase:  PhasePrimary,
		})
	}

	// Assemble the step list in stable insertion order.
	steps := make([]Step, 0, len(teardownSteps)+len(removedSteps)+len(primarySteps)+len(restoreSteps))
	steps = append(steps, teardownSteps...)
	steps = append(steps, removedSteps...)
	steps = append(steps, primarySteps...)
	steps = append(steps, restoreSteps...)

	// Build the declared dependency graph. Edges point from a thing that must
	// come first to a thing that must come after it. Bodies are opaque, so
	// procedural steps depend on every table and every function step; the
	// graph is the declared, typed structure — not a fixed object order.
	n := len(steps)
	inDegree := make([]int, n)
	adjacent := map[int][]int{}
	edgeSeen := map[[2]int]bool{}
	addEdge := func(parent, child int) {
		if parent < 0 || child < 0 || parent == child {
			return
		}
		key := [2]int{parent, child}
		if edgeSeen[key] {
			return
		}
		edgeSeen[key] = true
		adjacent[parent] = append(adjacent[parent], child)
		inDegree[child]++
	}
	findStep := func(kind, name string) int {
		needle := strings.ToLower(strings.TrimSpace(name))
		for i := range steps {
			if strings.EqualFold(steps[i].Object.Kind, kind) && strings.ToLower(strings.TrimSpace(steps[i].Object.Name)) == needle {
				return i
			}
		}
		return -1
	}
	findStepByName := func(name string) int {
		needle := strings.ToLower(strings.TrimSpace(name))
		// The last match wins: for a dependent torn down and restored, the
		// restore step is the object's final position — a synonym targeting
		// it must come after the restore, never after the teardown.
		match := -1
		for i := range steps {
			if strings.ToLower(strings.TrimSpace(steps[i].Object.Name)) == needle {
				match = i
			}
		}
		return match
	}
	var tableSteps, functionSteps []int
	for i := range steps {
		if strings.EqualFold(steps[i].Object.Kind, "table") {
			tableSteps = append(tableSteps, i)
		}
		if strings.EqualFold(steps[i].Object.Kind, "function") {
			functionSteps = append(functionSteps, i)
		}
	}

	// Teardown/restore ordering among dependents: a drop of an object that
	// might reference another object (view, procedure, trigger) must come
	// before the drop of the function it might reference; the restore of the
	// function must come before the restore of the dependent. Bodies are
	// opaque, so every non-function procedural step depends on every function
	// step — the conservative direction. (Intra-kind ordering among
	// views/procedures/triggers is unknowable and left to stable insertion
	// order, matching the graph's declared-structure philosophy.)
	var teardownLikeIdx []int
	var restoreIdx []int
	for i := range steps {
		ph := steps[i].Phase
		if ph == PhaseTeardown || ph == PhaseRemoved {
			if !strings.EqualFold(steps[i].Object.Kind, "function") {
				teardownLikeIdx = append(teardownLikeIdx, i)
			}
		}
		if ph == PhaseRestore {
			if !strings.EqualFold(steps[i].Object.Kind, "function") {
				restoreIdx = append(restoreIdx, i)
			}
		}
	}
	// Index the teardown-like function steps (drops) and restore function steps.
	var functionTeardownIdx, functionRestoreIdx []int
	for i := range steps {
		if !strings.EqualFold(steps[i].Object.Kind, "function") {
			continue
		}
		ph := steps[i].Phase
		if ph == PhaseTeardown || ph == PhaseRemoved {
			functionTeardownIdx = append(functionTeardownIdx, i)
		}
		if ph == PhaseRestore {
			functionRestoreIdx = append(functionRestoreIdx, i)
		}
	}
	for _, i := range teardownLikeIdx {
		for _, j := range functionTeardownIdx {
			addEdge(i, j)
		}
	}
	for _, i := range restoreIdx {
		for _, j := range functionRestoreIdx {
			addEdge(j, i)
		}
	}

	for i := range steps {
		kind := steps[i].Object.Kind
		isProcedural := strings.EqualFold(kind, "view") || strings.EqualFold(kind, "procedure") ||
			strings.EqualFold(kind, "function") || strings.EqualFold(kind, "trigger") ||
			strings.EqualFold(kind, "ddl_trigger")
		switch steps[i].Phase {
		case PhaseTeardown, PhaseRemoved:
			// The dependent is dropped before the change so it cannot block it.
			for _, t := range tableSteps {
				addEdge(i, t)
			}
		case PhaseRestore:
			// The restored object may reference any table or function.
			for _, t := range tableSteps {
				addEdge(t, i)
			}
			for _, f := range functionSteps {
				addEdge(f, i)
			}
		default:
			if isProcedural {
				// An opaque body might reference any table or function.
				for _, t := range tableSteps {
					addEdge(t, i)
				}
				for _, f := range functionSteps {
					addEdge(f, i)
				}
			}
		}
	}

	// Typed edges from the declared structure: a constraint after its parent
	// table; an FK after its referenced table; a synonym after what it points
	// at.
	for _, t := range doc.Tables {
		if t == nil {
			continue
		}
		parentStep := findStep("table", t.Name)
		for _, c := range t.Constraints {
			if c == nil {
				continue
			}
			constraintStep := findStep("constraint", t.Name+"."+c.Name)
			if constraintStep < 0 {
				continue
			}
			if parentStep >= 0 {
				addEdge(parentStep, constraintStep)
			}
			if strings.EqualFold(c.Kind, "foreign key") && strings.TrimSpace(c.Target) != "" {
				_, targetTable := splitTarget(c.Target)
				if targetTable != "" {
					targetStep := findStepByName(targetTable)
					if targetStep >= 0 {
						addEdge(targetStep, constraintStep)
					}
				}
			}
		}
	}
	for _, s := range doc.Synonyms {
		if s == nil {
			continue
		}
		synonymStep := findStep("synonym", s.Name)
		if synonymStep < 0 {
			continue
		}
		_, targetName := splitTarget(s.Target)
		targetStep := findStepByName(targetName)
		if targetStep >= 0 {
			addEdge(targetStep, synonymStep)
		}
	}

	// Stable topological sort (Kahn): ready nodes are picked in original
	// insertion order, so the comparison layers' relative order is preserved
	// wherever the graph allows. A cycle is reported, never rendered.
	ready := []int{}
	for i := range n {
		if inDegree[i] == 0 {
			ready = append(ready, i)
		}
	}
	var ordered []int
	for len(ready) > 0 {
		best := 0
		for i := 1; i < len(ready); i++ {
			if ready[i] < ready[best] {
				best = i
			}
		}
		cur := ready[best]
		ready = append(ready[:best], ready[best+1:]...)
		ordered = append(ordered, cur)
		for _, child := range adjacent[cur] {
			inDegree[child]--
			if inDegree[child] == 0 {
				ready = append(ready, child)
			}
		}
	}
	if len(ordered) < n {
		var blockers []string
		for i := range n {
			if inDegree[i] > 0 {
				blockers = append(blockers, fmtObjectRef(steps[i].Object))
			}
		}
		return nil, &RefusalError{Reason: "declared dependencies cannot be ordered (cycle among: " + strings.Join(blockers, ", ") + ")"}
	}

	// Render.
	rendered := &Rendered{
		Steps:   make([]Step, 0, len(ordered)),
		Skipped: synonym.Skipped,
	}
	var payload []string
	destructive := false
	for _, idx := range ordered {
		step := steps[idx]
		step.Destructive = destructiveOperation(step)
		if step.Destructive {
			destructive = true
		}
		rendered.Steps = append(rendered.Steps, step)
		payload = append(payload, step.SQL)
	}
	rendered.Payload = strings.Join(payload, "\nGO\n")
	rendered.Destructive = destructive

	return rendered, nil
}

// isSignedRoutine reports whether the live snapshot carries a signed
// routine with the given schema and name (case-insensitive, matching
// SQL Server's default identifier collation). Used to refuse a plan whose
// teardown would drop a signed module's signature.
func isSignedRoutine(snap *engine.Snapshot, schema, name string) bool {
	for _, r := range snap.Routines {
		if !r.Signed {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.Schema), strings.TrimSpace(schema)) &&
			strings.EqualFold(strings.TrimSpace(r.Name), strings.TrimSpace(name)) {
			return true
		}
	}
	return false
}

func destructiveOperation(step Step) bool {
	if step.Phase == PhaseRemoved || step.Phase == PhaseTeardown || step.Phase == PhaseRestore {
		return true
	}
	if strings.Contains(strings.ToUpper(step.Reason), "TYPE NARROWED") {
		return true
	}
	// Matching happens on bracket-stripped SQL: a bracket-quoted identifier
	// that merely contains the phrase (e.g. an index named "drop index") is
	// removed before the scan, so only the actual statement keyword matches.
	sql := strings.ToUpper(stripBracketQuoted(step.SQL))
	for _, needle := range []string{
		"DROP COLUMN",
		"DROP CONSTRAINT",
		"DROP INDEX",
		"DROP VIEW",
		"DROP PROCEDURE",
		"DROP FUNCTION",
		"DROP TRIGGER",
		"DROP TYPE",
		"DROP SEQUENCE",
		"DROP PARTITION",
		"DROP SYNONYM",
		"ALTER PARTITION SCHEME",
	} {
		if strings.Contains(sql, needle) {
			return true
		}
	}
	return false
}

// indexRemovalNote names the declared indexes re-created by a restored view —
// the 5.7 index-removal scenario wants the change summary to name them.
func indexRemovalNote(obj liveObject) string {
	if obj.kind != "view" || obj.vDecl == nil {
		return ""
	}
	var names []string
	for _, ix := range obj.vDecl.Indexes {
		if ix != nil && strings.TrimSpace(ix.Name) != "" {
			names = append(names, ix.Name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return "; indexes re-created: " + strings.Join(names, ", ")
}

// settingsPreservationNote names the point-in-time settings a restored module
// keeps — the "a restored module keeps its settings" scenario wants the
// change summary to name the preservation. A module with no captured settings
// emitted the standard floor and gets no note.
func settingsPreservationNote(obj liveObject) string {
	if obj.kind != "procedure" && obj.kind != "function" {
		return ""
	}
	var kept []string
	for _, s := range obj.settings {
		if strings.TrimSpace(s) != "" {
			kept = append(kept, strings.TrimSpace(s))
		}
	}
	if len(kept) == 0 {
		return ""
	}
	return "; settings preserved: " + strings.Join(kept, ", ")
}

// teardownSQL emits the DROP statement for a live object. DDL triggers are
// schema-free in SQL Server; every other object carries the schema qualifier.
func teardownSQL(kind, schema, name string) string {
	switch kind {
	case "view":
		return "DROP VIEW " + refString(schema, name)
	case "procedure":
		return "DROP PROCEDURE " + refString(schema, name)
	case "function":
		return "DROP FUNCTION " + refString(schema, name)
	case "ddl_trigger":
		return "DROP TRIGGER " + quoteIdent(name)
	default: // "trigger"
		return "DROP TRIGGER " + refString(schema, name)
	}
}

// restoreSQL emits the re-creation statement for a dependent restored to
// its declared definition. The restore uses the declared definition — the
// file is the source of truth — and the point-in-time settings captured
// from the live object before teardown (never the default).
func restoreSQL(obj liveObject, snap *engine.Snapshot) (string, string) {
	// The restored object is the declared object — the ref and the SQL
	// identity carry the declared schema and name, not the live record's.
	// DDL triggers are schema-free; every other declared object re-creates
	// under its declared counterpart's resolved schema.
	refSchema := obj.declaredSchema(obj.defaultSchema)
	if obj.kind == "ddl_trigger" {
		refSchema = ""
	}
	ref := sqlserver.ObjectRef{Schema: refSchema, Name: declaredName(obj), Kind: obj.kind}
	switch obj.kind {
	case "view":
		batch := sqlserver.ViewRecreateSQL(ref, obj.vDecl, snap)
		if refusal := refusalFromComment(batch); refusal != "" {
			return batch, refusal
		}
		return batch, ""
	case "procedure", "function":
		body := ""
		if obj.pDecl != nil {
			body = obj.pDecl.Body
		} else if obj.fDecl != nil {
			body = obj.fDecl.Body
		}
		sql, refusal := sqlserver.RestoreRoutineSQL(body, obj.settings)
		return sql, refusal
	default: // trigger, ddl_trigger
		body := ""
		if obj.tDecl != nil {
			body = obj.tDecl.Body
		} else if obj.dDecl != nil {
			body = obj.dDecl.Body
		}
		return sqlserver.RestoreTriggerSQL(body), ""
	}
}

// refusalFromComment extracts the refusal reason from a not-realized
// comment batch, so a refused restore surfaces in the step reason
// instead of silently dropping the object.
func refusalFromComment(batch string) string {
	const openMark, closeMark = "/* not realized: ", " */"
	if !strings.HasPrefix(batch, openMark) || !strings.HasSuffix(batch, closeMark) {
		return ""
	}
	return strings.TrimSuffix(strings.TrimPrefix(batch, openMark), closeMark)
}

func refString(schema, name string) string {
	if strings.TrimSpace(schema) == "" {
		return quoteIdent(name)
	}
	return quoteIdent(schema) + "." + quoteIdent(name)
}

func fmtObjectRef(ref sqlserver.ObjectRef) string {
	if ref.Schema == "" {
		return ref.Name
	}
	return quoteIdent(ref.Schema) + "." + quoteIdent(ref.Name)
}

func quoteIdent(name string) string {
	return "[" + strings.ReplaceAll(name, "]", "]]") + "]"
}

// stripBracketQuoted replaces every bracket-quoted span ([...]) in the SQL
// with a placeholder so a destructive phrase inside an identifier — e.g. a
// column named "drop column [x" — is not mistaken for the statement it names.
// The bracket itself is consumed, and a "]" inside a span is an escape
// ("]]") per SQL Server's bracket quoting. Only the bracket-quoted spans
// are removed; the statement keywords and unquoted text are preserved.
func stripBracketQuoted(sql string) string {
	var b strings.Builder
	b.Grow(len(sql))
	i := 0
	for i < len(sql) {
		if sql[i] == '[' {
			i++
			for i < len(sql) {
				if sql[i] == ']' {
					if i+1 < len(sql) && sql[i+1] == ']' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			b.WriteByte('X')
			continue
		}
		b.WriteByte(sql[i])
		i++
	}
	return b.String()
}

func splitTarget(target string) (string, string) {
	parts := strings.Split(target, ".")
	if len(parts) != 2 {
		return "", ""
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1])
}
