package plan

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"strata/internal/desired"
	"strata/internal/engine"
	"strata/internal/sqlserver"
)

func schemaDoc() *desired.Document {
	return &desired.Document{
		DefaultSchema: "dbo",
		Tables:        []*desired.Table{},
		Views:         []*desired.View{},
		Procedures:    []*desired.Procedure{},
		Functions:     []*desired.Function{},
		Triggers:      []*desired.Trigger{},
		DDLTriggers:   []*desired.Trigger{},
		Synonyms:      []*desired.Synonym{},
	}
}

func viewDelta(schema, name, body string) sqlserver.Delta {
	return sqlserver.Delta{
		Object: sqlserver.ObjectRef{Schema: schema, Name: name, Kind: "view"},
		Op:     sqlserver.OpAlter,
		Reason: "view body drifted",
		SQL:    "SET QUOTED_IDENTIFIER ON; SET ANSI_NULLS ON;\nGO\nALTER VIEW [" + schema + "].[" + name + "] AS\n" + body,
	}
}

func tableDropColumnDelta(schema, name string) sqlserver.Delta {
	return sqlserver.Delta{
		Object: sqlserver.ObjectRef{Schema: schema, Name: name, Kind: "table"},
		Op:     sqlserver.OpAlter,
		Reason: "column status drifted",
		SQL:    "ALTER TABLE [" + schema + "].[" + name + "] DROP COLUMN [status];\nALTER TABLE [" + schema + "].[" + name + "] ADD [status] INT",
	}
}

func stepKey(s Step) string { return string(s.Phase) + ":" + s.Object.Kind + ":" + s.Object.Name }

func stepOf(t *testing.T, rendered *Rendered, phase StepPhase, kind, name string) *Step {
	t.Helper()
	for i := range rendered.Steps {
		s := rendered.Steps[i]
		if s.Phase == phase && strings.EqualFold(s.Object.Kind, kind) && strings.EqualFold(s.Object.Name, name) {
			return &rendered.Steps[i]
		}
	}
	t.Fatalf("step %s/%s/%s not found in: %+v", phase, kind, name, rendered.Steps)
	return nil
}

func stepsByPhase(rendered *Rendered, phase StepPhase) []int {
	var out []int
	for i, s := range rendered.Steps {
		if s.Phase == phase {
			out = append(out, i)
		}
	}
	return out
}

func TestEmptyPlanIsEmpty(t *testing.T) {
	doc := schemaDoc()
	snap := &engine.Snapshot{}
	rendered, err := Render(doc, snap, nil, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Empty(t, rendered.Steps)
	require.Empty(t, rendered.Payload)
}

func TestRefusalOnSynonymBlocker(t *testing.T) {
	doc := schemaDoc()
	synonym := sqlserver.SynonymResult{
		Blocker: &sqlserver.SynonymBlocker{
			Schema: "dbo", Name: "bad_synonym", TargetForm: "three-part",
			Reason: "live synonym \"dbo.bad_synonym\" recorded as three-part — unsupported",
		},
	}
	_, err := Render(doc, &engine.Snapshot{}, nil, synonym)
	require.Error(t, err)
	require.Contains(t, err.Error(), "bad_synonym")
}

func TestRefusalOnNotRealizedDelta(t *testing.T) {
	doc := schemaDoc()
	declaredTable := &desired.Table{Name: "orders"}
	doc.Tables = []*desired.Table{declaredTable}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "table orders has no columns", SQL: "/* not realized: table orders has no columns */"},
	}
	_, err := Render(doc, &engine.Snapshot{}, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "no columns")
}

func TestViewAppearsAfterTableAndFunction(t *testing.T) {
	snap := &engine.Snapshot{
		Tables:             []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
		Views:              []engine.ViewRecord{{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"}},
		Routines:           []engine.RoutineRecord{{Schema: "dbo", Name: "fn_status", Kind: "function", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 1 END"}},
		PartitionFunctions: nil,
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Functions = []*desired.Function{{Name: "fn_status", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 2 END"}}
	doc.Views = []*desired.View{{Name: "v_orders", Body: "SELECT 1 /* declared */"}}

	deltas := []sqlserver.Delta{
		// Table delta first — as the comparison layers emit.
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "column id drifted", SQL: "ALTER TABLE [dbo].[orders] ADD [extra] INT"},
		// Function delta.
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "fn_status", Kind: "function"}, Op: sqlserver.OpAlter, Reason: "body drifted", SQL: "CREATE OR ALTER FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 2 END"},
		// View delta — declares opaque body after tables and functions.
		viewDelta("dbo", "v_orders", "SELECT 1 /* declared */"),
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Len(t, rendered.Steps, 3)

	positions := map[string]int{}
	for i, s := range rendered.Steps {
		positions[stepKey(s)] = i
	}
	require.Less(t, positions["primary:table:orders"], positions["primary:view:v_orders"])
	require.Less(t, positions["primary:function:fn_status"], positions["primary:view:v_orders"])
}

func TestConstraintAfterParentAndTargetTable(t *testing.T) {
	snap := &engine.Snapshot{}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{
		{Name: "users", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
		{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}, Constraints: []*desired.Constraint{{Name: "fk_orders_users", Kind: "foreign key", Columns: []string{"user_id"}, Target: "dbo.users", TargetColumns: []string{"id"}}}},
	}

	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "users", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[users] ([id] INT)"},
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[orders] ([id] INT)"},
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders.fk_orders_users", Kind: "constraint"}, Op: sqlserver.OpAdd, Reason: "constraint missing", SQL: "ALTER TABLE [dbo].[orders] ADD CONSTRAINT [fk_orders_users] FOREIGN KEY ([user_id]) REFERENCES [dbo].[users] ([id])"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Len(t, rendered.Steps, 3)

	pos := map[string]int{}
	for i, s := range rendered.Steps {
		pos[stepKey(s)] = i
	}
	require.Less(t, pos["primary:table:users"], pos["primary:constraint:orders.fk_orders_users"])
	require.Less(t, pos["primary:table:orders"], pos["primary:constraint:orders.fk_orders_users"])
}

func TestSynonymFollowsTarget(t *testing.T) {
	snap := &engine.Snapshot{}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "users", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Synonyms = []*desired.Synonym{{Name: "users_synonym", Target: "dbo.users"}}

	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "users", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[users] ([id] INT)"},
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "users_synonym", Kind: "synonym"}, Op: sqlserver.OpCreate, Reason: "synonym not found", SQL: "CREATE SYNONYM [dbo].[users_synonym] FOR [dbo].[users]"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	pos := map[string]int{}
	for i, s := range rendered.Steps {
		pos[stepKey(s)] = i
	}
	require.Less(t, pos["primary:table:users"], pos["primary:synonym:users_synonym"])
}

func TestGOSeparatorsAtObjectBoundariesOnly(t *testing.T) {
	snap := &engine.Snapshot{}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{
		{Name: "users", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
		{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
	}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "users", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[users] ([id] INT)"},
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[orders] ([id] INT)"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Len(t, rendered.Steps, 2)
	// One object-boundary GO — statements within an object are never GO-separated.
	require.Equal(t, 2, strings.Count(rendered.Payload, "CREATE TABLE"))
	require.Equal(t, 1, strings.Count(rendered.Payload, "\nGO\n"))
}

func TestTeardownRestoreOncePerPlan(t *testing.T) {
	// Two tables both change (DROP COLUMN) and a shared declared view — the
	// view is torn down once and restored exactly once.
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "orders"},
			{Schema: "dbo", Name: "customers"},
		},
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"},
		},
	}
	declaredView := &desired.View{Name: "v_orders", Body: "SELECT 1"}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{
		{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
		{Name: "customers", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
	}
	doc.Views = []*desired.View{declaredView}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		tableDropColumnDelta("dbo", "customers"),
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	// Teardown/restore — exactly one DROP and one CREATE VIEW.
	teardown := stepsByPhase(rendered, PhaseTeardown)
	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, teardown, 1)
	require.Len(t, restore, 1)
	require.Equal(t, "v_orders", rendered.Steps[teardown[0]].Object.Name)
	require.Equal(t, "v_orders", rendered.Steps[restore[0]].Object.Name)
	require.Contains(t, rendered.Steps[restore[0]].SQL, "CREATE VIEW [dbo].[v_orders]")
	// Body-only declared body — never a nested CREATE VIEW inside a view body.
	require.Contains(t, rendered.Steps[restore[0]].SQL, "SELECT 1")
	// Exactly one CREATE VIEW — never a nested view inside the view body.
	require.Equal(t, 1, strings.Count(rendered.Steps[restore[0]].SQL, "CREATE VIEW"))

	// The view is never a primary delta.
	_, viewPrimary := findPrimaryStep(rendered, "view", "v_orders")
	require.False(t, viewPrimary)

	// Teardown before the table changes; restore after them.
	tablePositions := map[string]int{}
	for i, s := range rendered.Steps {
		if s.Object.Kind == "table" {
			tablePositions[s.Object.Name] = i
		}
	}
	require.Less(t, teardown[0], tablePositions["orders"])
	require.Less(t, teardown[0], tablePositions["customers"])
	require.Greater(t, restore[0], tablePositions["orders"])
	require.Greater(t, restore[0], tablePositions["customers"])
}

func findPrimaryStep(rendered *Rendered, kind, name string) (Step, bool) {
	for _, s := range rendered.Steps {
		if s.Phase == PhasePrimary && strings.EqualFold(s.Object.Kind, kind) && strings.EqualFold(s.Object.Name, name) {
			return s, true
		}
	}
	return Step{}, false
}

func TestRemovedDependentDroppedByOwnDelta(t *testing.T) {
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "v_orphan", Body: "SELECT 1"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	// The view is not declared in the file.
	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	removed := stepsByPhase(rendered, PhaseRemoved)
	require.Len(t, removed, 1)
	require.Contains(t, rendered.Steps[removed[0]].SQL, "DROP VIEW [dbo].[v_orphan]")

	// No restore — the object is gone, never silently restored.
	require.Empty(t, stepsByPhase(rendered, PhaseRestore))
}

func TestChangedDependentRestoredToDeclaredDefinition(t *testing.T) {
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"},
		},
	}
	declaredView := &desired.View{Name: "v_orders", Body: "SELECT 2 /* declared */"}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{declaredView}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		viewDelta("dbo", "v_orders", "SELECT 2 /* declared */"),
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	// The changed view's drift delta is eliminated; the restore carries the
	// declared definition.
	_, viewPrimary := findPrimaryStep(rendered, "view", "v_orders")
	require.False(t, viewPrimary)
	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
	require.Contains(t, rendered.Steps[restore[0]].SQL, "SELECT 2 /* declared */")
	require.NotContains(t, rendered.Steps[restore[0]].SQL, "SELECT 1")
}

func TestSynonymFollowsRestoredView(t *testing.T) {
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"},
		},
	}
	declaredView := &desired.View{Name: "v_orders", Body: "SELECT 1"}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{declaredView}
	doc.Synonyms = []*desired.Synonym{{Name: "orders_synonym", Target: "dbo.v_orders"}}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders_synonym", Kind: "synonym"}, Op: sqlserver.OpCreate, Reason: "synonym not found", SQL: "CREATE SYNONYM [dbo].[orders_synonym] FOR [dbo].[v_orders]"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
	synonymStep, ok := findPrimaryStep(rendered, "synonym", "orders_synonym")
	require.True(t, ok, "synonym step should exist")
	require.Greater(t, positionOf(rendered, synonymStep), restore[0])
}

func positionOf(rendered *Rendered, step Step) int {
	for i, s := range rendered.Steps {
		if s.Object.Name == step.Object.Name && s.Phase == step.Phase && strings.EqualFold(s.Object.Kind, step.Object.Kind) {
			return i
		}
	}
	return -1
}

func TestTeardownRestoreRoutineWithCapturedSettings(t *testing.T) {
	snap := &engine.Snapshot{
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orders", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END", Settings: []string{"ANSI_NULLS=OFF", "QUOTED_IDENTIFIER=OFF"}},
		},
	}
	declared := &desired.Procedure{Name: "usp_orders", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END"}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Procedures = []*desired.Procedure{declared}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	// The captured non-default settings cannot be reproduced by the
	// engine's per-batch prerequisites: the restore refuses and the
	// whole plan refuses before publication — a refused restore must
	// never ship as a comment batch that drops the module.
	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "restored module captured session settings the plan cannot preserve (ANSI_NULLS OFF)")
}

func TestTeardownRestoreFunction(t *testing.T) {
	snap := &engine.Snapshot{
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "fn_status", Kind: "function", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 1 END", Settings: []string{"ANSI_NULLS=OFF"}},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Functions = []*desired.Function{{Name: "fn_status", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 1 END"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "restored module captured session settings the plan cannot preserve (ANSI_NULLS OFF)")
}

func TestQualifiedDriftMatchingKeepsOtherSchemaDeltaPrimary(t *testing.T) {
	// A drift delta for audit.v belongs to audit.v, not to the live dbo.v:
	// a name-only drift lookup lets dbo.v eliminate audit.v's delta and the
	// drift vanishes from the plan for an object it never touches.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "v", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{
		{Schema: "dbo", Name: "v", Body: "SELECT 1"},
		{Schema: "audit", Name: "v", Body: "SELECT 2"},
	}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		{Object: sqlserver.ObjectRef{Schema: "audit", Name: "v", Kind: "view"}, Op: sqlserver.OpAlter, Reason: "view body drifted", SQL: "ALTER VIEW [audit].[v] AS\nSELECT 2"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	step, primary := findPrimaryStep(rendered, "view", "v")
	require.True(t, primary, "the audit.v drift delta survives; the live dbo.v never matches it by name")
	require.Contains(t, step.SQL, "[audit].[v]")
}
func TestTeardownRestoreTrigger(t *testing.T) {
	snap := &engine.Snapshot{
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "tr_orders", Kind: "dml", ParentSchema: "dbo", ParentTable: "orders", Body: "CREATE TRIGGER [dbo].[tr_orders] ON [dbo].[orders] FOR INSERT AS BEGIN END"},
			{Schema: "", Name: "tr_ddl", Kind: "ddl", Body: "CREATE TRIGGER tr_ddl ON DATABASE FOR CREATE_TABLE AS BEGIN END"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Triggers = []*desired.Trigger{{Schema: "dbo", Name: "tr_orders", On: "dbo.orders", Body: "CREATE TRIGGER [dbo].[tr_orders] ON [dbo].[orders] FOR INSERT AS BEGIN END"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	// The declared DML trigger is restored to its declared definition.
	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
	require.Contains(t, rendered.Steps[restore[0]].SQL, "CREATE TRIGGER")
	require.Contains(t, rendered.Steps[restore[0]].SQL, "tr_orders")

	// The live-only DDL trigger is dropped by its own delta, never restored.
	removed := stepsByPhase(rendered, PhaseRemoved)
	require.Len(t, removed, 1)
	require.Contains(t, rendered.Steps[removed[0]].SQL, "DROP TRIGGER [tr_ddl]")
	require.NotContains(t, rendered.Steps[removed[0]].SQL, ".dbo.")
}

func TestRenderRefusesLegacyTriggerWithoutOn(t *testing.T) {
	snap := &engine.Snapshot{
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "tr_orders", Kind: "dml", ParentSchema: "dbo", ParentTable: "orders", Body: "CREATE TRIGGER dbo.tr_orders ON dbo.orders FOR INSERT AS BEGIN END"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Triggers = []*desired.Trigger{{Schema: "dbo", Name: "tr_orders", Body: "CREATE TRIGGER dbo.tr_orders ON dbo.orders FOR INSERT AS BEGIN END"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "tr_orders")
	require.Contains(t, err.Error(), "unknown parent")
}

func TestRemovedProcedureAndFunction(t *testing.T) {
	snap := &engine.Snapshot{
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orphan", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_orphan AS BEGIN END"},
			{Schema: "dbo", Name: "fn_orphan", Kind: "function", Body: "CREATE FUNCTION dbo.fn_orphan() RETURNS INT AS BEGIN RETURN 1 END"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	removed := stepsByPhase(rendered, PhaseRemoved)
	require.Len(t, removed, 2)
	require.Contains(t, rendered.Steps[removed[0]].SQL, "DROP PROCEDURE [dbo].[usp_orphan]")
	require.Contains(t, rendered.Steps[removed[1]].SQL, "DROP FUNCTION [dbo].[fn_orphan]")
	require.Empty(t, stepsByPhase(rendered, PhaseRestore))
}

func TestRefStringAndFmtObjectRef(t *testing.T) {
	require.Equal(t, "[name]", refString("", "name"))
	require.Equal(t, "[schema].[name]", refString("schema", "name"))
	require.Equal(t, "name", fmtObjectRef(sqlserver.ObjectRef{Name: "name"}))
	require.Equal(t, "[schema].[name]", fmtObjectRef(sqlserver.ObjectRef{Schema: "schema", Name: "name"}))
}

func TestSplitTarget(t *testing.T) {
	schema, name := splitTarget("dbo.users")
	require.Equal(t, "dbo", schema)
	require.Equal(t, "users", name)
	schema, name = splitTarget("not-qualified")
	require.Empty(t, schema)
	require.Empty(t, name)
	schema, name = splitTarget("a.b.c")
	require.Empty(t, schema)
	require.Empty(t, name)
}

func TestTeardownNoTriggerNoSteps(t *testing.T) {
	// No table delta drops a column — no teardown machinery runs, and live
	// procedural objects leave no trace in the plan.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "v_ok", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "column id drifted", SQL: "ALTER TABLE [dbo].[orders] ALTER COLUMN [id] INT NOT NULL"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Len(t, rendered.Steps, 1)
	require.Empty(t, stepsByPhase(rendered, PhaseTeardown))
	require.Empty(t, stepsByPhase(rendered, PhaseRestore))
	require.Empty(t, stepsByPhase(rendered, PhaseRemoved))
}

func TestTeardownTriggerIgnoresColumnNamedDropColumn(t *testing.T) {
	// A created column whose name happens to contain the phrase "drop column"
	// must not fire the once-per-plan teardown/restore — the trigger matches a
	// real DROP COLUMN statement, not a bracket-quoted identifier that merely
	// contains the phrase.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "v_ok", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[orders] ([id] INT, [drop column] NVARCHAR(50))"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Empty(t, stepsByPhase(rendered, PhaseTeardown))
	require.Empty(t, stepsByPhase(rendered, PhaseRestore))
	require.False(t, rendered.Destructive)
}

func TestClassificationIgnoresIndexNamedDropIndex(t *testing.T) {
	// A created index whose name contains the phrase "drop index" must not be
	// mis-classified destructive — the needles distinguish a real DROP INDEX
	// statement from an identifier containing the phrase.
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAdd, Reason: "index added", SQL: "CREATE INDEX [drop index] ON [dbo].[orders] ([id])"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.False(t, rendered.Destructive)
	require.False(t, rendered.Steps[0].Destructive)
}

func TestClassificationIgnoresIdentifierContainingBracket(t *testing.T) {
	// An identifier that itself contains "[" (e.g. a column named "drop column [x")
	// is emitted as a bracket-quoted span whose span is legal; the classification
	// and teardown trigger strip bracket-quoted spans before matching, so the
	// phrase inside the identifier cannot fire either gate.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "v_ok", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "table not found", SQL: "CREATE TABLE [dbo].[orders] ([id] INT, [drop column [x])"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.Empty(t, stepsByPhase(rendered, PhaseTeardown))
	require.Empty(t, stepsByPhase(rendered, PhaseRestore))
	require.False(t, rendered.Destructive)
	require.False(t, rendered.Steps[0].Destructive)
}

func TestUnchangedObjectIsNeverAPrimaryDelta(t *testing.T) {
	// An unchanged view is never a primary delta — only auxiliary steps.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "v_ok", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{{Name: "v_ok", Body: "SELECT 1"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	_, viewPrimary := findPrimaryStep(rendered, "view", "v_ok")
	require.False(t, viewPrimary)
}

func TestNameFoldedAcrossCase(t *testing.T) {
	// Declared vs live names fold case-insensitively.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "V_ORDERS", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{{Name: "v_orders", Body: "SELECT 1"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
}

func TestKindDriftEliminatedAndRestoredDeclaredKind(t *testing.T) {
	// The live object is a procedure; the file declares a function — the
	// comparison emits a kind-drift delta (drop + recreate as a function).
	// The teardown eliminates it and restores the declared object.
	snap := &engine.Snapshot{
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "fn_orders", Kind: "procedure", Body: "CREATE PROCEDURE dbo.fn_orders AS BEGIN END", Settings: []string{"ANSI_NULLS=ON"}},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Functions = []*desired.Function{{Name: "fn_orders", Body: "CREATE FUNCTION dbo.fn_orders() RETURNS INT AS BEGIN RETURN 1 END"}}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "fn_orders", Kind: "function"}, Op: sqlserver.OpDropRecreate, Reason: "kind drifted: declared function vs live procedure", SQL: "DROP PROCEDURE [dbo].[fn_orders];\nCREATE FUNCTION dbo.fn_orders() RETURNS INT AS BEGIN RETURN 1 END"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	_, driftPrimary := findPrimaryStep(rendered, "function", "fn_orders")
	require.False(t, driftPrimary)

	teardown := stepsByPhase(rendered, PhaseTeardown)
	require.Len(t, teardown, 1)
	require.Contains(t, rendered.Steps[teardown[0]].SQL, "DROP PROCEDURE [dbo].[fn_orders]")

	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
	require.Contains(t, rendered.Steps[restore[0]].SQL, "CREATE FUNCTION dbo.fn_orders")
	require.NotContains(t, rendered.Steps[restore[0]].SQL, "SET ANSI_NULLS", "the engine's per-batch prerequisites carry the settings, not the batch")
}

func TestTeardownOrdersDependentBeforeFunction(t *testing.T) {
	// A live view and a live function are both torn down in one plan — the
	// view (potentially referencing the function) drops first, and the
	// function is restored first. Bodies are opaque, so the graph must be
	// conservative: every non-function procedural step precedes every
	// function step.
	snap := &engine.Snapshot{
		Views:    []engine.ViewRecord{{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"}},
		Routines: []engine.RoutineRecord{{Schema: "dbo", Name: "fn_status", Kind: "function", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 1 END"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{{Name: "v_orders", Body: "SELECT 1"}}
	doc.Functions = []*desired.Function{{Name: "fn_status", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 1 END"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	torndownFirst := map[string]bool{}
	for i, s := range rendered.Steps {
		if s.Phase == PhaseTeardown && s.Object.Name == "v_orders" {
			torndownFirst["view"] = true
			_ = i
		}
	}
	require.True(t, torndownFirst["view"], "view teardown step missing")

	posOf := func(phase StepPhase, kind, name string) int {
		for i, s := range rendered.Steps {
			if s.Phase == phase && strings.EqualFold(s.Object.Kind, kind) && strings.EqualFold(s.Object.Name, name) {
				return i
			}
		}
		return -1
	}
	require.Greater(t, posOf(PhaseTeardown, "function", "fn_status"), posOf(PhaseTeardown, "view", "v_orders"), "function teardown must come after the dependent view teardown")
	require.Greater(t, posOf(PhaseRestore, "view", "v_orders"), posOf(PhaseRestore, "function", "fn_status"), "view restore must come after the function restore")
}

func TestKindDriftRestoreCarriesDeclaredKind(t *testing.T) {
	// Live procedure, declared function — the restore step's ref and SQL carry
	// the declared kind (a CREATE FUNCTION), while the teardown SQL uses the
	// live kind (DROP PROCEDURE). The graph must treat the restored function
	// as a function so a dependent view orders after it.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{
			{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"},
		},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "fn_status", Kind: "procedure", Body: "CREATE PROCEDURE dbo.fn_status AS BEGIN END"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Functions = []*desired.Function{{Name: "fn_status", Body: "CREATE FUNCTION dbo.fn_status() RETURNS INT AS BEGIN RETURN 1 END"}}
	doc.Views = []*desired.View{{Name: "v_orders", Body: "SELECT 1"}}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		viewDelta("dbo", "v_orders", "SELECT 1 /* declared */"),
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	posOf := func(phase StepPhase, kind, name string) int {
		for i, s := range rendered.Steps {
			if s.Phase == phase && strings.EqualFold(s.Object.Kind, kind) && strings.EqualFold(s.Object.Name, name) {
				return i
			}
		}
		return -1
	}

	fnRestorePos := posOf(PhaseRestore, "function", "fn_status")
	require.Greater(t, fnRestorePos, -1, "restored function missing (declared kind drives the ref)")
	fnRestore := rendered.Steps[fnRestorePos]
	require.Equal(t, "function", fnRestore.Object.Kind)
	require.Contains(t, fnRestore.SQL, "CREATE FUNCTION")

	torndownPos := posOf(PhaseTeardown, "procedure", "fn_status")
	require.Greater(t, torndownPos, -1)
	require.Contains(t, rendered.Steps[torndownPos].SQL, "DROP PROCEDURE")

	// The restored view — its declared body — comes after the restored function.
	viewRestorePos := posOf(PhaseRestore, "view", "v_orders")
	require.Greater(t, viewRestorePos, fnRestorePos)
}

func TestRestoreReasonNamesIndexesAndSettings(t *testing.T) {
	// A restored indexed view names the index re-creations in its reason — the
	// 5.7 scenario wants the index removal named in the change summary.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{{Schema: "dbo", Name: "v_orders", Body: "SELECT 1"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{{
		Name:    "v_orders",
		Body:    "SELECT 1",
		Indexes: []*desired.Index{{Name: "ix_v_orders_status", Kind: "clustered", Unique: true, Columns: []string{"status"}}},
	}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
	require.Contains(t, rendered.Steps[restore[0]].Reason, "indexes re-created: ix_v_orders_status")

	// A restored routine with non-default captured settings refuses the
	// whole plan, naming the lost setting.
	snap2 := &engine.Snapshot{
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orders", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END", Settings: []string{"ANSI_NULLS=OFF"}},
		},
	}
	doc2 := schemaDoc()
	doc2.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc2.Procedures = []*desired.Procedure{{Name: "usp_orders", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END"}}

	_, err = Render(doc2, snap2, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "restored module captured session settings the plan cannot preserve (ANSI_NULLS OFF)")
}

func TestTriggerKindDriftRestoredDeclaredKind(t *testing.T) {
	// Live DML trigger, declared DDL trigger — the drift delta is eliminated
	// and the restore re-creates the declared DDL trigger (never double-dropped
	// via a removed step plus the delta's own DROP).
	snap := &engine.Snapshot{
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "tr_orders", Kind: "dml", Body: "CREATE TRIGGER [dbo].[tr_orders] ON [dbo].[orders] FOR INSERT AS BEGIN END"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.DDLTriggers = []*desired.Trigger{{Name: "tr_orders", Body: "CREATE TRIGGER tr_orders ON DATABASE FOR CREATE_TABLE AS BEGIN END"}}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		{Object: sqlserver.ObjectRef{Schema: "", Name: "tr_orders", Kind: "ddl_trigger"}, Op: sqlserver.OpDropRecreate, Reason: "kind drifted", SQL: "DROP TRIGGER [dbo].[tr_orders];\nCREATE TRIGGER tr_orders ON DATABASE FOR CREATE_TABLE AS BEGIN END"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	// Exactly one DROP — the teardown — and the delta's own DROP never survives.
	var drops int
	for _, s := range rendered.Steps {
		if strings.Contains(s.SQL, "DROP TRIGGER") {
			drops++
		}
	}
	require.Equal(t, 1, drops, "the drift delta's own DROP must be eliminated")

	// The restore re-creates the declared DDL trigger.
	restore := stepsByPhase(rendered, PhaseRestore)
	require.Len(t, restore, 1)
	require.Equal(t, "ddl_trigger", rendered.Steps[restore[0]].Object.Kind)
	require.Contains(t, rendered.Steps[restore[0]].SQL, "CREATE TRIGGER tr_orders ON DATABASE")

	// No removed step — the live object is not dropped twice.
	require.Empty(t, stepsByPhase(rendered, PhaseRemoved))
}

func TestNonDefaultSchemaLiveObjectIsNotDeclaredCounterpart(t *testing.T) {
	// A live view in another schema whose name matches a declared view is a
	// different object: the declared view is never eliminated, never torn down
	// and restored as the live one — it renders its own CREATE delta, while
	// the live object is dropped by its own delta.
	snap := &engine.Snapshot{
		Views: []engine.ViewRecord{
			{Schema: "staging", Name: "v_orders", Body: "SELECT 1"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{{Name: "v_orders", Body: "SELECT 2 /* declared */"}}

	deltas := []sqlserver.Delta{
		tableDropColumnDelta("dbo", "orders"),
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "v_orders", Kind: "view"}, Op: sqlserver.OpCreate, Reason: "view not found in the live database", SQL: "CREATE VIEW [dbo].[v_orders] AS\nSELECT 2 /* declared */"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)

	// The declared view's primary delta survives.
	_, viewPrimary := findPrimaryStep(rendered, "view", "v_orders")
	require.True(t, viewPrimary, "declared view must not be eliminated")

	// The live view is dropped by its own delta — never restored as the
	// declared object.
	removed := stepsByPhase(rendered, PhaseRemoved)
	require.Len(t, removed, 1)
	require.Contains(t, rendered.Steps[removed[0]].SQL, "DROP VIEW [staging].[v_orders]")
	require.Empty(t, stepsByPhase(rendered, PhaseRestore))
}

func TestNilDefaultSchemaRefusal(t *testing.T) {
	doc := schemaDoc()
	doc.DefaultSchema = ""
	_, err := Render(doc, &engine.Snapshot{}, nil, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "default_schema")
}

func TestDoubleDeclaredTriggerRefused(t *testing.T) {
	// The file declares the same trigger name as both a DML and a DDL trigger
	// against a live object — the file is not renderable (the restore would
	// re-create only one of the two); the planner refuses loudly.
	snap := &engine.Snapshot{
		Triggers: []engine.TriggerRecord{
			{Schema: "dbo", Name: "tr_orders", Kind: "dml", Body: "CREATE TRIGGER [dbo].[tr_orders] ON [dbo].[orders] FOR INSERT AS BEGIN END"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Triggers = []*desired.Trigger{{Name: "tr_orders", Body: "CREATE TRIGGER [dbo].[tr_orders] ON [dbo].[orders] FOR INSERT AS BEGIN END"}}
	doc.DDLTriggers = []*desired.Trigger{{Name: "tr_orders", Body: "CREATE TRIGGER tr_orders ON DATABASE FOR CREATE_TABLE AS BEGIN END"}}

	deltas := []sqlserver.Delta{tableDropColumnDelta("dbo", "orders")}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "both a DML and a DDL trigger")
}

func TestRefusedFragmentIsRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "temporal declared off but live is temporal — disabling SYSTEM_VERSIONING is refused", SQL: "/* refused: disabling SYSTEM_VERSIONING is not allowed */"},
	}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "disabling SYSTEM_VERSIONING is refused")
}

func TestRevertPartitioningFragmentIsRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "live table is partitioned; the declaration does not declare partitioning", SQL: "/* refused: reverting partitioning requires drop+recreate — planner refuses */"},
	}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "declaration does not declare partitioning")
}

func TestNoNextUsedFragmentIsRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "partition function dbo.pf_orders must change: scheme dbo.ps_orders has no NEXT USED", SQL: "/* refused: scheme dbo.ps_orders has no NEXT USED */"},
	}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "has no NEXT USED")
}

func TestSignedModuleInPlaceChangeIsRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orders", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END", Signed: true},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Procedures = []*desired.Procedure{{Name: "usp_orders", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN SELECT 2 END"}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "usp_orders", Kind: "procedure"}, Op: sqlserver.OpAlter, Reason: "body drifted", SQL: "CREATE OR ALTER PROCEDURE dbo.usp_orders AS BEGIN SELECT 2 END"},
	}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "usp_orders is signed")
}

func TestSignedModuleDropRecreateIsRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orders", Kind: "function", Body: "CREATE FUNCTION dbo.usp_orders() RETURNS INT AS BEGIN RETURN 1 END", Signed: true},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Procedures = []*desired.Procedure{{Name: "usp_orders", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END"}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "usp_orders", Kind: "procedure"}, Op: sqlserver.OpDropRecreate, Reason: "kind drifted", SQL: "DROP FUNCTION [dbo].[usp_orders];\nCREATE PROCEDURE dbo.usp_orders AS BEGIN END"},
	}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "usp_orders is signed")
}

func TestSignedModuleViewDeltaIsNotRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orders", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END", Signed: true},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Views = []*desired.View{{Name: "usp_orders", Body: "SELECT 1"}}
	deltas := []sqlserver.Delta{
		viewDelta("dbo", "usp_orders", "SELECT 1"),
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.NotNil(t, rendered)
}

func TestSignedModuleCreateIsRendered(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Procedures = []*desired.Procedure{{Name: "usp_missing", Body: "CREATE PROCEDURE dbo.usp_missing AS BEGIN END"}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "usp_missing", Kind: "procedure"}, Op: sqlserver.OpCreate, Reason: "procedure not found", SQL: "CREATE PROCEDURE dbo.usp_missing AS BEGIN END"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.False(t, rendered.Destructive)
}

func TestSignedModuleTeardownIsRefused(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
		Routines: []engine.RoutineRecord{
			{Schema: "dbo", Name: "usp_orders", Kind: "procedure", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END", Signed: true},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	doc.Procedures = []*desired.Procedure{{Name: "usp_orders", Body: "CREATE PROCEDURE dbo.usp_orders AS BEGIN END"}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpDropRecreate, Reason: "column removed", SQL: "ALTER TABLE [dbo].[orders] DROP COLUMN [legacy]"},
	}

	_, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "usp_orders is signed")
}

func TestClassificationFollowsEmittedOperations(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{
			{Schema: "dbo", Name: "orders"},
			{Schema: "dbo", Name: "customers"},
		},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{
		{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
		{Name: "customers", Columns: []*desired.Column{{Name: "id", Type: "int"}}},
	}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpDropRecreate, Reason: "column removed", SQL: "ALTER TABLE [dbo].[orders] DROP COLUMN [legacy]"},
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "customers", Kind: "table"}, Op: sqlserver.OpAdd, Reason: "index added", SQL: "CREATE INDEX [ix_customers_id] ON [dbo].[customers] ([id])"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.True(t, rendered.Destructive)
	require.True(t, rendered.Steps[0].Destructive)
	require.False(t, rendered.Steps[1].Destructive)
}

func TestTypeNarrowingIsDestructive(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAlter, Reason: "column id drifted: type narrowed: int vs live bigint", SQL: "ALTER TABLE [dbo].[orders] ALTER COLUMN [id] INT NOT NULL"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.True(t, rendered.Destructive)
	require.True(t, rendered.Steps[0].Destructive)
}

func TestNonDestructivePrimaryIsNonDestructive(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpAdd, Reason: "column added", SQL: "ALTER TABLE [dbo].[orders] ADD [code] NVARCHAR(20) NOT NULL DEFAULT ''"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.False(t, rendered.Destructive)
	require.False(t, rendered.Steps[0].Destructive)
}

func TestAdditivePartitionedTableIsNonDestructive(t *testing.T) {
	snap := &engine.Snapshot{
		Tables: []engine.TableRecord{{Schema: "dbo", Name: "orders"}},
	}
	doc := schemaDoc()
	doc.Tables = []*desired.Table{{Name: "orders", Columns: []*desired.Column{{Name: "id", Type: "int"}}}}
	deltas := []sqlserver.Delta{
		{Object: sqlserver.ObjectRef{Schema: "dbo", Name: "orders", Kind: "table"}, Op: sqlserver.OpCreate, Reason: "partitioned table added", SQL: "CREATE PARTITION FUNCTION [dbo].[pf_orders](int) AS RANGE LEFT FOR VALUES (5);\nCREATE PARTITION SCHEME [pf_orders_scheme] AS PARTITION [pf_orders] TO ([PRIMARY], [PRIMARY])"},
	}

	rendered, err := Render(doc, snap, deltas, sqlserver.SynonymResult{})
	require.NoError(t, err)
	require.False(t, rendered.Destructive)
	require.False(t, rendered.Steps[0].Destructive)
}
