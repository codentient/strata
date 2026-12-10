package engine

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

func (o ObjectRef) String() string {
	// A database-scoped object (a DDL trigger) carries no schema: its
	// identity is the bare name, never "[.]"-style punctuation.
	if o.Schema == "" {
		return o.Name
	}
	return o.Schema + "." + o.Name
}

// Delta is the computed drift for one structural object.
type Delta struct {
	Object ObjectRef
	Op     Op
	Reason string
	SQL    string
}

// SynonymBlocker is an unsupported live synonym whose name matches a
// synonym declared in the file. The planner must fail the plan naming it —
// no artifact is written and no delta for that synonym is rendered.
type SynonymBlocker struct {
	Schema     string
	Name       string
	TargetForm string // "three-part", "four-part", or "degenerate"
	Reason     string
}

// SkippedSynonym is an unsupported live synonym whose name matches no
// declaration — named in the plan output and skipped. No delta is
// rendered for it: no retarget, no drop.
type SkippedSynonym struct {
	Schema     string
	Name       string
	TargetForm string
}

// SynonymResult is the outcome of comparing declared synonyms against the
// live snapshot: one delta per drifting declared synonym, the skipped
// unsupported live synonyms, and any blocker.
type SynonymResult struct {
	Deltas  []Delta
	Skipped []SkippedSynonym
	Blocker *SynonymBlocker
}

// Comparison is the engine's whole comparison of one declaration against one
// snapshot: every delta in render order plus the synonym outcome the planner
// needs for its blocker and skip reporting. The engine owns which
// comparisons run and their refusal semantics; plan rendering, dependency
// ordering, and risk classification stay engine-agnostic.
type Comparison struct {
	Deltas  []Delta
	Synonym SynonymResult
}
