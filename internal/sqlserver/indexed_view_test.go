package sqlserver

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

func indexedViewDoc(t *testing.T) *desired.Document {
	t.Helper()
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE status = 'active'
BODY_END
  index "IX_active_users_id" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
  index "IX_active_users_name" {
    kind = "nonclustered"
    unique = false
    columns = ["name"]
  }
}
`))
	require.NoError(t, err)
	return doc
}

func alignedViewSnap() *engine.Snapshot {
	return &engine.Snapshot{
		Target: "localhost",
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "active_users", Body: "SELECT id, name FROM dbo.users WHERE status = 'active'"},
		},
	}
}

func TestIndexedViewBodyDriftRecreatesIndexesInSameBatch(t *testing.T) {
	doc := indexedViewDoc(t)
	snap := alignedViewSnap()
	snap.Views[0].Body = "SELECT id, name FROM dbo.users WHERE status = 'inactive'"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	// The session settings are not part of the batch: the engine applies
	// them per batch as prerequisites, so the view statement stays first.
	assert.NotContains(t, d.SQL, "SET QUOTED_IDENTIFIER")
	assert.NotContains(t, d.SQL, "SET ANSI_NULLS")
	assert.NotContains(t, d.SQL, "NUMERIC_ROUNDABORT")
	// The view re-created, then the indexes — unique clustered first.
	assert.Contains(t, d.SQL, "ALTER VIEW [dbo].[active_users] WITH SCHEMABINDING AS")
	clusteredIdx := strings.Index(d.SQL, "CREATE UNIQUE CLUSTERED INDEX [IX_active_users_id]")
	nonclusteredIdx := strings.Index(d.SQL, "CREATE INDEX [IX_active_users_name]")
	assert.True(t, clusteredIdx > 0, "unique clustered index missing")
	assert.True(t, nonclusteredIdx > 0, "nonclustered index missing")
	assert.True(t, clusteredIdx < nonclusteredIdx, "unique clustered index must precede the nonclustered index")
	// The index removal is named in the delta's reason — ALTER VIEW drops
	// the live indexes.
	assert.Contains(t, d.Reason, "index removal")
	assert.Contains(t, d.Reason, "IX_active_users_id")
	assert.Contains(t, d.Reason, "IX_active_users_name")
	// ALTER VIEW is the first statement in the batch — SQL Server requires
	// it — and the batch carries no separator of its own.
	assert.True(t, strings.HasPrefix(d.SQL, "ALTER VIEW"), "ALTER VIEW must be the first statement in its batch")
	assert.NotContains(t, d.SQL, "GO")
}

func TestIndexedViewMissingLiveCreatesIndexesInSameBatch(t *testing.T) {
	doc := indexedViewDoc(t)
	snap := &engine.Snapshot{Target: "localhost"}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpCreate, d.Op)
	assert.Contains(t, d.SQL, "CREATE VIEW [dbo].[active_users] WITH SCHEMABINDING AS")
	assert.Contains(t, d.SQL, "CREATE UNIQUE CLUSTERED INDEX [IX_active_users_id]")
	assert.Contains(t, d.SQL, "CREATE INDEX [IX_active_users_name]")
	assert.NotContains(t, d.SQL, "NUMERIC_ROUNDABORT")
	// Indexes come after the view, in declared order of classes.
	viewIdx := strings.Index(d.SQL, "CREATE VIEW")
	clusteredIdx := strings.Index(d.SQL, "CREATE UNIQUE CLUSTERED INDEX")
	nonclusteredIdx := strings.Index(d.SQL, "CREATE INDEX [IX_active_users_name]")
	assert.True(t, viewIdx >= 0 && clusteredIdx > viewIdx && nonclusteredIdx > clusteredIdx)
	// Index removal is named only on the ALTER path — a missing view has no
	// removal, so the CREATE path names the created indexes instead.
	assert.Contains(t, d.Reason, "index(es) created")
	assert.Contains(t, d.Reason, "IX_active_users_id")
	assert.NotContains(t, d.Reason, "index removal")
	// CREATE VIEW is the first statement in the batch — SQL Server requires
	// it — and the batch carries no separator of its own.
	assert.True(t, strings.HasPrefix(d.SQL, "CREATE VIEW"), "CREATE VIEW must be the first statement in its batch")
	assert.NotContains(t, d.SQL, "GO")
}

func TestIndexedViewAlignedProduceNoDelta(t *testing.T) {
	doc := indexedViewDoc(t)
	snap := alignedViewSnap()
	assert.Empty(t, CompareProcedurals(doc, snap))
}

func TestIndexedViewRejectsBadIndexDeclaration(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id FROM dbo.users
BODY_END
  index "IX_bad" {
    kind = "clustered"
    unique = false
    columns = []
  }
}
`))
	require.NoError(t, err)
	deltas := CompareProcedurals(doc, &engine.Snapshot{Target: "localhost"})
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "nonsensical index")
	assert.Contains(t, d.Reason, "no key columns")
	assert.NotContains(t, d.SQL, "CREATE VIEW")
}

func TestIndexedViewIndexOrderingIsUniqueClusteredThenNonclustered(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id FROM dbo.users
BODY_END
  index "IX_nonclustered_1" {
    kind = "nonclustered"
    unique = false
    columns = ["id"]
  }
  index "IX_unique_3" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
}
`))
	require.NoError(t, err)
	snap := alignedViewSnap()
	snap.Views[0].Body = "SELECT id FROM dbo.users WHERE status = 'x'"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	uniqueIdx := strings.Index(d.SQL, "CREATE UNIQUE CLUSTERED INDEX [IX_unique_3]")
	nonclusteredIdx := strings.Index(d.SQL, "CREATE INDEX [IX_nonclustered_1]")
	assert.True(t, uniqueIdx > 0, "unique clustered missing")
	assert.True(t, nonclusteredIdx > 0, "nonclustered missing")
	assert.True(t, uniqueIdx < nonclusteredIdx,
		"order must be: unique clustered, then nonclustered")
}

func TestPlainViewDoesNotGetIndexedSettings(t *testing.T) {
	doc := procFixture(t)
	snap := alignedSnap()
	snap.Views[0].Body = "SELECT id, name FROM dbo.users WHERE status = 'drifted'"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	// No settings ride in either batch kind — the engine's per-batch
	// prerequisites carry them.
	assert.NotContains(t, d.SQL, "ANSI_PADDING")
	assert.NotContains(t, d.SQL, "NUMERIC_ROUNDABORT")
	assert.NotContains(t, d.SQL, "SET QUOTED_IDENTIFIER")
	assert.NotContains(t, d.SQL, "SET ANSI_NULLS")
}

func TestIndexedViewSkipsNilIndexEntries(t *testing.T) {
	doc := indexedViewDoc(t)
	doc.Views[0].Indexes = append(doc.Views[0].Indexes, nil)
	snap := alignedViewSnap()
	snap.Views[0].Body = "SELECT id, name FROM dbo.users WHERE status = 'inactive'"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	d := deltas[0]
	// The nil entry is skipped — the two real indexes are emitted.
	assert.Contains(t, d.SQL, "CREATE UNIQUE CLUSTERED INDEX [IX_active_users_id]")
	assert.Contains(t, d.SQL, "CREATE INDEX [IX_active_users_name]")
	// The reason names the real indexes.
	assert.Contains(t, d.Reason, "IX_active_users_id")
}

func TestIndexedViewRejectsNonUniqueClusteredIndex(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id FROM dbo.users
BODY_END
}
`))
	require.NoError(t, err)
	// A non-unique clustered index cannot exist on a view — the first index
	// on a view must be a unique clustered index.
	doc.Views[0].Indexes = []*desired.Index{{Name: "IX_x", Kind: "clustered", Unique: false, Columns: []string{"id"}}}
	deltas := CompareProcedurals(doc, &engine.Snapshot{Target: "localhost"})
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "non-unique clustered")
	assert.NotContains(t, d.SQL, "CREATE CLUSTERED INDEX")
}

func TestIndexedViewRejectsNonclusteredWithoutUniqueClustered(t *testing.T) {
	doc := indexedViewDoc(t)
	doc.Views[0].Indexes = []*desired.Index{{Name: "IX_nc", Kind: "nonclustered", Unique: false, Columns: []string{"id"}}}
	deltas := CompareProcedurals(doc, &engine.Snapshot{Target: "localhost"})
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Contains(t, d.Reason, "nonclustered indexes require a unique clustered index")
	assert.NotContains(t, d.SQL, "CREATE INDEX [IX_nc]")
}

func TestIndexedViewRejectsMultipleClusteredIndexes(t *testing.T) {
	doc := indexedViewDoc(t)
	doc.Views[0].Indexes = []*desired.Index{
		{Name: "IX_a", Kind: "clustered", Unique: true, Columns: []string{"id"}},
		{Name: "IX_b", Kind: "clustered", Unique: true, Columns: []string{"name"}},
	}
	deltas := CompareProcedurals(doc, &engine.Snapshot{Target: "localhost"})
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "at most one clustered index")
}

func TestIndexedViewRejectsEmptyIndexNameDirectly(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id FROM dbo.users
BODY_END
}
`))
	require.NoError(t, err)
	// The parser cannot emit a zero-name index — construct the case.
	doc.Views[0].Indexes = []*desired.Index{{Name: "", Kind: "clustered", Columns: []string{"id"}}}
	deltas := CompareProcedurals(doc, &engine.Snapshot{Target: "localhost"})
	require.Len(t, deltas, 1)
	d := deltas[0]
	assert.Equal(t, OpAlter, d.Op)
	assert.Contains(t, d.Reason, "index name is required")
	assert.NotContains(t, d.SQL, "CREATE VIEW")
}

func TestCompareProceduralsViewIndexFilterRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE status = 'active'
BODY_END
  index "IX_active_users_id" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
  index "IX_active_users_name" {
    kind = "nonclustered"
    columns = ["name"]
    filter = "name <> ''"
  }
}
`))
	require.NoError(t, err)
	deltas := CompareProcedurals(doc, alignedViewSnap())
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "cannot declare a filter")
	assert.Contains(t, deltas[0].SQL, "not realized")
}

func TestCompareProceduralsViewIndexCarriesOmittedDirection(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE status = 'active'
BODY_END
  index "IX_active_users_id" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
  index "IX_active_users_name" {
    kind = "nonclustered"
    columns = ["name"]
  }
}
`))
	require.NoError(t, err)
	snap := alignedViewSnap()
	snap.Views[0].Body = "SELECT id, name FROM dbo.users WHERE status = 'inactive'"
	snap.Indexes = []engine.IndexRecord{
		{Schema: "dbo", Table: "active_users", Name: "IX_active_users_name", Kind: "nonclustered", Keys: []string{"name"}, KeyDirections: []string{"desc"}},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].SQL, "[name] DESC")
}

func TestCompareProceduralsViewIndexUnmappableDirectionRefused(t *testing.T) {
	doc, err := desired.Parse("strata.hcl", []byte(`default_schema = "dbo"
schema "dbo" {}
view "active_users" {
  body = <<BODY_END

SELECT id, name FROM dbo.users WHERE status = 'active'
BODY_END
  index "IX_active_users_id" {
    kind = "clustered"
    unique = true
    columns = ["id"]
  }
  index "IX_active_users_name" {
    kind = "nonclustered"
    columns = ["name"]
  }
}
`))
	require.NoError(t, err)
	snap := alignedViewSnap()
	snap.Views[0].Body = "SELECT id, name FROM dbo.users WHERE status = 'inactive'"
	// The live view index carries no direction for the key: the omitted
	// direction cannot be proved, so the ALTER path refuses instead of
	// recreating the index ascending.
	snap.Indexes = []engine.IndexRecord{
		{Schema: "dbo", Table: "active_users", Name: "IX_active_users_name", Kind: "nonclustered", Keys: []string{"name"}},
	}
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Contains(t, deltas[0].Reason, "cannot be preserved")
	assert.Contains(t, deltas[0].SQL, "not realized")
}
