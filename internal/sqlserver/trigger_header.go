package sqlserver

import (
	"fmt"
	"strings"

	"strata/internal/desired"
	"strata/internal/engine"
)

// TriggerHeader is the attested CREATE/ALTER header of a trigger body. Only
// the header is inspected — comments, quoted and bracketed identifiers
// included — and the body bytes stay opaque (design.md Decision 5).
type TriggerHeader struct {
	// Verb is "create", "create_or_alter", or "alter".
	Verb string
	// Name is the trigger name as written, brackets and quotes removed; a
	// schema-qualified header name puts its qualifier in Qualifier.
	Name string
	// Qualifier is the schema qualifier of a qualified header name, empty
	// when the header names the trigger bare.
	Qualifier string
	// ParentSchema and ParentTable name the DML parent of an ON
	// <parent> header; ParentSchema is empty for a one-part parent.
	ParentSchema string
	ParentTable  string
	// Scope is "database" for ON DATABASE, "server" for ON ALL SERVER, and
	// empty for a DML parent.
	Scope string
}

// ParseTriggerHeader tokenizes only the CREATE/ALTER ... TRIGGER ... ON ...
// header of a trigger body. It reports false for any form it does not
// recognize — an unknown verb, a missing TRIGGER or ON keyword, or an
// unterminated comment — so callers refuse rather than guess. A schema-
// qualified trigger name is accepted; its qualifier must match the declared schema.
// Nothing after the scope keyword is inspected: the body stays opaque.
func ParseTriggerHeader(body string) (TriggerHeader, bool) {
	s := headerScanner{s: body}
	s.skipSpace()
	verb, ok := s.verb()
	if !ok {
		return TriggerHeader{}, false
	}
	var h TriggerHeader
	s.skipSpace()
	kw, ok := s.ident()
	if !ok || s.quoted || !strings.EqualFold(kw, "TRIGGER") {
		return TriggerHeader{}, false
	}
	s.skipSpace()
	name, ok := s.ident()
	if !ok {
		return TriggerHeader{}, false
	}
	s.skipSpace()
	if s.peekByte() == '.' {
		s.i++
		s.skipSpace()
		h.Qualifier = name
		name, ok = s.ident()
		if !ok {
			return TriggerHeader{}, false
		}
	}
	h.Name = name
	s.skipSpace()
	kw, ok = s.ident()
	if !ok || s.quoted || !strings.EqualFold(kw, "ON") {
		return TriggerHeader{}, false
	}
	s.skipSpace()
	first, ok := s.ident()
	if !ok || (!s.quoted && strings.EqualFold(first, "AS")) {
		return TriggerHeader{}, false
	}
	switch {
	case !s.quoted && strings.EqualFold(first, "DATABASE"):
		h.Scope = "database"
	case !s.quoted && strings.EqualFold(first, "ALL"):
		s.skipSpace()
		second, ok := s.ident()
		if !ok || s.quoted || !strings.EqualFold(second, "SERVER") {
			return TriggerHeader{}, false
		}
		h.Scope = "server"
	default:
		h.ParentTable = first
		s.skipSpace()
		if s.peekByte() == '.' {
			s.i++
			s.skipSpace()
			second, ok := s.ident()
			if !ok || (!s.quoted && strings.EqualFold(second, "AS")) {
				return TriggerHeader{}, false
			}
			h.ParentSchema = first
			h.ParentTable = second
			s.skipSpace()
			if s.peekByte() == '.' {
				return TriggerHeader{}, false // a three-part parent is not a supported DML parent
			}
		}
	}
	h.Verb = verb
	return h, true
}

// AttestTriggers refuses a plan whose declared trigger bodies cannot realize
// the planned operation: an unrecognized header, a header that disagrees with
// the declared name or parent, a live DML trigger whose attested catalog
// parent disagrees with the declared parent, a verb that cannot create,
// replace, or restore the trigger, a DDL header that is not ON DATABASE, or
// a legacy DML declaration without `on` that the plan would create, replace,
// or tear down and restore. It returns the first refusal reason, or "" when
// every declared trigger is attested. Body bytes are never rewritten or
// interpreted beyond the header.
func AttestTriggers(doc *desired.Document, snap *engine.Snapshot, deltas []Delta, teardown bool) string {
	if doc == nil {
		return ""
	}
	opOf := func(kind, name, schema string) string {
		for _, d := range deltas {
			if d.Object.Kind == kind && strings.EqualFold(d.Object.Name, name) &&
				strings.EqualFold(d.Object.Schema, schema) {
				switch d.Op {
				case OpCreate:
					return "create"
				case OpDropRecreate:
					return "replace"
				}
			}
		}
		return "none"
	}
	for _, t := range doc.Triggers {
		if t == nil {
			continue
		}
		h, ok := ParseTriggerHeader(t.Body)
		if !ok {
			return fmt.Sprintf("trigger %q: body header is not a recognized CREATE/ALTER TRIGGER form", t.Name)
		}
		if !strings.EqualFold(h.Name, t.Name) {
			return fmt.Sprintf("trigger %q: body header names %q", t.Name, h.Name)
		}
		if h.Qualifier != "" && !strings.EqualFold(h.Qualifier, t.Schema) {
			return fmt.Sprintf("trigger %q: body header names %s.%s but the trigger is declared in schema %q", t.Name, h.Qualifier, h.Name, t.Schema)
		}
		if h.Scope != "" {
			return fmt.Sprintf("trigger %q: DML trigger header scope %s is not a parent table or view", t.Name, h.Scope)
		}
		op := opOf("trigger", t.Name, t.Schema)
		if teardown {
			// Every live procedural object is torn down and restored, so the
			// body must be able to re-create even when no delta targets it.
			op = "replace"
		}
		on := strings.TrimSpace(t.On)
		if on == "" {
			if op != "none" {
				return fmt.Sprintf("trigger %q: unknown parent — a DML trigger without on cannot be created, replaced, or torn down and restored; declare on", t.Name)
			}
			continue
		}
		schema, table, ok := resolveDeclaredParent(on, doc.DefaultSchema)
		if !ok {
			return fmt.Sprintf("trigger %q: declared on %q is not a supported qualified reference", t.Name, on)
		}
		hdrSchema := h.ParentSchema
		if hdrSchema == "" {
			hdrSchema = doc.DefaultSchema
		}
		if !strings.EqualFold(hdrSchema, schema) || !strings.EqualFold(h.ParentTable, table) {
			return fmt.Sprintf("trigger %q: body header parent %s.%s disagrees with declared on %q", t.Name, hdrSchema, h.ParentTable, on)
		}
		if snap != nil {
			if live := findTrigger(snap, t.Schema, t.Name, "dml"); live != nil &&
				(!strings.EqualFold(live.ParentSchema, schema) || !strings.EqualFold(live.ParentTable, table)) {
				return fmt.Sprintf("trigger %q: live parent %s.%s disagrees with declared on %q", t.Name, live.ParentSchema, live.ParentTable, on)
			}
		}
		if op != "none" && h.Verb == "alter" {
			return fmt.Sprintf("trigger %q: body can only alter an existing trigger, but the plan must %s it", t.Name, op)
		}
	}
	for _, t := range doc.DDLTriggers {
		if t == nil {
			continue
		}
		h, ok := ParseTriggerHeader(t.Body)
		if !ok {
			return fmt.Sprintf("ddl trigger %q: body header is not a recognized CREATE/ALTER TRIGGER form", t.Name)
		}
		if h.Qualifier != "" {
			return fmt.Sprintf("ddl trigger %q: body header names a schema-qualified trigger", t.Name)
		}
		if !strings.EqualFold(h.Name, t.Name) {
			return fmt.Sprintf("ddl trigger %q: body header names %q", t.Name, h.Name)
		}
		if h.Scope != "database" {
			if h.Scope == "server" {
				return fmt.Sprintf("ddl trigger %q: header scope ON ALL SERVER is not database-scoped", t.Name)
			}
			return fmt.Sprintf("ddl trigger %q: header parent %s.%s is not ON DATABASE", t.Name, h.ParentSchema, h.ParentTable)
		}
		op := opOf("ddl_trigger", t.Name, "")
		if teardown {
			op = "replace"
		}
		if op != "none" && h.Verb == "alter" {
			return fmt.Sprintf("ddl trigger %q: body can only alter an existing trigger, but the plan must %s it", t.Name, op)
		}
	}
	return ""
}

// resolveDeclaredParent resolves a declared `on` parent into schema and table
// parts: a one-part parent takes the document default schema, a two-part
// parent splits bracket- and quote-aware, and anything else is not a
// supported reference.
func resolveDeclaredParent(on, defaultSchema string) (string, string, bool) {
	var parts []string
	var cur strings.Builder
	quote := byte(0)
	for i := 0; i < len(on); i++ {
		c := on[i]
		switch {
		case quote != 0:
			closing := (c == ']' && quote == '[') || c == quote
			if closing {
				cc := quote
				if quote == '[' {
					cc = ']'
				}
				if i+1 < len(on) && on[i+1] == cc {
					cur.WriteByte(c)
					i++
					continue
				}
				quote = 0
				continue
			}
			cur.WriteByte(c)
		case c == '"' || c == '[':
			quote = c
		case c == ']' && quote == 0:
			return "", "", false
		case c == '.':
			parts = append(parts, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteByte(c)
		}
	}
	parts = append(parts, strings.TrimSpace(cur.String()))
	if len(parts) == 1 {
		return defaultSchema, parts[0], parts[0] != ""
	}
	if len(parts) == 2 && parts[0] != "" && parts[1] != "" {
		return parts[0], parts[1], true
	}
	return "", "", false
}

// headerScanner is a minimal token scanner over a trigger header: whitespace,
// -- comments, and /* */ comments; bracketed, quoted, and bare identifiers.
type headerScanner struct {
	s string
	i int
	// quoted records that the ident() call just before this read a bracketed
	// or quoted identifier: delimited identifiers are data, not the keywords
	// and verbs this grammar matches bare.
	quoted bool
}

func (s *headerScanner) skipSpace() {
	for s.i < len(s.s) {
		c := s.s[s.i]
		switch {
		case c == ' ' || c == '\t' || c == '\r' || c == '\n':
			s.i++
		case c == '-' && s.i+1 < len(s.s) && s.s[s.i+1] == '-':
			for s.i < len(s.s) && s.s[s.i] != '\n' {
				s.i++
			}
		case c == '/' && s.i+1 < len(s.s) && s.s[s.i+1] == '*':
			end := strings.Index(s.s[s.i+2:], "*/")
			if end < 0 {
				s.i = len(s.s) // unterminated: the header cannot be attested
				return
			}
			s.i += 2 + end + 2
		default:
			return
		}
	}
}

func (s *headerScanner) peekByte() byte {
	if s.i < len(s.s) {
		return s.s[s.i]
	}
	return 0
}

func (s *headerScanner) verb() (string, bool) {
	first, ok := s.ident()
	if !ok || s.quoted {
		return "", false
	}
	switch strings.ToUpper(first) {
	case "ALTER":
		return "alter", true
	case "CREATE":
		save := s.i
		s.skipSpace()
		maybe, ok := s.ident()
		if ok && !s.quoted && strings.EqualFold(maybe, "OR") {
			s.skipSpace()
			second, ok := s.ident()
			if ok && !s.quoted && strings.EqualFold(second, "ALTER") {
				return "create_or_alter", true
			}
			return "", false
		}
		s.i = save
		return "create", true
	default:
		return "", false
	}
}

// ident reads one identifier: bracketed, double-quoted, or bare. Brackets and
// quotes are removed and escapes (]] and "") decoded. It reports false at a
// character that cannot start an identifier or at the end of input.
func (s *headerScanner) ident() (string, bool) {
	if s.i >= len(s.s) {
		return "", false
	}
	switch s.s[s.i] {
	case '[':
		var b strings.Builder
		i := s.i + 1
		for i < len(s.s) {
			if s.s[i] == ']' {
				if i+1 < len(s.s) && s.s[i+1] == ']' {
					b.WriteByte(']')
					i += 2
					continue
				}
				s.i = i + 1
				s.quoted = true
				return b.String(), true
			}
			b.WriteByte(s.s[i])
			i++
		}
		return "", false // unterminated bracket
	case '"':
		var b strings.Builder
		i := s.i + 1
		for i < len(s.s) {
			if s.s[i] == '"' {
				if i+1 < len(s.s) && s.s[i+1] == '"' {
					b.WriteByte('"')
					i += 2
					continue
				}
				s.i = i + 1
				s.quoted = true
				return b.String(), true
			}
			b.WriteByte(s.s[i])
			i++
		}
		return "", false // unterminated quote
	default:
		if !isIdentStart(s.s[s.i]) {
			return "", false
		}
		start := s.i
		s.i++
		for s.i < len(s.s) && isIdentPart(s.s[s.i]) {
			s.i++
		}
		s.quoted = false
		return s.s[start:s.i], true
	}
}

func isIdentStart(c byte) bool {
	return c == '_' || c == '@' || c == '#' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool {
	return isIdentStart(c) || c == '$' || (c >= '0' && c <= '9')
}
