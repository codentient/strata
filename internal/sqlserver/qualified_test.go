package sqlserver

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
)

// Qualified-identity comparison: schema-scoped declarations and live objects
// match by schema, kind, and name, so same-named objects in different schemas
// drift independently and children match only under their own parent.

func TestQualifiedSameNameTablesDriftIndependently(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Schema: "dbo", Name: "events", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
			{Schema: "audit", Name: "events", Columns: []*desired.Column{{Name: "id", Type: "int"}, {Name: "note", Type: "nvarchar", Length: 20}}},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "events"}, {Schema: "audit", Name: "events"}},
		Columns: []engine.ColumnRecord{
			{Schema: "dbo", Table: "events", Name: "id", Type: "int"},
			{Schema: "audit", Table: "events", Name: "id", Type: "int"},
		},
	}
	deltas := CompareStructural(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, ObjectRef{Schema: "audit", Name: "events", Kind: "table"}, deltas[0].Object)
	assert.Contains(t, deltas[0].SQL, "[audit].[events]")
	assert.NotContains(t, deltas[0].SQL, "[dbo].[events]")
}

func TestQualifiedConstraintsMatchUnderParentSchema(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables: []*desired.Table{
			{Schema: "dbo", Name: "users", Constraints: []*desired.Constraint{{Name: "UQ_id", Kind: "unique", Columns: []string{"id"}}}},
			{Schema: "audit", Name: "users", Constraints: []*desired.Constraint{{Name: "UQ_id", Kind: "unique", Columns: []string{"id"}}}},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "users"}, {Schema: "audit", Name: "users"}},
		Constraints: []engine.ConstraintRecord{
			{Schema: "dbo", Table: "users", Name: "UQ_id", Kind: "unique", Enabled: true, Columns: []string{"id"}},
			// The audit namesake exists but over a different column set — the
			// drift belongs to audit.users only; dbo.users stays aligned.
			{Schema: "audit", Table: "users", Name: "UQ_id", Kind: "unique", Enabled: true, Columns: []string{"id", "role"}},
		},
	}
	deltas := CompareConstraints(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, fmtConstraintRef("audit", "users", "UQ_id"), deltas[0].Object)
	assert.Contains(t, deltas[0].SQL, "ALTER TABLE [audit].[users]")
	assert.NotContains(t, deltas[0].SQL, "[dbo].[users]")
}

func TestQualifiedIdentityLookupIsCaseInsensitive(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Tables:        []*desired.Table{{Schema: "DBO", Name: "Events", Columns: []*desired.Column{{Name: "ID", Type: "int"}}}},
	}
	snap := &engine.Snapshot{
		Target:  "localhost",
		Tables:  []engine.TableRecord{{Schema: "dbo", Name: "events"}},
		Columns: []engine.ColumnRecord{{Schema: "dbo", Table: "events", Name: "id", Type: "int"}},
	}
	assert.Empty(t, CompareStructural(doc, snap), "identity matching folds case — a case-variant declaration is aligned, not drifted")
}

func TestQualifiedDDLTriggerStaysDatabaseScoped(t *testing.T) {
	dmlBody := "CREATE TRIGGER [audit].[trg_same] ON [audit].[aux] AFTER INSERT AS BEGIN SET NOCOUNT ON; END;"
	ddlBody := "CREATE TRIGGER trg_same ON DATABASE FOR DROP_TABLE AS BEGIN SET NOCOUNT ON; END;"
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Triggers:      []*desired.Trigger{{Schema: "audit", Name: "trg_same", On: "audit.aux", Body: dmlBody}},
		DDLTriggers:   []*desired.Trigger{{Name: "trg_same", Body: ddlBody}},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Triggers: []engine.TriggerRecord{
			{Schema: "audit", Name: "trg_same", Kind: "dml", ParentSchema: "audit", ParentTable: "aux", Body: dmlBody},
			{Schema: "", Name: "trg_same", Kind: "ddl", Body: ddlBody},
		},
	}
	assert.Empty(t, CompareProcedurals(doc, snap), "a DDL trigger and a same-named DML trigger match their own scopes")

	doc.Triggers[0].Body = "CREATE TRIGGER [audit].[trg_same] ON [audit].[aux] AFTER UPDATE AS BEGIN SET NOCOUNT ON; END;"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, ObjectRef{Schema: "audit", Name: "trg_same", Kind: "trigger"}, deltas[0].Object)

	doc.DDLTriggers[0].Body = "CREATE TRIGGER trg_same ON DATABASE FOR ADD_TABLE AS BEGIN SET NOCOUNT ON; END;"
	doc.Triggers[0].Body = dmlBody
	deltas = CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, ObjectRef{Schema: "", Name: "trg_same", Kind: "ddl_trigger"}, deltas[0].Object)
	assert.Equal(t, "trg_same", deltas[0].Object.String(), "a database-scoped trigger renders as its bare name")
}

func TestQualifiedViewsAndRoutinesMatchByOwnerSchema(t *testing.T) {
	viewDbo := "CREATE VIEW dbo.v AS SELECT 1 AS n"
	viewAudit := "CREATE VIEW audit.v AS SELECT 1 AS n"
	procDbo := "CREATE PROCEDURE dbo.p AS SELECT 1"
	procAudit := "CREATE PROCEDURE audit.p AS SELECT 1"
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Views: []*desired.View{
			{Schema: "dbo", Name: "v", Body: viewDbo},
			{Schema: "audit", Name: "v", Body: viewAudit},
		},
		Procedures: []*desired.Procedure{
			{Schema: "dbo", Name: "p", Body: procDbo},
			{Schema: "audit", Name: "p", Body: procAudit},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "v", Body: viewDbo},
			{Schema: "audit", Name: "v", Body: viewAudit},
		},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "p", Kind: "procedure", Body: procDbo},
			{Schema: "audit", Name: "p", Kind: "procedure", Body: procAudit},
		},
	}
	assert.Empty(t, CompareProcedurals(doc, snap))

	doc.Views[1].Body = "CREATE VIEW audit.v AS SELECT 2 AS n"
	deltas := CompareProcedurals(doc, snap)
	require.Len(t, deltas, 1)
	assert.Equal(t, ObjectRef{Schema: "audit", Name: "v", Kind: "view"}, deltas[0].Object)
}

func TestQualifiedSynonymsMatchByOwnerSchema(t *testing.T) {
	doc := &desired.Document{
		DefaultSchema: "dbo",
		Synonyms: []*desired.Synonym{
			{Schema: "dbo", Name: "s", Target: "dbo.users"},
			{Schema: "audit", Name: "s", Target: "audit.users"},
		},
	}
	snap := &engine.Snapshot{
		Target: "localhost",
		Synonyms: []engine.SynonymRecord{
			{Schema: "dbo", Name: "s", BaseSchema: "dbo", BaseObject: "users", TargetForm: "two-part"},
			{Schema: "audit", Name: "s", BaseSchema: "audit", BaseObject: "users", TargetForm: "two-part"},
		},
	}
	result := CompareSynonyms(doc, snap)
	assert.Empty(t, result.Deltas, "each synonym matches the live record in its own schema")

	// The blocker gate stays name-only per the main spec: an unsupported live
	// synonym in one schema gates a same-named declaration in another.
	doc.Synonyms = append(doc.Synonyms, &desired.Synonym{Schema: "audit", Name: "s_unsup", Target: "dbo.users"})
	snap.Synonyms = append(snap.Synonyms, engine.SynonymRecord{Schema: "dbo", Name: "s_unsup", BaseSchema: "dbo", BaseObject: "x", TargetForm: "three-part"})
	result = CompareSynonyms(doc, snap)
	require.NotNil(t, result.Blocker)
	assert.Equal(t, "s_unsup", result.Blocker.Name)
}
