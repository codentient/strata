// Package engine defines the seam every database engine plugs into.
//
// All SQL Server-specific logic — metadata reads, normalization, delta
// emission, apply — lives behind the Engine interface so the CLI and the
// plan/apply/status paths stay engine-neutral. Later engines (PostgreSQL,
// MongoDB) implement the same interface without touching the CLI.
package engine

import (
	"context"
	"fmt"
	"reflect"
	"strata/internal/desired"
	"sync"
)

// BatchCommit is the commit state of one executed batch attempt — the only
// account of where an approved batch landed. Never guess it: a batch whose
// commit state cannot be determined records unknown, never confirmed.
type BatchCommit string

const (
	// BatchConfirmed means the batch committed.
	BatchConfirmed BatchCommit = "confirmed"
	// BatchNone means the batch failed and rolled back — its effects are
	// not in the database.
	BatchNone BatchCommit = "none"
	// BatchUnknown means the commit state of the batch cannot be
	// determined (connection lost, interruption, or a stall).
	BatchUnknown BatchCommit = "unknown"
)

// Engine is the unit of database-specific behavior.
//
// The methods land incrementally with the tasks that implement the engine.
type Engine interface {
	// Name returns the canonical engine name, e.g. "SQL Server".
	// The name is the single identifier used across the CLI,
	// the plan artifact, and the history record.
	Name() string
	// Snapshot reads a fresh, read-only snapshot of the live database.
	// It never mutates the database and never returns a partial snapshot.
	Snapshot(ctx context.Context, target string) (*Snapshot, error)
	// Compare computes the engine's whole comparison of a parsed,
	// validated declaration against a snapshot: every delta in the
	// engine's render order plus the synonym outcome. The engine owns
	// which comparisons run and their refusal semantics; plan rendering,
	// dependency ordering, and risk classification stay engine-agnostic.
	Compare(doc *desired.Document, snap *Snapshot) Comparison
	// ExecuteBatch executes one object-boundary batch of SQL in its own
	// transaction scope: a failed batch rolls back its own effects, and
	// committed batches remain committed — the scope is owned by the engine,
	// never the caller. The batch is executed verbatim, exactly as recorded
	// in the approved artifact — never recomputed.
	//
	// The returned commit state is the account of where the batch landed:
	// BatchConfirmed on success, BatchNone when the batch fails and rolls
	// back, BatchUnknown when the commit state cannot be determined
	// (connection lost, interruption, or a stall). A nil error always
	// records BatchConfirmed; a non-nil error always carries the state the
	// batch actually reached.
	ExecuteBatch(ctx context.Context, target string, batch string) (BatchCommit, error)
}

var (
	mu       sync.RWMutex
	registry = map[string]Engine{}
)

// Register adds an engine to the registry. Registering two engines under
// the same canonical name is a programming error and panics.
func Register(e Engine) {
	if e == nil || reflect.ValueOf(e).Kind() == reflect.Pointer && reflect.ValueOf(e).IsNil() {
		panic("engine: nil engine registered")
	}
	name := e.Name()
	if name == "" {
		panic("engine: engine returned empty name")
	}
	mu.Lock()
	defer mu.Unlock()
	if _, exists := registry[name]; exists {
		panic(fmt.Sprintf("engine: duplicate registration of %s", name))
	}
	registry[name] = e
}

// Lookup returns the engine registered under name, or an error naming
// the unsupported engine. Callers must handle the error; they must not
// silently fall back to another engine.
func Lookup(name string) (Engine, error) {
	mu.RLock()
	defer mu.RUnlock()
	e, ok := registry[name]
	if !ok {
		return nil, fmt.Errorf("unsupported engine: %s", name)
	}
	return e, nil
}
