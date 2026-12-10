// Package sqlserver implements the SQL Server engine.
//
// The engine wires the real go-mssqldb read adapter (live.go) behind the
// Live interface. The adapter reads the connection string lazily per call
// from $STRATA_MSSQL_DSN — credentials never reach the project files, the
// CLI help, or the plan artifact. Snapshot and ExecuteBatch both fail
// honestly when no connection string is set: the named call errors, reports
// BatchUnknown, and never pretends a read or a batch happened.
package sqlserver

import (
	"context"
	"fmt"

	"strata/internal/desired"
	"strata/internal/engine"
)

func init() {
	engine.Register(New())
}

// New constructs the SQL Server engine with the live adapter wired in. The
// adapter reads its connection string lazily per invocation, so New is safe
// without a connection string in the environment — the named call fails
// honestly instead.
func New() engine.Engine {
	return &Engine{live: liveFromEnv()}
}

// NewFromLive constructs the SQL Server engine over the given read seam,
// for tests.
func NewFromLive(live Live) engine.Engine {
	return &Engine{live: live}
}

// Engine is the SQL Server engine: Name plus the fresh read-only snapshot
// the delta is computed from.
type Engine struct {
	live Live
}

func (e *Engine) Name() string {
	return "SQL Server"
}

// Snapshot reads a fresh, read-only snapshot of the live database through
// the wired Live seam, and never mutates the database. A missing
// connection string, a refused connection, or a stalled read fails the call
// with a readable error — never a silent no-op.
func (e *Engine) Snapshot(ctx context.Context, target string) (*engine.Snapshot, error) {
	if e.live == nil {
		return nil, fmt.Errorf("SQL Server engine has no live adapter wired; snapshot unavailable")
	}
	return ReadSnapshot(ctx, target, e.live)
}

// ExecuteBatch runs one object-boundary batch in its own transaction
// scope through the wired Live seam. A missing connection string, a
// refused connection, or an interrupted batch reports the honest commit
// state (BatchUnknown) and never pretends the batch ran.
func (e *Engine) ExecuteBatch(ctx context.Context, target string, batch string) (engine.BatchCommit, error) {
	live, ok := e.live.(batchRunner)
	if !ok {
		return engine.BatchUnknown, fmt.Errorf("SQL Server engine has no execution adapter wired; batch execution unavailable")
	}
	return live.ExecuteBatch(ctx, batch)
}

// CompareAll composes every comparison layer into one engine comparison:
// structural, constraints, procedurals, then synonym deltas, with the
// synonym outcome alongside for the planner's blocker and skip reporting.
func CompareAll(doc *desired.Document, snap *engine.Snapshot) engine.Comparison {
	synonym := CompareSynonyms(doc, snap)
	deltas := append(CompareStructural(doc, snap), CompareConstraints(doc, snap)...)
	deltas = append(deltas, CompareProcedurals(doc, snap)...)
	deltas = append(deltas, synonym.Deltas...)
	return engine.Comparison{Deltas: deltas, Synonym: synonym}
}

// Compare is the engine seam the CLI and any other caller use: the whole
// comparison of a declaration against a snapshot, with refusal semantics
// owned here and never by the caller.
func (e *Engine) Compare(doc *desired.Document, snap *engine.Snapshot) engine.Comparison {
	return CompareAll(doc, snap)
}
