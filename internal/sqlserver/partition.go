// Shared partition function behavior (task 5.6).
//
// The desired state carries the full CREATE PARTITION FUNCTION definition on
// the table's `partitioning` attribute. The engine derives the partition
// function and scheme from that definition - it is never declared by the
// developer and never invented when missing. Reuse on match: a live function
// whose normalized definition matches the declared one is reused (not
// rebuilt), and so is a live scheme whose derived name and function reference
// both match. The consumers stay within their declared partitioning; a change
// that would violate a consumer's declared partitioning is refused with named
// diagnosis. A declared definition that differs from the live function emits
// the NEXT USED fragments for every attached scheme (setting NEXT USED to the
// scheme's existing filegroup), and refuses the plan when a scheme has no
// NEXT USED. The SPLIT RANGE emission itself is the planner's surface and is
// never faked here.
//
// Scope, honestly stated:
//   - The emitted function reuses the developer's own definition text verbatim.
//   - The derived scheme is named <function>_scheme and assigns PRIMARY.
//   - The table attaches to the scheme via its first column (deterministic).
//   - The shared-function delta merge (one delta naming all consumers) is the
//     planner's surface (task 6.1); this layer guarantees the reuse and the
//     honest emission, and never rebuilds a matching live function.
//   - Consumers are checked in the comparison layer: a declared consumer whose
//     declared definition differs from the parent's, or a live consumer with
//     no declared partitioning, is excluded with a named reason.
//   - The snapshot attests name + normalized body; the argument list is not
//     attested, so reuse is scoped to what the record carries.
package sqlserver

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"strata/internal/desired"
	"strata/internal/engine"
)

// parsePartitionFunction extracts schema and name from a full CREATE PARTITION
// FUNCTION definition text. The body is kept verbatim - the developer's own
// text, reused as-is.
//
// Supported grammar: `CREATE PARTITION FUNCTION [schema.]name(...)` followed
// by a body starting with AS (e.g. `AS RANGE LEFT FOR VALUES (...)`). Anything
// else - an empty body, a body that does not open with AS, an unbalanced
// argument list - is refused.
func parsePartitionFunction(text string) (schema, name, body string, ok bool) {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return "", "", "", false
	}
	lower := strings.ToLower(trimmed)
	if !strings.Contains(lower, "partition function") {
		return "", "", "", false
	}
	funcIdx := strings.Index(lower, "partition function")
	rest := strings.TrimSpace(trimmed[funcIdx+len("partition function"):])
	schema = "dbo"
	if strings.HasPrefix(rest, "[") {
		idx := strings.Index(rest, "]")
		if idx < 0 {
			return "", "", "", false
		}
		schema = strings.TrimSpace(rest[1:idx])
		rest = strings.TrimSpace(rest[idx+1:])
		if strings.HasPrefix(rest, ".") {
			rest = strings.TrimSpace(rest[1:])
		}
	} else if idx := strings.Index(rest, "."); idx > 0 {
		candidateSchema := strings.TrimSpace(rest[:idx])
		// Only treat it as a schema qualifier when it looks like a schema,
		// not when it is part of the function name.
		if candidateSchema != "" && !strings.ContainsAny(candidateSchema, "(") {
			schema = candidateSchema
			rest = strings.TrimSpace(rest[idx+1:])
		}
	}
	if strings.HasPrefix(rest, "[") {
		idx := strings.Index(rest, "]")
		if idx < 0 {
			return "", "", "", false
		}
		name = strings.TrimSpace(rest[1:idx])
		rest = strings.TrimSpace(rest[idx+1:])
	} else {
		idx := strings.IndexAny(rest, "( ")
		if idx < 0 {
			return "", "", "", false
		}
		name = strings.TrimSpace(rest[:idx])
		rest = strings.TrimSpace(rest[idx:])
	}
	if name == "" {
		return "", "", "", false
	}
	// The definition body carries the AS ... - the argument list is part of
	// the signature, not the definition. Strip it so a live record carrying
	// the body alone matches reuse. Paren depth matters: argument types with
	// nested parens (decimal(18,2), datetime2(7)) must be consumed whole.
	if paren := strings.Index(rest, "("); paren >= 0 {
		depth := 0
		end := -1
		for i, r := range rest[paren:] {
			switch r {
			case '(':
				depth++
			case ')':
				depth--
				if depth == 0 {
					end = paren + i + 1
					break
				}
			}
			if end >= 0 {
				break
			}
		}
		if end < 0 {
			// The argument list never closed - the definition is malformed.
			return "", "", "", false
		}
		rest = strings.TrimSpace(rest[end:])
	}
	body = strings.TrimSpace(rest)
	if body == "" {
		// A declaration with no AS ... carries no definition - refuse it
		// honestly rather than emit a truncated statement.
		return "", "", "", false
	}
	// The definition body must open with AS followed by whitespace -
	// anything else is not a definition and is refused rather than emitted.
	if len(body) < 3 || strings.ToUpper(body[:2]) != "AS" {
		return "", "", "", false
	}
	if !unicode.IsSpace([]rune(body[2:])[0]) {
		return "", "", "", false
	}
	return schema, name, body, true
}

// normalizeDefinition collapses whitespace and case for reuse matching. The
// developer's own definition text is never altered - only the comparison.
func normalizeDefinition(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(s)), " ")
}

// derivedSchemeName derives the scheme name from the function name.
func derivedSchemeName(functionName string) string {
	return functionName + "_scheme"
}

// matchingLiveFunction finds a live function whose normalized definition
// matches the declared definition. The name must match too - a match on the
// body alone would reuse the wrong function.
//
// Scope, honestly stated: the catalog records no schema for partition
// functions (they live at database scope); the record's Schema field is a
// consumer-derived heuristic and is never used for reuse. The argument list
// (the input type) is also not attested by the catalog, so reuse is scoped
// to name + definition body - a live function with the same name and body
// is reused regardless of its input type or schema.
func matchingLiveFunction(snap *engine.Snapshot, functionName, normalizedBody string) *engine.PartitionFunctionRecord {
	if snap == nil {
		return nil
	}
	for i := range snap.PartitionFunctions {
		pf := &snap.PartitionFunctions[i]
		if !strings.EqualFold(pf.Name, functionName) {
			continue
		}
		if normalizeDefinition(pf.Definition) == normalizedBody {
			return pf
		}
	}
	return nil
}

// matchingLiveScheme finds a live scheme with the derived name that
// references the derived function. Reuse is driven by the definition, not the
// name alone - a same-derived-name scheme bound to a different function is
// not this scheme and is never reused.
func matchingLiveScheme(snap *engine.Snapshot, schemeName, functionName string) *engine.PartitionSchemeRecord {
	if snap == nil {
		return nil
	}
	for i := range snap.PartitionSchemes {
		ps := &snap.PartitionSchemes[i]
		// The scheme's schema is not attested by the catalog (SQL Server
		// records only the scheme name and its function binding) — matching
		// on the name plus the function reference is the only honest identity.
		if !strings.EqualFold(ps.Name, schemeName) {
			continue
		}
		if !schemeReferencesFunction(ps.Definition, functionName) {
			continue
		}
		return ps
	}
	return nil
}

// schemeReferencesFunction reports whether the scheme definition references
// the named function - matched on word tokens, so a function name that is a
// substring of another function name (pf_users vs pf_users_extra) does not
// match the wrong scheme.
func schemeReferencesFunction(definition, functionName string) bool {
	target := strings.ToLower(functionName)
	for _, token := range strings.FieldsFunc(strings.ToLower(definition), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_'
	}) {
		if token == target {
			return true
		}
	}
	return false
}

// firstColumnName returns the first non-nil column name, or "" when the
// declaration carries no columns.
func firstColumnName(declared *desired.Table) string {
	for _, c := range declared.Columns {
		if c == nil {
			continue
		}
		if strings.TrimSpace(c.Name) != "" {
			return c.Name
		}
	}
	return ""
}

// partitionTableStatements derives the DDL for a table declared partitioned.
// The function is reused on match and emitted verbatim otherwise; the scheme
// is derived (deterministic name, PRIMARY filegroup) and reused on match.
// It returns the semicolon-terminated statements in creation order, or the
// refusal reason when the declaration cannot be honestly realized.
func partitionTableStatements(declared *desired.Table, snap *engine.Snapshot) (stmts []string, refuseReason string) {
	// The function's schema is not attested by the catalog — reuse drops it
	// from the identity entirely, so the call site never needs it.
	_, funcName, funcBody, ok := parsePartitionFunction(declared.Partitioning)
	if !ok {
		return nil, "partitioning is not a CREATE PARTITION FUNCTION statement"
	}
	normalized := normalizeDefinition(funcBody)
	schemeName := derivedSchemeName(funcName)

	if matchingLiveFunction(snap, funcName, normalized) == nil {
		// Reuse only on match; otherwise the developer's own definition is
		// emitted verbatim. Never altered.
		stmts = append(stmts, strings.TrimSpace(declared.Partitioning))
	}
	if matchingLiveScheme(snap, schemeName, funcName) == nil {
		partitions, err := partitionCount(funcBody)
		if err != nil {
			// The derived scheme needs one filegroup per partition. A body
			// that cannot be counted cannot be derived honestly.
			return nil, "partition function " + funcName + ": " + err.Error()
		}
		// The scheme is engine-derived. Partition functions and schemes are
		// global database objects with no schema — the DDL must not carry a
		// schema qualifier and must not name a column (SQL Server parses
		// neither). One filegroup per partition — SQL Server refuses a
		// scheme whose filegroups cover fewer partitions than the function.
		stmts = append(stmts, "CREATE PARTITION SCHEME "+quoteIdent(schemeName)+
			" AS PARTITION "+quoteIdent(funcName)+
			" TO ("+strings.Repeat("[PRIMARY], ", partitions-1)+"[PRIMARY])")
	}
	return stmts, ""
}

// partitionCount derives the number of partitions the declared definition
// creates. For a RANGE/LIST body, the count is boundaries + 1 — the VALUES
// list is scanned with quote-awareness so a comma inside a string or datetime
// literal never counts as a separator. For an HASH body, the bucket count is
// the partition count — the declared `WITH (NUMBER = N)` clause carries it.
func partitionCount(body string) (int, error) {
	// Normalize to the AS body: accept either a full CREATE PARTITION FUNCTION
	// statement or the bare AS body the caller may pass already extracted.
	text := strings.TrimSpace(body)
	if _, _, asBody, ok := parsePartitionFunction(text); ok {
		text = asBody
	}
	if count, ok, err := hashPartitionCount(text); err != nil {
		return 0, err
	} else if ok {
		return count, nil
	}
	lower := strings.ToLower(text)
	valuesIdx := strings.Index(lower, "values")
	if valuesIdx < 0 {
		return 0, fmt.Errorf("body carries no FOR VALUES list — cannot derive the partition count")
	}
	rest := text[valuesIdx:]
	open := strings.Index(rest, "(")
	if open < 0 {
		return 0, fmt.Errorf("body carries an unbalanced VALUES list")
	}
	depth := 0
	closeIdx := -1
	inString := false
	escaped := false
	for i := range rest {
		if escaped {
			escaped = false
			continue
		}
		r := rest[i]
		if inString {
			if r == '\'' {
				if i+1 < len(rest) && rest[i+1] == '\'' {
					// A '' inside a literal is an escaped quote — skip both.
					escaped = true
					continue
				}
				inString = false
			}
			continue
		}
		switch r {
		case '\'':
			inString = true
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				closeIdx = i
			}
		}
		if closeIdx >= 0 {
			break
		}
	}
	if closeIdx < 0 {
		return 0, fmt.Errorf("VALUES list never closed")
	}
	list := rest[open+1 : closeIdx]
	if strings.TrimSpace(list) == "" {
		return 0, fmt.Errorf("VALUES list is empty")
	}
	boundaryCount := 1
	inString = false
	escaped = false
	for i := range list {
		if escaped {
			escaped = false
			continue
		}
		r := list[i]
		if inString {
			if r == '\'' {
				if i+1 < len(list) && list[i+1] == '\'' {
					escaped = true
					continue
				}
				inString = false
			}
			continue
		}
		if r == '\'' {
			inString = true
			continue
		}
		if r == ',' {
			boundaryCount++
		}
	}
	return boundaryCount + 1, nil
}

// hashPartitionCount reports the bucket count for an HASH body, or a signal
// to fall through to the RANGE path. The bucket count is read from the
// WITH (NUMBER = N) clause — the only attested bucket fact.
func hashPartitionCount(body string) (int, bool, error) {
	// Key the HASH path off the AS body's actual type — the body starts with
	// the structural AS keyword by contract (the caller strips the signature).
	// Never a substring: a RANGE body with a string literal carrying "hash"
	// is not an HASH body and is not routed here.
	lower := strings.ToLower(strings.TrimSpace(body))
	if !strings.HasPrefix(lower, "as") {
		return 0, false, nil
	}
	asRest := strings.TrimSpace(lower[2:])
	if !strings.HasPrefix(asRest, "hash") {
		return 0, false, nil
	}
	numIdx := strings.LastIndex(lower, "number")
	if numIdx < 0 {
		return 0, true, fmt.Errorf("HASH body carries no WITH (NUMBER = ...) clause — cannot derive the partition count")
	}
	rest := body[numIdx+len("number"):]
	eq := strings.Index(rest, "=")
	if eq < 0 {
		return 0, true, fmt.Errorf("HASH body carries no NUMBER clause — cannot derive the partition count")
	}
	digits := ""
	for _, r := range rest[eq+1:] {
		if r >= '0' && r <= '9' {
			digits += string(r)
			continue
		}
		if digits == "" && (r == ' ' || r == '\t') {
			continue
		}
		break
	}
	if digits == "" {
		return 0, true, fmt.Errorf("HASH body carries an unreadable bucket count — cannot derive the partition count")
	}
	num, err := strconv.Atoi(digits)
	if err != nil || num <= 0 {
		return 0, true, fmt.Errorf("HASH body carries an unreadable bucket count: %s", digits)
	}
	return num, true, nil
}

// partitionTableAttach derives the CREATE TABLE attach suffix for a declared
// partitioned table: ` ON [scheme] ([column])` — no schema qualifier, since
// partition schemes are global objects.
func partitionTableAttach(declared *desired.Table) string {
	_, funcName, _, ok := parsePartitionFunction(declared.Partitioning)
	if !ok {
		return ""
	}
	col := firstColumnName(declared)
	if col == "" {
		return ""
	}
	// Partition functions and schemes are global objects — no schema
	// qualifier, but the scheme name is bracket-quoted so a name carrying a
	// bracket or comma never breaks the DDL.
	return " ON " + quoteIdent(derivedSchemeName(funcName)) + " (" + quoteIdent(col) + ")"
}

// partitionConsumerExclusions returns the consumers excluded from a change to
// the given parent table's partition function: every declared consumer
// declaring the same function with a different definition, plus every live
// partitioned consumer with no declared partitioning. The reasons name the
// function and every excluded consumer.
func partitionConsumerExclusions(doc *desired.Document, snap *engine.Snapshot, parent *desired.Table) []string {
	if doc == nil || snap == nil || parent == nil || parent.Partitioning == "" {
		return nil
	}
	funcSchema, funcName, funcBody, ok := parsePartitionFunction(parent.Partitioning)
	if !ok {
		return nil
	}
	normalized := normalizeDefinition(funcBody)
	exclusions := []string{}

	for _, other := range doc.Tables {
		if other == nil || other.Name == parent.Name {
			continue
		}
		if other.Partitioning == "" {
			continue // undeclared consumer: no declared partitioning to check; see below
		}
		oSchema, oName, oBody, oOk := parsePartitionFunction(other.Partitioning)
		if !oOk {
			// A declared consumer whose definition cannot be read is an
			// excluded consumer - excluded honestly, never silently skipped.
			exclusions = append(exclusions, "declared consumer "+other.Name+" cannot be read")
			continue
		}
		if !strings.EqualFold(oName, funcName) || !strings.EqualFold(oSchema, funcSchema) {
			continue // different function - not this function's consumer
		}
		if normalizeDefinition(oBody) != normalized {
			exclusions = append(exclusions, "declared consumer "+other.Name+" declares a different definition")
		}
	}

	// A live partitioned consumer with no declared partitioning anywhere in
	// the document is excluded - the change would affect it and it cannot be
	// read honestly.
	for _, t := range snap.Tables {
		if !t.Partitioned {
			continue
		}
		declared := false
		for _, other := range doc.Tables {
			if other != nil && strings.EqualFold(other.Name, t.Name) && other.Partitioning != "" {
				declared = true
				break
			}
		}
		if declared {
			continue
		}
		if strings.EqualFold(t.PartitionFunction, funcName) {
			exclusions = append(exclusions, "live consumer "+t.Name+" has no declared partitioning")
		}
	}

	if len(exclusions) == 0 {
		return nil
	}
	reason := "shared function " + funcSchema + ".[" + funcName + "] violates consumer(s): " + strings.Join(exclusions, "; ")
	return []string{reason}
}

// nextUsedFragments computes the NEXT USED fragments for every scheme
// attached to the derived function. The plan refuses when a scheme has no
// existing NEXT USED - a SPLIT RANGE referencing that scheme must not execute
// against an unknown filegroup.
func nextUsedFragments(snap *engine.Snapshot, functionName string) (fragments []string, refused string) {
	if snap == nil {
		return nil, ""
	}
	refusedParts := []string{}
	for _, ps := range snap.PartitionSchemes {
		// Match on the function reference alone: the scheme's schema is not
		// attested by the catalog. A scheme attached to this function is a
		// candidate whether or not its schema is known.
		if !schemeReferencesFunction(ps.Definition, functionName) {
			continue
		}
		if strings.TrimSpace(ps.NextUsedFilegroup) == "" {
			if strings.TrimSpace(ps.Schema) == "" {
				// The catalog cannot attest the scheme's schema — the
				// record's name is the identity, so the reason names it.
				refusedParts = append(refusedParts, "scheme ["+ps.Name+"] (schema not attested) has no NEXT USED")
				continue
			}
			refusedParts = append(refusedParts, "scheme "+ps.Schema+".["+ps.Name+"] has no NEXT USED")
			continue
		}
		fragments = append(fragments, nextUsedStatement(ps.Name, ps.NextUsedFilegroup))
	}
	if len(refusedParts) > 0 {
		return nil, strings.Join(refusedParts, "; ")
	}
	return fragments, ""
}

// nextUsedStatement derives the ALTER PARTITION SCHEME NEXT USED fragment for
// an existing scheme before a SPLIT RANGE. The value is the scheme's existing
// filegroup - the emitted statement is honest: it sets NEXT USED to what the
// scheme already had. An empty existing filegroup yields no statement (the
// planner refuses the plan).
func nextUsedStatement(schemeName, existingNextUsed string) string {
	if strings.TrimSpace(existingNextUsed) == "" {
		return ""
	}
	// Partition schemes are global objects — no schema qualifier, but the
	// scheme name is bracket-quoted so a name carrying a bracket or comma
	// never breaks the DDL.
	return "ALTER PARTITION SCHEME " + quoteIdent(schemeName) +
		" NEXT USED " + quoteIdent(existingNextUsed)
}
