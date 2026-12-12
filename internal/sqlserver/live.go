// Live go-mssqldb adapter. This file is the only place the engine touches a
// network: every read method opens one short-lived connection over the
// $STRATA_MSSQL_DSN go-mssqldb connection string, runs one catalog query,
// and closes before returning. Nothing here mutates the database — reads are
// plain SELECT queries and batch execution runs entirely inside a
// transaction the engine owns.
//
// Scope, honestly stated:
//   - Only user objects are recorded: the fixed system schemas (sys, guest,
//     INFORMATION_SCHEMA) and the fixed-role schemas (db_accessadmin,
//     db_backupoperator, db_datareader, db_datawriter, db_ddladmin,
//     db_denydatareader, db_denydatawriter, db_owner, db_securityadmin) are
//     excluded by exact name so the drift layer never reports a fixed role
//     as "not declared". A user-created schema whose name happens to start
//     with "db_" is kept — the filter does not over-exclude.
//   - Routines: SQL_STORED_PROCEDURE, SQL_SCALAR_FUNCTION and
//     SQL_TABLE_VALUED_FUNCTION. CLR procedures/functions (type_desc
//     CLR_*) are excluded — the engine does not model CLR modules.
//   - Partition functions/schemes are recorded from the catalog facts SQL
//     Server attests: name, boundary values, boundary direction, fanout and
//     the attached function. SQL Server exposes no readable definition text
//     (OBJECT_DEFINITION returns NULL for these) — the definition string is
//     reconstructed from those facts (a RANGE function's boundary values are
//     rendered as SQL string literals; an HASH function carries its bucket
//     count), and the NEXT USED filegroup is not attested by any catalog, so
//     it is reported empty and the planner refuses honestly rather than guess.
//   - Partition function arguments: the catalog does not record the input
//     type either, so the definition is reconstructed without the argument
//     list — legal per the parser, which only needs the AS body.
//   - A temporal table is temporal iff its temporal_type is 2
//     (SYSTEM_VERSIONED_TEMPORAL_TABLE); its history table is the table named
//     by history_table_id. The history table itself is recorded as an
//     ordinary (non-temporal) table so a reader can resolve it.
//   - A table is reported partitioned iff an index on it sits on a
//     user-created partition scheme (the index's data space equals an
//     explicit scheme's data space) — SQL Server exposes no is_partitioned
//     column.
//   - Routine definition settings come from sys.sql_modules (QUOTED_IDENTIFIER
//     and ANSI_NULLS); triggers carry no settings. A module is recorded as
//     signed iff the catalog's signature facts attest it — SQL Server carries
//     no certificate/asymmetric-key column on the module itself, so the
//     engine asks sys.fn_check_object_signatures for each database
//     certificate and asymmetric key.
//   - A synonym's recorded target is parsed from base_object_name by part
//     count: two parts = "two-part" (supported), three = "three-part"
//     (unsupported), four = "four-part" (unsupported); the base schema and
//     object are taken from the last two parts.
//   - User-defined table types (sys.types.is_table_type = 1) are excluded:
//     the engine and the desired file model plain data types only.
package sqlserver

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"time"

	_ "github.com/microsoft/go-mssqldb"

	"strata/internal/engine"
)

// envDSNVar is the environment variable carrying the go-mssqldb connection
// string. The connection string is read lazily per invocation so a missing
// one fails the named call rather than the CLI at startup — and so no
// credential ever lands in the project files or the plan artifact (the
// string is never recorded; the opaque target stays the CLI-supplied
// identity).
const envDSNVar = "STRATA_MSSQL_DSN"

// connectBound caps the initial connection handshake; the whole read is
// already bounded by the snapshot's 30s bound via the derived context.
const connectBound = 10 * time.Second

// userSchemaNames are the fixed system schemas (sys, guest,
// INFORMATION_SCHEMA) and the fixed-role schemas excluded from the
// user-object sections. The fixed-role schema set is a finite, documented
// list — the filter is exact-name, so a user-created schema whose name
// starts with "db_" (e.g. db_analytics) is kept, not silently excluded.
var userSchemaNames = []string{
	"sys", "guest", "INFORMATION_SCHEMA",
	"db_accessadmin", "db_backupoperator", "db_datareader", "db_datawriter",
	"db_ddladmin", "db_denydatareader", "db_denydatawriter", "db_owner",
	"db_securityadmin",
}

// userSchemaFilterFor renders the exact-name exclusion predicate over
// userSchemaNames for one schema-name column expression.
func userSchemaFilterFor(column string) string {
	quoted := make([]string, len(userSchemaNames))
	for i, n := range userSchemaNames {
		quoted[i] = "'" + n + "'"
	}
	return fmt.Sprintf("%s NOT IN (%s)", column, strings.Join(quoted, ","))
}

// userSchemaFilter is userSchemaFilterFor for the s.name schema alias the
// user-object sections query with.
var userSchemaFilter = userSchemaFilterFor("s.name")

// liveSQL is the go-mssqldb-backed Live seam. The engine is stateless: each
// call opens and closes its own connection, and the CLI is one short-lived
// process per command.
type liveSQL struct{}

// liveFromEnv returns the live adapter. The DSN is read lazily inside open()
// — a missing variable fails the named read with a readable error, never a
// panic or a silent no-op.
func liveFromEnv() Live { return &liveSQL{} }

func (l *liveSQL) open(ctx context.Context) (*sql.DB, error) {
	dsn := strings.TrimSpace(os.Getenv(envDSNVar))
	if dsn == "" {
		return nil, fmt.Errorf("live SQL Server adapter: no connection string — set %s to a go-mssqldb connection string", envDSNVar)
	}
	db, err := sql.Open("sqlserver", dsn)
	if err != nil {
		return nil, fmt.Errorf("live SQL Server adapter: %w", err)
	}
	ping, cancel := context.WithTimeout(ctx, connectBound)
	err = db.PingContext(ping)
	cancel()
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("live SQL Server adapter: cannot connect to SQL Server: %w", err)
	}
	return db, nil
}

// --- helpers -------------------------------------------------------------------

// columnTypeString rebuilds a column's type string from the facts SQL Server
// stores for it. The rendering targets SQL Server's own display so a file
// declaring the same type compares clean.
func columnTypeString(typeName string, maxLength, precision, scale int) string {
	switch strings.ToLower(typeName) {
	case "char":
		return fmt.Sprintf("char(%d)", maxLength)
	case "varchar":
		if maxLength == -1 {
			return "varchar(max)"
		}
		return fmt.Sprintf("varchar(%d)", maxLength)
	case "nchar":
		return fmt.Sprintf("nchar(%d)", maxLength/2)
	case "nvarchar":
		if maxLength == -1 {
			return "nvarchar(max)"
		}
		return fmt.Sprintf("nvarchar(%d)", maxLength/2)
	case "binary":
		if maxLength == -1 {
			return "binary(max)"
		}
		return fmt.Sprintf("binary(%d)", maxLength)
	case "varbinary":
		if maxLength == -1 {
			return "varbinary(max)"
		}
		return fmt.Sprintf("varbinary(%d)", maxLength)
	case "decimal", "numeric":
		// decimal/numeric default to 18,0 — the bare form is the catalog's
		// own display of that default. Render the actual type name: the
		// catalog attests numeric, never decimal, for numeric columns.
		if precision == 18 && scale == 0 {
			return strings.ToLower(typeName)
		}
		return fmt.Sprintf("%s(%d,%d)", strings.ToLower(typeName), precision, scale)
	case "datetime2", "time", "datetimeoffset":
		// Scale 7 is the documented default for all three — the bare form
		// is the catalog's own display of that default.
		if scale == 7 {
			return strings.ToLower(typeName)
		}
		return fmt.Sprintf("%s(%d)", strings.ToLower(typeName), scale)
	case "float":
		// Precision 53 is the documented default — the bare form is the
		// catalog's own display of that default.
		if precision == 53 {
			return "float"
		}
		return fmt.Sprintf("float(%d)", precision)
	case "sysname":
		return "sysname"
	default:
		return typeName
	}
}

// ReadMetadataVisibility attests whether the current login can establish
// complete metadata visibility for the connected database. It is true when the
// login is a server sysadmin, a member of the database's db_owner role, or
// holds database-level VIEW DEFINITION — and, unless the login is sysadmin or
// db_owner, no object- or schema-level VIEW DEFINITION DENY applies to it.
//
// The broad-visibility predicate leaves the catalog views unfiltered except
// under object- or schema-level DENYs: a VIEW DEFINITION DENY granted to the
// login, to any role it belongs to (nested membership included), or to PUBLIC
// silently removes rows from the catalog views even when the predicate
// passes — a filtered catalog, never a claim of an empty database. Those
// grantees are exhaustively enumerable relationally, so a SQL-authenticated
// session refuses on exactly those.
//
// A Windows-authenticated session additionally aggregates denials held by its
// Windows groups through the connection token — a path sys.database_role_members
// never records — so for such sessions any object- or schema-level VIEW
// DEFINITION DENY in the database refuses the attestation; over-refusal is the
// safe direction. sysadmin and db_owner are exempt: server-level checks and
// database-wide ownership keep their reads unfiltered under such DENYs
// (verified live). False means the catalog may be filtered and a snapshot
// built from it cannot be trusted to be complete.
func (l *liveSQL) ReadMetadataVisibility(ctx context.Context) (bool, error) {
	db, err := l.open(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Close() }()

	var complete, denyFiltered int
	err = db.QueryRowContext(ctx, `
WITH principal_roles AS (
    SELECT role_principal_id
    FROM sys.database_role_members
    WHERE member_principal_id = DATABASE_PRINCIPAL_ID()
    UNION ALL
    SELECT rm.role_principal_id
    FROM sys.database_role_members rm
    JOIN principal_roles pr ON rm.member_principal_id = pr.role_principal_id
)
SELECT CASE WHEN
        IS_SRVROLEMEMBER('sysadmin') = 1
     OR IS_MEMBER('db_owner') = 1
     OR HAS_PERMS_BY_NAME(DB_NAME(), 'DATABASE', 'VIEW DEFINITION') = 1
THEN 1 ELSE 0 END,
       CASE WHEN IS_SRVROLEMEMBER('sysadmin') = 1
              OR IS_MEMBER('db_owner') = 1
            THEN 0
            WHEN EXISTS (SELECT 1 FROM sys.server_principals sp
                         WHERE sp.sid = SUSER_SID() AND sp.type IN ('G', 'U'))
                 AND EXISTS (SELECT 1
                             FROM sys.database_permissions dp
                             WHERE dp.state = 'D'
                               AND dp.permission_name = 'VIEW DEFINITION'
                               AND dp.major_id <> 0)
            THEN 1
            WHEN EXISTS (
                 SELECT 1
                 FROM sys.database_permissions dp
                 WHERE dp.state = 'D'
                   AND dp.permission_name = 'VIEW DEFINITION'
                   AND dp.major_id <> 0
                   AND (dp.grantee_principal_id = DATABASE_PRINCIPAL_ID()
                        OR dp.grantee_principal_id IN (SELECT role_principal_id FROM principal_roles)
                        OR dp.grantee_principal_id = (SELECT principal_id
                                                       FROM sys.database_principals
                                                       WHERE name = 'public')))
            THEN 1 ELSE 0 END`).Scan(&complete, &denyFiltered)
	if err != nil {
		return false, err
	}
	return complete == 1 && denyFiltered == 0, nil
}

// --- sections: 1-3 ────────────────────────────────────────────────────────────

func (l *liveSQL) ReadSchemas(ctx context.Context) ([]engine.SchemaRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `SELECT s.name FROM sys.schemas s WHERE `+userSchemaFilter+` ORDER BY s.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.SchemaRecord
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, err
		}
		out = append(out, engine.SchemaRecord{Name: name})
	}
	return out, rows.Err()
}

func (l *liveSQL) ReadTables(ctx context.Context) ([]engine.TableRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       t.temporal_type AS temporal_type,
       h.name AS history_table_name,
       ps.name AS scheme_name,
       pf.name AS function_name
FROM sys.tables t
JOIN sys.schemas s ON s.schema_id = t.schema_id
LEFT JOIN sys.tables h ON h.object_id = t.history_table_id
LEFT JOIN sys.indexes i ON i.object_id = t.object_id AND i.type IN (0, 1)
LEFT JOIN sys.partition_schemes ps ON ps.data_space_id = i.data_space_id AND ps.is_default = 0 AND ps.is_system = 0
LEFT JOIN sys.partition_functions pf ON pf.function_id = ps.function_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, i.index_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type key struct{ schema, table string }
	byKey := map[key]*engine.TableRecord{}
	var order []key
	for rows.Next() {
		var schemaName, tableName string
		var temporalType int
		var history, scheme, functionName sql.NullString
		if err := rows.Scan(&schemaName, &tableName, &temporalType, &history, &scheme, &functionName); err != nil {
			return nil, err
		}
		k := key{schemaName, tableName}
		rec, ok := byKey[k]
		if !ok {
			rec = &engine.TableRecord{
				Schema:   schemaName,
				Name:     tableName,
				Temporal: temporalType == 2, // SYSTEM_VERSIONED_TEMPORAL_TABLE
			}
			byKey[k] = rec
			order = append(order, k)
		}
		if history.Valid && history.String != "" {
			rec.TemporalHistoryTable = history.String
		}
		if scheme.Valid && scheme.String != "" {
			rec.Partitioned = true
			rec.PartitionScheme = scheme.String
			if functionName.Valid {
				rec.PartitionFunction = functionName.String
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]engine.TableRecord, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

func (l *liveSQL) ReadColumns(ctx context.Context) ([]engine.ColumnRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       c.name AS column_name,
       type_name(c.user_type_id) AS type_name_rendered,
       c.max_length AS max_length,
       c.precision AS precision,
       c.scale AS scale,
       COALESCE(c.collation_name, '') AS collation_name,
       CONVERT(bit, c.is_nullable) AS is_nullable,
       c.is_identity AS is_identity,
       c.is_computed AS is_computed,
       c.is_sparse AS is_sparse,
       COALESCE(i.seed_value, 0) AS identity_seed,
       COALESCE(i.increment_value, 0) AS identity_increment,
       COALESCE(cc.definition, '') AS computed_expression,
       CONVERT(bit, COALESCE(cc.is_persisted, 0)) AS is_persisted
FROM sys.columns c
JOIN sys.tables t ON t.object_id = c.object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
LEFT JOIN sys.identity_columns i ON i.object_id = c.object_id AND i.column_id = c.column_id
LEFT JOIN sys.computed_columns cc ON cc.object_id = c.object_id AND cc.column_id = c.column_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, c.column_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var out []engine.ColumnRecord
	for rows.Next() {
		var schemaName, tableName, columnName, rendered, collation string
		var maxLength, precision, scale int
		var isNullable, isIdentity, isComputed, isSparse, isPersisted bool
		var identitySeed, identityIncrement int64
		var computedExpression string
		if err := rows.Scan(&schemaName, &tableName, &columnName, &rendered, &maxLength, &precision, &scale, &collation, &isNullable, &isIdentity, &isComputed, &isSparse, &identitySeed, &identityIncrement, &computedExpression, &isPersisted); err != nil {
			return nil, err
		}
		rec := engine.ColumnRecord{
			Schema:             schemaName,
			Table:              tableName,
			Name:               columnName,
			Type:               columnTypeString(rendered, maxLength, precision, scale),
			Collation:          collation,
			Nullable:           isNullable,
			IsIdentity:         isIdentity,
			ComputedExpression: computedExpression,
			Persisted:          isPersisted,
			Sparse:             isSparse,
		}
		if isIdentity {
			rec.IdentitySeed = identitySeed
			rec.IdentityIncrement = identityIncrement
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (l *liveSQL) ReadIndexes(ctx context.Context) ([]engine.IndexRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       i.name AS index_name,
       i.type AS index_type,
       i.is_unique AS is_unique,
       COALESCE(i.filter_definition, '') AS filter_definition,
       ic.key_ordinal AS key_ordinal,
       col.name AS column_name,
       ic.is_descending_key AS is_descending_key,
       ic.is_included_column AS is_included_column
FROM sys.indexes i
-- User tables and views both carry indexes; view indexes enter the
-- snapshot under the view's name so the procedural comparison can carry
-- omitted facts or refuse on a view-index rebuild.
JOIN sys.objects t ON t.object_id = i.object_id AND t.type IN ('U', 'V')
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.index_columns ic ON ic.index_id = i.index_id AND ic.object_id = i.object_id
JOIN sys.columns col ON col.object_id = ic.object_id AND col.column_id = ic.column_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND i.name IS NOT NULL
  -- Key-constraint backing indexes (primary key / unique) are implied by the
  -- constraint the engine models — they are never reported as independent
  -- indexes, and never reach the extra-object report.
  AND NOT EXISTS (SELECT 1 FROM sys.key_constraints k WHERE k.unique_index_id = i.index_id)
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, i.name, ic.is_included_column, ic.key_ordinal, ic.index_column_id`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type indexKey struct{ schema, table, name string }
	byKey := map[indexKey]*engine.IndexRecord{}
	var order []indexKey
	for rows.Next() {
		var schemaName, tableName, indexName string
		var indexType int
		var isUnique, isDesc, isIncluded bool
		var filterDefinition string
		var keyOrdinal int
		var columnName string
		if err := rows.Scan(&schemaName, &tableName, &indexName, &indexType, &isUnique, &filterDefinition, &keyOrdinal, &columnName, &isDesc, &isIncluded); err != nil {
			return nil, err
		}
		k := indexKey{schemaName, tableName, indexName}
		rec, ok := byKey[k]
		if !ok {
			rec = &engine.IndexRecord{
				Schema:           schemaName,
				Table:            tableName,
				Name:             indexName,
				Kind:             "nonclustered",
				IsUnique:         isUnique,
				FilterExpression: filterDefinition,
			}
			if indexType == 1 {
				rec.Kind = "clustered"
			}
			byKey[k] = rec
			order = append(order, k)
		}
		if isIncluded {
			rec.Included = append(rec.Included, columnName)
			continue
		}
		rec.Keys = append(rec.Keys, columnName)
		if isDesc {
			rec.KeyDirections = append(rec.KeyDirections, "desc")
		} else {
			rec.KeyDirections = append(rec.KeyDirections, "asc")
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := make([]engine.IndexRecord, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

func (l *liveSQL) ReadConstraints(ctx context.Context) ([]engine.ConstraintRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	var out []engine.ConstraintRecord

	// Primary keys and unique constraints — one pass, one record per
	// constraint, columns through the constraint's unique index.
	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       k.name AS constraint_name,
       k.type_desc AS type_desc,
       k.is_enforced AS is_enforced,
       col.name AS column_name
FROM sys.key_constraints k
JOIN sys.tables t ON t.object_id = k.parent_object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.indexes ix ON ix.index_id = k.unique_index_id AND ix.object_id = k.parent_object_id
JOIN sys.index_columns ic ON ic.index_id = ix.index_id AND ic.object_id = ix.object_id AND ic.is_included_column = 0
JOIN sys.columns col ON col.object_id = ic.object_id AND col.column_id = ic.column_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, k.name, ic.key_ordinal`)
	if err != nil {
		return nil, err
	}
	type keyConstraintKey struct{ schema, table, name string }
	keyByKey := map[keyConstraintKey]*engine.ConstraintRecord{}
	var keyOrder []keyConstraintKey
	for rows.Next() {
		var schemaName, tableName, name, typeDesc, columnName string
		var isEnforced bool
		if err := rows.Scan(&schemaName, &tableName, &name, &typeDesc, &isEnforced, &columnName); err != nil {
			return nil, err
		}
		k := keyConstraintKey{schemaName, tableName, name}
		rec, ok := keyByKey[k]
		if !ok {
			kind := "unique"
			if strings.EqualFold(typeDesc, "PRIMARY_KEY_CONSTRAINT") {
				kind = "primary key"
			}
			rec = &engine.ConstraintRecord{
				Schema:  schemaName,
				Table:   tableName,
				Name:    name,
				Kind:    kind,
				Enabled: isEnforced,
			}
			keyByKey[k] = rec
			keyOrder = append(keyOrder, k)
		}
		rec.Columns = append(rec.Columns, columnName)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, k := range keyOrder {
		out = append(out, *keyByKey[k])
	}

	// Foreign keys — one pass per (constraint, column) pair.
	fkRows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       f.name AS constraint_name,
       f.is_disabled AS is_disabled,
       f.is_not_trusted AS is_not_trusted,
       f.delete_referential_action_desc AS delete_action,
       f.update_referential_action_desc AS update_action,
       rs.name AS referenced_schema,
       rt.name AS referenced_table,
       sc.name AS parent_column,
       rc.name AS referenced_column,
       f.object_id AS fk_object_id
FROM sys.foreign_keys f
JOIN sys.tables t ON t.object_id = f.parent_object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.tables rt ON rt.object_id = f.referenced_object_id
JOIN sys.schemas rs ON rs.schema_id = rt.schema_id
LEFT JOIN sys.foreign_key_columns fkc ON fkc.constraint_object_id = f.object_id
LEFT JOIN sys.columns sc ON sc.object_id = fkc.parent_object_id AND sc.column_id = fkc.parent_column_id
LEFT JOIN sys.columns rc ON rc.object_id = fkc.referenced_object_id AND rc.column_id = fkc.referenced_column_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, f.name, fkc.constraint_column_id`)
	if err != nil {
		return nil, err
	}
	fkByID := map[int64]*engine.ConstraintRecord{}
	var fkOrder []int64
	for fkRows.Next() {
		var schemaName, tableName, name string
		var isDisabled, isNotTrusted bool
		var deleteAction, updateAction, refSchema, refTable, parentColumn, refColumn string
		var fkObjectID int64
		if err := fkRows.Scan(&schemaName, &tableName, &name, &isDisabled, &isNotTrusted, &deleteAction, &updateAction, &refSchema, &refTable, &parentColumn, &refColumn, &fkObjectID); err != nil {
			return nil, err
		}
		rec, ok := fkByID[fkObjectID]
		if !ok {
			rec = &engine.ConstraintRecord{
				Schema:            schemaName,
				Table:             tableName,
				Name:              name,
				Kind:              "foreign key",
				DeleteAction:      deleteAction,
				UpdateAction:      updateAction,
				ReferencedSchema:  refSchema,
				ReferencedTable:   refTable,
				ReferencedColumns: []string{},
				Columns:           []string{},
				Enabled:           !isDisabled,
				Untrusted:         isNotTrusted,
			}
			fkByID[fkObjectID] = rec
			fkOrder = append(fkOrder, fkObjectID)
		}
		rec.Columns = append(rec.Columns, parentColumn)
		rec.ReferencedColumns = append(rec.ReferencedColumns, refColumn)
	}
	_ = fkRows.Close()
	if err := fkRows.Err(); err != nil {
		return nil, err
	}
	for _, id := range fkOrder {
		out = append(out, *fkByID[id])
	}

	// Check constraints — parent_column_id resolves to the column the check
	// governs (NULL for a multi-column check, honestly left empty).
	chkRows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       c.name AS constraint_name,
       c.definition AS definition,
       c.is_disabled AS is_disabled,
       c.is_not_trusted AS is_not_trusted,
       COALESCE(cl.name, '') AS parent_column
FROM sys.check_constraints c
JOIN sys.tables t ON t.object_id = c.parent_object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
LEFT JOIN sys.columns cl ON cl.object_id = c.parent_object_id AND cl.column_id = c.parent_column_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, c.name`)
	if err != nil {
		return nil, err
	}
	for chkRows.Next() {
		var schemaName, tableName, name, definition, parentColumn string
		var isDisabled, isNotTrusted bool
		if err := chkRows.Scan(&schemaName, &tableName, &name, &definition, &isDisabled, &isNotTrusted, &parentColumn); err != nil {
			return nil, err
		}
		rec := engine.ConstraintRecord{
			Schema:     schemaName,
			Table:      tableName,
			Name:       name,
			Kind:       "check",
			Expression: definition,
			Enabled:    !isDisabled,
			Untrusted:  isNotTrusted,
		}
		if parentColumn != "" {
			rec.Columns = []string{parentColumn}
		}
		out = append(out, rec)
	}
	_ = chkRows.Close()
	if err := chkRows.Err(); err != nil {
		return nil, err
	}

	// Default constraints.
	defRows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS table_name,
       d.name AS constraint_name,
       d.definition AS definition,
       COALESCE(cl.name, '') AS parent_column
FROM sys.default_constraints d
JOIN sys.tables t ON t.object_id = d.parent_object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
LEFT JOIN sys.columns cl ON cl.object_id = d.parent_object_id AND cl.column_id = d.parent_column_id
WHERE t.parent_object_id IN (0, NULL)
  AND t.is_ms_shipped = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name, d.name`)
	if err != nil {
		return nil, err
	}
	for defRows.Next() {
		var schemaName, tableName, name, definition, parentColumn string
		if err := defRows.Scan(&schemaName, &tableName, &name, &definition, &parentColumn); err != nil {
			return nil, err
		}
		rec := engine.ConstraintRecord{
			Schema:     schemaName,
			Table:      tableName,
			Name:       name,
			Kind:       "default",
			Expression: definition,
			Enabled:    true,
		}
		if parentColumn != "" {
			rec.Columns = []string{parentColumn}
		}
		out = append(out, rec)
	}
	_ = defRows.Close()
	if err := defRows.Err(); err != nil {
		return nil, err
	}

	return out, nil
}

func (l *liveSQL) ReadTypes(ctx context.Context) ([]engine.TypeRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	// The alias's base is its underlying system type — type_name of the
	// system_type_id, never of the alias's own user_type_id, which would
	// report every alias as its own name. The alias row carries the
	// definition's size, precision, scale, and nullability. An
	// assembly-backed row (a CLR user-defined type) attests no system base:
	// its system_type_id is the 240 assembly marker, for which type_name is
	// NULL, and id 0 renders the "void type" garbage — so the base comes
	// back empty (unattested), never a hard scan failure or a fabricated
	// name. The refusal or skip for such a kind is the completeness
	// layer's decision, made on the attested facts.
	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS type_name,
       CASE WHEN t.is_assembly_type = 1 THEN ''
            ELSE COALESCE(type_name(t.system_type_id), '') END AS base_type,
       t.max_length AS max_length,
       t.precision AS precision,
       t.scale AS scale,
       CONVERT(bit, t.is_nullable) AS is_nullable
FROM sys.types t
JOIN sys.schemas s ON s.schema_id = t.schema_id
WHERE t.is_user_defined = 1
  AND t.is_table_type = 0
  AND `+userSchemaFilter+`
ORDER BY s.name, t.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.TypeRecord
	for rows.Next() {
		var schemaName, typeName, baseType string
		var maxLength, precision, scale int
		var isNullable bool
		if err := rows.Scan(&schemaName, &typeName, &baseType, &maxLength, &precision, &scale, &isNullable); err != nil {
			return nil, err
		}
		out = append(out, engine.TypeRecord{
			Schema:    schemaName,
			Name:      typeName,
			Base:      columnTypeString(baseType, maxLength, precision, scale),
			MaxLength: maxLength,
			Precision: precision,
			Scale:     scale,
			Nullable:  isNullable,
		})
	}
	return out, rows.Err()
}

func (l *liveSQL) ReadSequences(ctx context.Context) ([]engine.SequenceRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	// The data type is the sequence's full definition: the parameterized
	// form the catalog's precision and scale render, so a declared
	// decimal(19,0) compares against the same canonical spelling.
	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       q.name AS sequence_name,
       q.start_value AS start_value,
       q.increment AS increment,
       q.minimum_value AS minimum_value,
       q.maximum_value AS maximum_value,
       q.is_cycling AS is_cycling,
       type_name(q.system_type_id) AS data_type,
       q.precision AS precision,
       q.scale AS scale,
       q.current_value AS current_value
FROM sys.sequences q
JOIN sys.schemas s ON s.schema_id = q.schema_id
WHERE `+userSchemaFilter+`
ORDER BY s.name, q.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.SequenceRecord
	for rows.Next() {
		var schemaName, name, dataType string
		var start, increment, minimum, maximum int64
		var precision, scale int
		var isCycling bool
		var currentValue sql.NullInt64
		if err := rows.Scan(&schemaName, &name, &start, &increment, &minimum, &maximum, &isCycling, &dataType, &precision, &scale, &currentValue); err != nil {
			return nil, err
		}
		var issued *int64
		if currentValue.Valid {
			v := currentValue.Int64
			issued = &v
		}
		out = append(out, engine.SequenceRecord{
			Schema:       schemaName,
			Name:         name,
			Start:        start,
			Increment:    increment,
			Min:          minimum,
			Max:          maximum,
			Cycle:        isCycling,
			OwnerSchema:  schemaName,
			DataType:     columnTypeString(dataType, 0, precision, scale),
			CurrentValue: issued,
		})
	}
	return out, rows.Err()
}

func (l *liveSQL) ReadSynonyms(ctx context.Context) ([]engine.SynonymRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       sy.name AS synonym_name,
       sy.base_object_name AS base_object_name
FROM sys.synonyms sy
JOIN sys.schemas s ON s.schema_id = sy.schema_id
WHERE `+userSchemaFilter+`
ORDER BY s.name, sy.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.SynonymRecord
	for rows.Next() {
		var schemaName, name, base string
		if err := rows.Scan(&schemaName, &name, &base); err != nil {
			return nil, err
		}
		out = append(out, engine.SynonymRecord{
			Schema:     schemaName,
			Name:       name,
			TargetForm: synonymTargetForm(base),
			BaseSchema: synonymBaseSchema(base),
			BaseObject: synonymBaseObject(base),
		})
	}
	return out, rows.Err()
}

func (l *liveSQL) ReadViews(ctx context.Context) ([]engine.ViewRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       v.name AS view_name,
       m.definition AS body
FROM sys.views v
JOIN sys.schemas s ON s.schema_id = v.schema_id
JOIN sys.sql_modules m ON m.object_id = v.object_id
WHERE `+userSchemaFilter+`
ORDER BY s.name, v.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	type viewKey struct{ schema, name string }
	byKey := map[viewKey]*engine.ViewRecord{}
	var order []viewKey
	for rows.Next() {
		var schemaName, name string
		var body sql.NullString
		if err := rows.Scan(&schemaName, &name, &body); err != nil {
			return nil, err
		}
		// An encrypted or permission-hidden view attests no body. Refuse by
		// name rather than record an empty body or crash on the NULL scan.
		if !body.Valid {
			return nil, fmt.Errorf("view %s.%s: definition not readable — the object is encrypted or the login lacks metadata visibility", schemaName, name)
		}
		k := viewKey{schemaName, name}
		if _, ok := byKey[k]; !ok {
			byKey[k] = &engine.ViewRecord{Schema: schemaName, Name: name, Body: stripViewHeader(body.String)}
			order = append(order, k)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	idxRows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       t.name AS view_name,
       i.name AS index_name
FROM sys.indexes i
JOIN sys.views t ON t.object_id = i.object_id
JOIN sys.schemas s ON s.schema_id = t.schema_id
WHERE `+userSchemaFilter+`
ORDER BY s.name, t.name, i.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = idxRows.Close() }()
	for idxRows.Next() {
		var schemaName, viewName, indexName string
		if err := idxRows.Scan(&schemaName, &viewName, &indexName); err != nil {
			return nil, err
		}
		k := viewKey{schemaName, viewName}
		if rec, ok := byKey[k]; ok {
			rec.IndexNames = append(rec.IndexNames, indexName)
		}
	}
	if err := idxRows.Err(); err != nil {
		return nil, err
	}

	out := make([]engine.ViewRecord, 0, len(order))
	for _, k := range order {
		out = append(out, *byKey[k])
	}
	return out, nil
}

// stripViewHeader reduces a stored view definition to its body — the text
// after the header's AS keyword. SQL Server stores the definition verbatim,
// CREATE/ALTER VIEW header included, while a declared body is the post-AS
// text; folding like with like keeps an aligned view from reporting drift.
// A definition that does not open with a view header is returned unchanged.
func stripViewHeader(def string) string {
	i := 0
	// skip advances past whitespace and comments: SQL Server stores the
	// definition verbatim, so a header may carry -- or block comments.
	skip := func() {
		for i < len(def) {
			switch {
			case def[i] == ' ' || def[i] == '\t' || def[i] == '\r' || def[i] == '\n':
				i++
			case def[i] == '-' && i+1 < len(def) && def[i+1] == '-':
				for i < len(def) && def[i] != '\n' {
					i++
				}
			case def[i] == '/' && i+1 < len(def) && def[i+1] == '*':
				i = skipBlockComment(def, i)
			default:
				return
			}
		}
	}
	word := func() string {
		s := i
		for i < len(def) && isViewHeaderByte(def[i]) {
			i++
		}
		return def[s:i]
	}
	peek := func() string {
		j := i
		for j < len(def) && isViewHeaderByte(def[j]) {
			j++
		}
		return def[i:j]
	}
	skip()
	switch strings.ToUpper(word()) {
	case "CREATE":
		skip()
		if strings.EqualFold(peek(), "OR") {
			word()
			skip()
			word() // ALTER
		}
	case "ALTER":
	default:
		return def
	}
	skip()
	if !strings.EqualFold(word(), "VIEW") {
		return def
	}
	skip()
	for i < len(def) {
		// The view name: bracketed or quoted segments (which may contain
		// spaces) and plain identifier bytes separated by dots.
		if def[i] == '[' || def[i] == '"' {
			quote := byte(']')
			if def[i] == '"' {
				quote = '"'
			}
			i++
			for i < len(def) && def[i] != quote {
				i++
			}
			if i < len(def) {
				i++
			}
			continue
		}
		if !isViewHeaderByte(def[i]) {
			break
		}
		i++
	}
	skip()
	if i < len(def) && def[i] == '(' {
		depth := 0 // an explicit column list; comments inside do not count
		for i < len(def) {
			if def[i] == '-' && i+1 < len(def) && def[i+1] == '-' {
				for i < len(def) && def[i] != '\n' {
					i++
				}
				continue
			}
			if def[i] == '/' && i+1 < len(def) && def[i+1] == '*' {
				i = skipBlockComment(def, i)
			}
			switch def[i] {
			case '(':
				depth++
			case ')':
				depth--
			}
			i++
			if depth == 0 {
				break
			}
		}
		skip()
	}
	for strings.EqualFold(peek(), "WITH") {
		word()
		for i < len(def) && !strings.EqualFold(peek(), "AS") {
			if isViewHeaderByte(def[i]) {
				word()
			} else {
				i++ // option punctuation
			}
		}
		skip()
	}
	skip()
	if !strings.EqualFold(peek(), "AS") {
		return def
	}
	i += len("AS")
	return def[i:]
}

// skipBlockComment returns the offset just past a block comment starting at
// text[i:i+2] == "/*". SQL Server nests block comments, so the scan counts
// nesting depth; an unterminated comment consumes the rest of the input.
func skipBlockComment(text string, i int) int {
	depth := 1
	i += 2
	for i < len(text) && depth > 0 {
		switch {
		case text[i] == '/' && i+1 < len(text) && text[i+1] == '*':
			depth++
			i += 2
		case text[i] == '*' && i+1 < len(text) && text[i+1] == '/':
			depth--
			i += 2
		default:
			i++
		}
	}
	return i
}
func isViewHeaderByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		return true
	case c == '_', c == '@', c == '#', c == '.', c == '[', c == ']':
		return true
	}
	return false
}

func (l *liveSQL) ReadRoutines(ctx context.Context) ([]engine.RoutineRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.QueryContext(ctx, `
SELECT s.name AS schema_name,
       o.object_id AS object_id,
       o.name AS routine_name,
       o.type_desc AS type_desc,
       m.definition AS body,
       m.uses_quoted_identifier AS uses_quoted_identifier,
       m.uses_ansi_nulls AS uses_ansi_nulls
FROM sys.objects o
JOIN sys.schemas s ON s.schema_id = o.schema_id
JOIN sys.sql_modules m ON m.object_id = o.object_id
WHERE o.type_desc IN ('SQL_STORED_PROCEDURE', 'SQL_SCALAR_FUNCTION', 'SQL_TABLE_VALUED_FUNCTION')
  AND `+userSchemaFilter+`
ORDER BY s.name, o.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.RoutineRecord
	var objectIDs []int
	type routineMeta struct {
		schemaName, name, typeDesc, body    string
		usesQuotedIdentifier, usesAnsiNulls bool
		objectID                            int
	}
	metaByID := map[int]*routineMeta{}
	metaOrder := []int{}
	for rows.Next() {
		var schemaName, name, typeDesc string
		var body sql.NullString
		var usesQuotedIdentifier, usesAnsiNulls bool
		var objectID int
		if err := rows.Scan(&schemaName, &objectID, &name, &typeDesc, &body, &usesQuotedIdentifier, &usesAnsiNulls); err != nil {
			return nil, err
		}
		// An encrypted or permission-hidden module attests no body. Refuse by
		// name rather than record an empty body or crash on the NULL scan.
		if !body.Valid {
			return nil, fmt.Errorf("%s.%s: module definition not readable — the object is encrypted or the login lacks metadata visibility", schemaName, name)
		}
		metaByID[objectID] = &routineMeta{schemaName, name, typeDesc, body.String, usesQuotedIdentifier, usesAnsiNulls, objectID}
		metaOrder = append(metaOrder, objectID)
		objectIDs = append(objectIDs, objectID)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	signedIDs, err := objectsWithSignatures(ctx, db, objectIDs)
	if err != nil {
		return nil, err
	}
	for _, id := range metaOrder {
		m := metaByID[id]
		kind := "procedure"
		if strings.Contains(m.typeDesc, "FUNCTION") {
			kind = "function"
		}
		rec := engine.RoutineRecord{
			Schema:   m.schemaName,
			Name:     m.name,
			Kind:     kind,
			Body:     m.body,
			Settings: []string{},
			Signed:   signedIDs[id],
		}
		if m.usesQuotedIdentifier {
			rec.Settings = append(rec.Settings, "QUOTED_IDENTIFIER ON")
		} else {
			rec.Settings = append(rec.Settings, "QUOTED_IDENTIFIER OFF")
		}
		if m.usesAnsiNulls {
			rec.Settings = append(rec.Settings, "ANSI_NULLS ON")
		} else {
			rec.Settings = append(rec.Settings, "ANSI_NULLS OFF")
		}
		out = append(out, rec)
	}
	return out, nil
}

// objectsWithSignatures reports which object IDs carry an explicit module
// signature. SQL Server carries no certificate or asymmetric-key column on
// the module itself, so the engine asks sys.fn_check_object_signatures for
// every certificate and asymmetric key in the database — the signed set is
// the union of what each signature key attests, intersected with the
// requested objects. An object the catalog does not attest as signed — or
// a signature key that cannot be read — is recorded as unsigned, never as
// falsely signed.
func objectsWithSignatures(ctx context.Context, db *sql.DB, objectIDs []int) (map[int]bool, error) {
	signed := map[int]bool{}
	if len(objectIDs) == 0 {
		return signed, nil
	}
	for _, kind := range []string{"certificate", "asymmetric key"} {
		keyTable := "sys.certificates"
		if kind == "asymmetric key" {
			keyTable = "sys.asymmetric_keys"
		}
		keyRows, err := db.QueryContext(ctx, "SELECT thumbprint FROM "+keyTable)
		if err != nil {
			return nil, fmt.Errorf("live SQL Server adapter: cannot read %s: %w", kindTableName(kind), err)
		}
		var thumbprints [][]byte
		for keyRows.Next() {
			var tp []byte
			if err := keyRows.Scan(&tp); err != nil {
				_ = keyRows.Close()
				return nil, err
			}
			thumbprints = append(thumbprints, tp)
		}
		_ = keyRows.Close()
		if err := keyRows.Err(); err != nil {
			return nil, err
		}
		for _, tp := range thumbprints {
			sigRows, err := db.QueryContext(ctx, "SELECT entity_id FROM sys.fn_check_object_signatures(@p1, @p2) WHERE is_signed = 1", kind, tp)
			if err != nil {
				return nil, fmt.Errorf("live SQL Server adapter: cannot read %s signatures: %w", kindTableName(kind), err)
			}
			for sigRows.Next() {
				var id int
				if err := sigRows.Scan(&id); err != nil {
					_ = sigRows.Close()
					return nil, err
				}
				for _, o := range objectIDs {
					if o == id {
						signed[id] = true
					}
				}
			}
			_ = sigRows.Close()
			if err := sigRows.Err(); err != nil {
				return nil, err
			}
		}
	}
	return signed, nil
}

// kindTableName names the signature-key table for a key kind, honestly.
func kindTableName(kind string) string {
	if kind == "asymmetric key" {
		return "sys.asymmetric_keys"
	}
	return "sys.certificates"
}

func (l *liveSQL) ReadTriggers(ctx context.Context) ([]engine.TriggerRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	// A DML trigger's parent is a table or a view — both joins are needed
	// to attest the parent identity. The schema filter follows the
	// resolvable parent, so a trigger on a system-schema object is never
	// reported while its object is not.
	rows, err := db.QueryContext(ctx, `
SELECT tr.parent_class_desc AS parent_class_desc,
       tr.name AS trigger_name,
       m.definition AS body,
       COALESCE(t.name, v.name) AS parent_name,
       COALESCE(st.name, sv.name) AS parent_schema
FROM sys.triggers tr
JOIN sys.sql_modules m ON m.object_id = tr.object_id
LEFT JOIN sys.tables t ON t.object_id = tr.parent_id
LEFT JOIN sys.views v ON v.object_id = tr.parent_id
LEFT JOIN sys.schemas st ON st.schema_id = t.schema_id
LEFT JOIN sys.schemas sv ON sv.schema_id = v.schema_id
WHERE tr.is_ms_shipped = 0
  AND (
       (st.name IS NULL AND sv.name IS NULL)
    OR (t.object_id IS NOT NULL AND t.parent_object_id IN (0, NULL) AND t.is_ms_shipped = 0 AND `+userSchemaFilterFor("st.name")+`)
    OR (v.object_id IS NOT NULL AND v.is_ms_shipped = 0 AND `+userSchemaFilterFor("sv.name")+`)
  )
ORDER BY tr.parent_class_desc, tr.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.TriggerRecord
	for rows.Next() {
		var parentClassDesc, name string
		var body sql.NullString
		var parentName, parentSchema sql.NullString
		if err := rows.Scan(&parentClassDesc, &name, &body, &parentName, &parentSchema); err != nil {
			return nil, err
		}
		// Only two parent classes are supported: DATABASE (a database-scoped
		// DDL trigger) and OBJECT_OR_COLUMN (a DML trigger on a table or
		// view). A server-scoped trigger (class "SERVER") or any other unattested
		// class is not a supported v0.1 object — excluded honestly rather
		// than recorded as a DML trigger.
		if !strings.EqualFold(parentClassDesc, "DATABASE") && !strings.EqualFold(parentClassDesc, "OBJECT_OR_COLUMN") {
			continue
		}
		// An encrypted or permission-hidden trigger attests no body. Refuse by
		// name rather than record an empty body or crash on the NULL scan.
		if !body.Valid {
			return nil, fmt.Errorf("trigger %s: definition not readable — the object is encrypted or the login lacks metadata visibility", name)
		}
		rec := engine.TriggerRecord{
			Name: name,
			Kind: "dml",
			Body: body.String,
		}
		if strings.EqualFold(parentClassDesc, "DATABASE") {
			// Database-scoped: no parent object, and never the default
			// schema as an owner.
			rec.Kind = "ddl"
		} else {
			// The catalog parent — schema and table or view — is the
			// DML trigger's identity anchor. An unresolvable parent
			// leaves both empty: incomplete metadata for the caller to
			// refuse, never a silent default.
			rec.Schema = parentSchema.String
			rec.ParentSchema = parentSchema.String
			rec.ParentTable = parentName.String
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

func (l *liveSQL) ReadPartitionFunctions(ctx context.Context) ([]engine.PartitionFunctionRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	// The snapshot attests the definition BODY alone (the form the planner
	// parses), reconstructed from the facts the catalog attests: the
	// boundary direction and the range values. The input type is not attested
	// anywhere in the catalog, so it is honestly absent from the record.
	rows, err := db.QueryContext(ctx, `
SELECT pf.name AS function_name,
       pf.function_id AS function_id,
       pf.type_desc AS type_desc,
       pf.boundary_value_on_right AS boundary_value_on_right,
       pf.fanout AS fanout
FROM sys.partition_functions pf
ORDER BY pf.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	type pfFacts struct {
		functionID    int
		name          string
		typeDesc      string
		boundaryRight bool
		fanout        int
		values        []string
		schema        string
	}
	byKey := map[int]*pfFacts{}
	var order []int
	for rows.Next() {
		var name, typeDesc string
		var functionID int
		var boundaryRight bool
		var fanout int
		if err := rows.Scan(&name, &functionID, &typeDesc, &boundaryRight, &fanout); err != nil {
			return nil, err
		}
		byKey[functionID] = &pfFacts{functionID: functionID, name: name, typeDesc: typeDesc, boundaryRight: boundaryRight, fanout: fanout}
		order = append(order, functionID)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for _, functionID := range order {
		facts := byKey[functionID]
		schemaRows, err := db.QueryContext(ctx, fmt.Sprintf(`
SELECT DISTINCT s.name AS schema_name
FROM sys.tables t
JOIN sys.schemas s ON s.schema_id = t.schema_id
JOIN sys.indexes i ON i.object_id = t.object_id AND i.type IN (0, 1)
JOIN sys.partition_schemes ps ON ps.data_space_id = i.data_space_id AND ps.is_default = 0 AND ps.is_system = 0
JOIN sys.partition_functions pf ON pf.function_id = ps.function_id
WHERE pf.function_id = %d`, functionID))
		if err != nil {
			return nil, err
		}
		var consumerSchemas []string
		for schemaRows.Next() {
			var consumerSchema string
			if err := schemaRows.Scan(&consumerSchema); err != nil {
				_ = schemaRows.Close()
				return nil, err
			}
			consumerSchemas = append(consumerSchemas, consumerSchema)
		}
		_ = schemaRows.Close()
		if err := schemaRows.Err(); err != nil {
			return nil, err
		}
		if len(consumerSchemas) == 1 {
			facts.schema = consumerSchemas[0]
		}

		vRows, err := db.QueryContext(ctx, fmt.Sprintf(`
SELECT CONVERT(varchar(50), value) AS value_str
FROM sys.partition_range_values
WHERE function_id = %d
ORDER BY boundary_id`, functionID))
		if err != nil {
			return nil, err
		}
		for vRows.Next() {
			var valueStr string
			if err := vRows.Scan(&valueStr); err != nil {
				_ = vRows.Close()
				return nil, err
			}
			facts.values = append(facts.values, valueStr)
		}
		_ = vRows.Close()
		if err := vRows.Err(); err != nil {
			return nil, err
		}
	}

	out := make([]engine.PartitionFunctionRecord, 0, len(order))
	for _, functionID := range order {
		facts := byKey[functionID]
		var def string
		if strings.EqualFold(facts.typeDesc, "HASH") {
			// An HASH function has no boundary values — the fanout is the
			// only attested shape. The definition carries the bucket count,
			// not the values.
			def = fmt.Sprintf("AS HASH WITH(NUMBER = %d)", facts.fanout)
		} else {
			side := "RANGE LEFT"
			if facts.boundaryRight {
				side = "RANGE RIGHT"
			}
			quoted := make([]string, 0, len(facts.values))
			for _, v := range facts.values {
				quoted = append(quoted, partitionBoundaryLiteral(v))
			}
			def = fmt.Sprintf("AS %s FOR VALUES (%s)", side, strings.Join(quoted, ", "))
		}
		out = append(out, engine.PartitionFunctionRecord{
			Schema:     facts.schema,
			Name:       facts.name,
			Definition: def,
		})
	}
	return out, nil
}

// partitionBoundaryLiteral renders a boundary value as it appears in the
// developer's own DDL: numeric values bare, everything else as a single-quoted
// SQL string literal with embedded quotes doubled, so the record both round-
// trips through normalizeDefinition and emits valid SQL.
func partitionBoundaryLiteral(value string) string {
	if isNumericBoundary(value) {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// isNumericBoundary reports whether a boundary value renders bare in the
// developer's DDL — an integer or decimal literal with no quotes.
func isNumericBoundary(value string) bool {
	s := strings.TrimSpace(value)
	if s == "" {
		return false
	}
	if s[0] == '-' {
		s = s[1:]
	}
	if s == "" {
		return false
	}
	hasDot := false
	hasDigit := false
	for _, r := range s {
		if r >= '0' && r <= '9' {
			hasDigit = true
			continue
		}
		if r == '.' && !hasDot {
			hasDot = true
			continue
		}
		return false
	}
	return hasDigit
}

func (l *liveSQL) ReadPartitionSchemes(ctx context.Context) ([]engine.PartitionSchemeRecord, error) {
	db, err := l.open(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = db.Close() }()

	// The schema of a partition scheme is not attested anywhere in the
	// catalog (sys.partition_schemes carries name, data_space_id, type,
	// type_desc, is_default, is_system and function_id — nothing else), so
	// the record honestly carries an empty Schema. The definition is the
	// part the planner parses: the scheme references the function, and the
	// function's name is attested via its own row.
	rows, err := db.QueryContext(ctx, `
SELECT ps.name AS scheme_name,
       pf.name AS function_name
FROM sys.partition_schemes ps
JOIN sys.partition_functions pf ON pf.function_id = ps.function_id
WHERE ps.is_default = 0 AND ps.is_system = 0
ORDER BY ps.name`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []engine.PartitionSchemeRecord
	for rows.Next() {
		var name, functionName string
		if err := rows.Scan(&name, &functionName); err != nil {
			return nil, err
		}
		out = append(out, engine.PartitionSchemeRecord{
			Schema:     "",
			Name:       name,
			Definition: fmt.Sprintf("PARTITION [%s]", functionName),
			// NEXT USED is not attested by any catalog row - SQL Server does
			// not expose it. The planner treats the empty record as "no known
			// NEXT USED" and refuses rather than fabricate a filegroup.
			NextUsedFilegroup: "",
		})
	}
	return out, rows.Err()
}

// --- synonym parsing -----------------------------------------------------------

// synonymTargetForm classifies the recorded base form by bracket-aware part
// count. Handles the two-part ("[schema].[object]") and three/four-part
// forms SQL Server records for cross-database and cross-server synonyms.
// Anything shorter or empty is recorded honestly as "degenerate" — the
// record cannot attest a supported target and must not be presented as
// a two-part reference it is not.
func synonymTargetForm(base string) string {
	parts := synonymParts(base)
	switch len(parts) {
	case 2:
		return "two-part"
	case 3:
		return "three-part"
	case 4:
		return "four-part"
	default:
		return "degenerate"
	}
}

func synonymBaseSchema(base string) string {
	parts := synonymParts(base)
	if len(parts) >= 2 {
		return parts[len(parts)-2]
	}
	return ""
}

func synonymBaseObject(base string) string {
	parts := synonymParts(base)
	if len(parts) >= 1 {
		return parts[len(parts)-1]
	}
	return ""
}

// synonymParts splits a bracketed base string into its bracket-aware parts,
// stripping the brackets SQL Server wraps around identifiers.
func synonymParts(base string) []string {
	trimmed := strings.TrimSpace(base)
	if trimmed == "" {
		return nil
	}
	var parts []string
	depth := 0
	start := 0
	for i, r := range trimmed {
		switch r {
		case '[':
			depth++
		case ']':
			depth--
		case '.':
			if depth == 0 {
				parts = append(parts, cleanSynonymPart(trimmed[start:i]))
				start = i + 1
			}
		}
	}
	parts = append(parts, cleanSynonymPart(trimmed[start:]))
	var out []string
	for _, p := range parts {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

func cleanSynonymPart(s string) string {
	t := strings.TrimSpace(s)
	if len(t) >= 2 && t[0] == '[' && t[len(t)-1] == ']' {
		t = t[1 : len(t)-1]
	}
	return t
}

// --- batch execution ────────---------------------------------------------------

// ExecuteBatch runs one object-boundary batch in its own transaction scope
// against the live database: begin, exec, commit; a failure rolls back its
// own effects so committed batches remain committed. The returned commit
// state is the honest account of where the batch landed — BatchConfirmed on
// success, BatchNone when the batch fails and rolls back, BatchUnknown when
// the connection is lost, the bound fires, or the batch's fate is
// unknowable (a commit error after execution is included).
func (l *liveSQL) ExecuteBatch(ctx context.Context, batch string) (engine.BatchCommit, error) {
	db, err := l.open(ctx)
	if err != nil {
		return engine.BatchUnknown, err
	}
	defer func() { _ = db.Close() }()

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		if ctx.Err() != nil {
			return engine.BatchUnknown, fmt.Errorf("batch execution: %w", ctx.Err())
		}
		return engine.BatchNone, fmt.Errorf("batch execution: begin transaction: %w", err)
	}
	// Session prerequisites run inside the batch's own transaction, before
	// its statements: CREATE VIEW / CREATE PROCEDURE batches must start with
	// their statement, and indexed views need the full settings set. A
	// failed prerequisite means nothing of the batch ran — rollback and an
	// honest BatchNone.
	if _, err := tx.ExecContext(ctx, sessionPrerequisites); err != nil {
		if ctx.Err() != nil {
			_ = tx.Rollback()
			return engine.BatchUnknown, fmt.Errorf("batch execution: %w", ctx.Err())
		}
		_ = tx.Rollback()
		return engine.BatchNone, fmt.Errorf("batch execution: session prerequisites: %w", err)
	}
	if _, err := tx.ExecContext(ctx, batch); err != nil {
		if ctx.Err() != nil {
			// The bound fired mid-batch — the commit state is unknowable;
			// the best-effort rollback is issued and ignored.
			_ = tx.Rollback()
			return engine.BatchUnknown, fmt.Errorf("batch execution: %w", err)
		}
		rbErr := tx.Rollback()
		if rbErr != nil {
			return engine.BatchUnknown, fmt.Errorf("batch execution: %w (rollback: %v)", err, rbErr)
		}
		return engine.BatchNone, fmt.Errorf("batch execution: %w", err)
	}
	if err := tx.Commit(); err != nil {
		if ctx.Err() != nil {
			return engine.BatchUnknown, fmt.Errorf("batch execution: %w", ctx.Err())
		}
		// A commit error is not a failed batch — it is an unknown one: the
		// transaction may or may not have landed, so the state is unknown.
		return engine.BatchUnknown, fmt.Errorf("batch execution: commit: %w", err)
	}
	return engine.BatchConfirmed, nil
}

// batchRunner is the execution seam the engine calls through the Live value.
// The read seam (Live) is read-only; the live adapter is the only one that
// also runs batches.
type batchRunner interface {
	ExecuteBatch(ctx context.Context, batch string) (engine.BatchCommit, error)
}
