package desired

import (
	"fmt"
	"strconv"
)

// Parse reads a desired-state file and returns the typed document.
// Parsing does not validate; validation is a separate pass.
func Parse(file string) (*Document, error) {
	toks, err := lex(file)
	if err != nil {
		return nil, err
	}
	p := &parser{toks: toks}
	return p.parse()
}

type parser struct {
	toks []token
	pos  int
}

func (p *parser) peek() token { return p.toks[p.pos] }
func (p *parser) next() token { tok := p.toks[p.pos]; p.pos++; return tok }
func (p *parser) atEOF() bool { return p.peek().kind == tEOF }
func (p *parser) err(format string, args ...any) error {
	tok := p.peek()
	return fmt.Errorf(fmt.Sprintf("line %d, col %d: ", tok.line, tok.col)+format, args...)
}

func (p *parser) expectEq() error {
	if p.peek().kind != tEq {
		return p.err("expected '=', got %s", describe(p.peek()))
	}
	p.next()
	return nil
}

func (p *parser) expectRBrace() error {
	if p.peek().kind != tRBrace {
		return p.err("expected '}', got %s", describe(p.peek()))
	}
	p.next()
	return nil
}

func (p *parser) expectString(name string, v any) (string, error) {
	s, ok := v.(string)
	if !ok {
		return "", p.err("%s must be a string", name)
	}
	return s, nil
}

func (p *parser) expectBool(name string, v any) (bool, error) {
	b, ok := v.(bool)
	if !ok {
		return false, p.err("%s must be a boolean", name)
	}
	return b, nil
}

func (p *parser) expectInt(name string, v any) (int, error) {
	n, ok := v.(int)
	if !ok {
		return 0, p.err("%s must be a number", name)
	}
	return n, nil
}

func (p *parser) expectStringList(name string, v any) ([]string, error) {
	list, ok := v.([]string)
	if !ok {
		return nil, p.err("%s must be a list of strings", name)
	}
	return list, nil
}

// parseValue parses a plain value: string, number, boolean, or a list of strings.
func (p *parser) parseValue() (any, error) {
	tok := p.next()
	switch tok.kind {
	case tString:
		return tok.text, nil
	case tNumber:
		n, err := strconv.Atoi(tok.text)
		if err != nil {
			return nil, fmt.Errorf("line %d, col %d: bad number %q", tok.line, tok.col, tok.text)
		}
		return n, nil
	case tBool:
		return tok.text == "true", nil
	case tTripleString:
		return tok.text, nil
	case tLBracket:
		items := []string{}
		for {
			if p.peek().kind == tRBracket {
				p.next()
				return items, nil
			}
			v, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			s, ok := v.(string)
			if !ok {
				return nil, fmt.Errorf("line %d, col %d: list items must be strings", tok.line, tok.col)
			}
			items = append(items, s)
			if p.peek().kind == tComma {
				p.next()
				continue
			}
			if p.peek().kind == tRBracket {
				p.next()
				return items, nil
			}
			return nil, p.err("expected ',' or ']' in list, got %s", describe(p.peek()))
		}
	default:
		return nil, fmt.Errorf("line %d, col %d: expected a value, got %s", tok.line, tok.col, describe(tok))
	}
}

func describe(tok token) string {
	if tok.kind == tEOF {
		return "end of file"
	}
	return strconv.Quote(tok.text)
}

// parseAttr reads "<name> = <value>" from a section body.
func (p *parser) parseAttr() (string, any, error) {
	tok := p.next()
	if tok.kind != tIdent {
		return "", nil, fmt.Errorf("line %d, col %d: expected an attribute, got %s", tok.line, tok.col, describe(tok))
	}
	if err := p.expectEq(); err != nil {
		return "", nil, err
	}
	v, err := p.parseValue()
	if err != nil {
		return "", nil, err
	}
	return tok.text, v, nil
}

func (p *parser) parse() (*Document, error) {
	doc := &Document{}
	for !p.atEOF() {
		tok := p.peek()
		switch {
		case tok.kind == tIdent && tok.text == "default_schema":
			p.next()
			if err := p.expectEq(); err != nil {
				return nil, err
			}
			v, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			s, ok := v.(string)
			if !ok {
				return nil, p.err("default_schema must be a string")
			}
			doc.DefaultSchema = s
		default:
			if _, err := p.parseSection(doc); err != nil {
				return nil, err
			}
		}
	}
	return doc, nil
}

func (p *parser) parseSection(doc *Document) (any, error) {
	kindTok := p.next() // the section kind keyword
	if kindTok.kind != tIdent {
		return nil, p.err("expected a section kind, got %s", describe(kindTok))
	}
	kind := kindTok.text

	nameTok := p.next()
	if nameTok.kind != tString {
		return nil, fmt.Errorf("line %d, col %d: expected a section name, got %s", nameTok.line, nameTok.col, describe(nameTok))
	}
	name := nameTok.text

	// Plain sections (schema "foo") have no body.
	if p.peek().kind != tLBrace {
		if kind != "schema" {
			return nil, p.err("expected '{' for %s %q, got %s", kind, name, describe(p.peek()))
		}
		doc.Schemas = append(doc.Schemas, &Schema{Name: name})
		return nil, nil
	}
	p.next() // consume '{'

	switch kind {
	case "schema":
		if err := p.expectRBrace(); err != nil {
			return nil, err
		}
		doc.Schemas = append(doc.Schemas, &Schema{Name: name})
		return nil, nil
	case "table":
		t := &Table{Name: name}
		if err := p.parseTableBody(t); err != nil {
			return nil, err
		}
		doc.Tables = append(doc.Tables, t)
		return t, nil
	case "view":
		v := &View{Name: name}
		if err := p.parseViewBody(v); err != nil {
			return nil, err
		}
		doc.Views = append(doc.Views, v)
		return v, nil
	case "procedure", "function":
		body, err := p.parseBodyOnly()
		if err != nil {
			return nil, err
		}
		if kind == "procedure" {
			doc.Procedures = append(doc.Procedures, &Procedure{Name: name, Body: body})
		} else {
			doc.Functions = append(doc.Functions, &Function{Name: name, Body: body})
		}
		return nil, nil
	case "trigger":
		body, err := p.parseBodyOnly()
		if err != nil {
			return nil, err
		}
		doc.Triggers = append(doc.Triggers, &Trigger{Name: name, Body: body})
		return nil, nil
	case "ddl_trigger":
		body, err := p.parseBodyOnly()
		if err != nil {
			return nil, err
		}
		doc.DDLTriggers = append(doc.DDLTriggers, &Trigger{Name: name, Body: body})
		return nil, nil
	case "type":
		ty := &Type{Name: name}
		if err := p.parseTypeBody(ty); err != nil {
			return nil, err
		}
		doc.Types = append(doc.Types, ty)
		return ty, nil
	case "sequence":
		q := &Sequence{Name: name}
		if err := p.parseSequenceBody(q); err != nil {
			return nil, err
		}
		doc.Sequences = append(doc.Sequences, q)
		return q, nil
	case "synonym":
		sy := &Synonym{Name: name}
		if err := p.parseSynonymBody(sy); err != nil {
			return nil, err
		}
		doc.Synonyms = append(doc.Synonyms, sy)
		return sy, nil
	default:
		// Unknown/unsupported kind: record and skip the body so
		// validation can name the object.
		doc.Unknown = append(doc.Unknown, &UnknownObject{Kind: kind, Name: name, Line: kindTok.line})
		if err := p.skipSection(kindTok, name); err != nil {
			return nil, err
		}
		return nil, nil
	}
}

func (p *parser) skipSection(start token, name string) error {
	depth := 1
	for !p.atEOF() && depth > 0 {
		switch p.peek().kind {
		case tLBrace:
			depth++
		case tRBrace:
			depth--
		}
		p.next()
	}
	if depth > 0 {
		return fmt.Errorf("line %d, col %d: unterminated section %q (missing %d closing brace(s))", start.line, start.col, name, depth)
	}
	return nil
}

// parseBodyOnly parses `body = """ ... """` as the body of a procedural object.
func (p *parser) parseBodyOnly() (string, error) {
	nameTok := p.peek()
	if nameTok.kind != tIdent || nameTok.text != "body" {
		return "", p.err("expected body = \"\"\"...\"\"\", got %s", describe(nameTok))
	}
	p.next()
	if err := p.expectEq(); err != nil {
		return "", err
	}
	tok := p.next()
	if tok.kind != tTripleString {
		return "", fmt.Errorf("line %d, col %d: body must be a triple-quoted string", tok.line, tok.col)
	}
	if err := p.expectRBrace(); err != nil {
		return "", err
	}
	return tok.text, nil
}

// parseTableBody parses the inside of a table section.
func (p *parser) parseTableBody(t *Table) error {
	for !p.atEOF() && p.peek().kind != tRBrace {
		tok := p.peek()
		if tok.kind != tIdent {
			return p.err("expected an attribute or nested section, got %s", describe(tok))
		}
		switch tok.text {
		case "column":
			p.next()
			c, err := p.parseColumnSection()
			if err != nil {
				return err
			}
			t.Columns = append(t.Columns, c)
		case "constraint":
			p.next()
			c, err := p.parseConstraintSection()
			if err != nil {
				return err
			}
			t.Constraints = append(t.Constraints, c)
		case "index":
			p.next()
			idx, err := p.parseIndexSection()
			if err != nil {
				return err
			}
			t.Indexes = append(t.Indexes, idx)
		default:
			name, v, err := p.parseAttr()
			if err != nil {
				return err
			}
			switch name {
			case "temporal":
				b, err := p.expectBool("temporal", v)
				if err != nil {
					return err
				}
				t.Temporal = b
			case "partitioning":
				s, err := p.expectString("partitioning", v)
				if err != nil {
					return err
				}
				t.Partitioning = s
			default:
				return p.err("unknown table attribute %q", name)
			}
		}
	}
	if err := p.expectRBrace(); err != nil {
		return err
	}
	return nil
}

func (p *parser) parseColumnSection() (*Column, error) {
	nameTok := p.next()
	if nameTok.kind != tString {
		return nil, p.err("expected column name string, got %s", describe(nameTok))
	}
	if p.peek().kind != tLBrace {
		return nil, p.err("expected '{' after column %q", nameTok.text)
	}
	p.next()
	c := &Column{Name: nameTok.text, Null: true} // SQL Server columns are nullable by default
	nullExplicit := false
	for !p.atEOF() && p.peek().kind != tRBrace {
		name, v, err := p.parseAttr()
		if err != nil {
			return nil, err
		}
		switch name {
		case "type":
			s, err := p.expectString("type", v)
			if err != nil {
				return nil, err
			}
			c.Type = s
		case "length":
			n, err := p.expectInt("length", v)
			if err != nil {
				return nil, err
			}
			c.Length = n
		case "null":
			b, err := p.expectBool("null", v)
			if err != nil {
				return nil, err
			}
			c.Null = b
			nullExplicit = true
		case "identity":
			b, err := p.expectBool("identity", v)
			if err != nil {
				return nil, err
			}
			c.Identity = b
		case "computed":
			s, err := p.expectString("computed", v)
			if err != nil {
				return nil, err
			}
			c.Computed = s
		case "sparse":
			b, err := p.expectBool("sparse", v)
			if err != nil {
				return nil, err
			}
			c.Sparse = b
		default:
			return nil, p.err("unknown column attribute %q", name)
		}
	}
	// An identity column is NOT NULL by construction — SQL Server refuses a
	// nullable identity column. The declaration is expected to default to
	// not-null; an explicit `null = true` alongside `identity = true` is
	// carried as declared and refused by the comparison layer, never
	// silently reinterpreted.
	if c.Identity && !nullExplicit {
		c.Null = false
	}
	if err := p.expectRBrace(); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *parser) parseConstraintSection() (*Constraint, error) {
	nameTok := p.next()
	if nameTok.kind != tString {
		return nil, p.err("expected constraint name string, got %s", describe(nameTok))
	}
	if p.peek().kind != tLBrace {
		return nil, p.err("expected '{' after constraint %q", nameTok.text)
	}
	p.next()
	c := &Constraint{Name: nameTok.text}
	for !p.atEOF() && p.peek().kind != tRBrace {
		name, v, err := p.parseAttr()
		if err != nil {
			return nil, err
		}
		switch name {
		case "kind":
			s, err := p.expectString("kind", v)
			if err != nil {
				return nil, err
			}
			c.Kind = s
		case "columns":
			list, err := p.expectStringList("columns", v)
			if err != nil {
				return nil, err
			}
			c.Columns = list
		case "target":
			s, err := p.expectString("target", v)
			if err != nil {
				return nil, err
			}
			c.Target = s
		case "target_columns":
			list, err := p.expectStringList("target_columns", v)
			if err != nil {
				return nil, err
			}
			c.TargetColumns = list
		case "expression":
			s, err := p.expectString("expression", v)
			if err != nil {
				return nil, err
			}
			c.Expression = s
		default:
			return nil, p.err("unknown constraint attribute %q", name)
		}
	}
	if err := p.expectRBrace(); err != nil {
		return nil, err
	}
	return c, nil
}

func (p *parser) parseIndexSection() (*Index, error) {
	nameTok := p.next()
	if nameTok.kind != tString {
		return nil, p.err("expected index name string, got %s", describe(nameTok))
	}
	if p.peek().kind != tLBrace {
		return nil, p.err("expected '{' after index %q", nameTok.text)
	}
	p.next()
	idx := &Index{Name: nameTok.text, Kind: "nonclustered"}
	for !p.atEOF() && p.peek().kind != tRBrace {
		name, v, err := p.parseAttr()
		if err != nil {
			return nil, err
		}
		switch name {
		case "kind":
			s, err := p.expectString("kind", v)
			if err != nil {
				return nil, err
			}
			idx.Kind = s
		case "unique":
			b, err := p.expectBool("unique", v)
			if err != nil {
				return nil, err
			}
			idx.Unique = b
		case "columns":
			list, err := p.expectStringList("columns", v)
			if err != nil {
				return nil, err
			}
			idx.Columns = list
		case "include":
			list, err := p.expectStringList("include", v)
			if err != nil {
				return nil, err
			}
			idx.Included = list
		default:
			return nil, p.err("unknown index attribute %q", name)
		}
	}
	if err := p.expectRBrace(); err != nil {
		return nil, err
	}
	return idx, nil
}

func (p *parser) parseViewBody(v *View) error {
	seen := false
	for !p.atEOF() && p.peek().kind != tRBrace {
		tok := p.peek()
		if tok.kind != tIdent {
			return p.err("expected an attribute or nested section")
		}
		switch tok.text {
		case "body":
			p.next()
			if err := p.expectEq(); err != nil {
				return err
			}
			val := p.next()
			if val.kind != tTripleString {
				return p.err("body must be a triple-quoted string")
			}
			v.Body = val.text
			seen = true
		case "index":
			p.next()
			idx, err := p.parseIndexSection()
			if err != nil {
				return err
			}
			v.Indexes = append(v.Indexes, idx)
		default:
			return p.err("unknown view attribute %q", tok.text)
		}
	}
	if err := p.expectRBrace(); err != nil {
		return err
	}
	if !seen {
		return fmt.Errorf("view %q requires a body", v.Name)
	}
	return nil
}

func (p *parser) parseTypeBody(t *Type) error {
	for !p.atEOF() && p.peek().kind != tRBrace {
		name, v, err := p.parseAttr()
		if err != nil {
			return err
		}
		switch name {
		case "base":
			s, err := p.expectString("base", v)
			if err != nil {
				return err
			}
			t.Base = s
		case "length":
			n, err := p.expectInt("length", v)
			if err != nil {
				return err
			}
			t.Length = n
		default:
			return p.err("unknown type attribute %q", name)
		}
	}
	if err := p.expectRBrace(); err != nil {
		return err
	}
	return nil
}

func (p *parser) parseSequenceBody(q *Sequence) error {
	for !p.atEOF() && p.peek().kind != tRBrace {
		name, v, err := p.parseAttr()
		if err != nil {
			return err
		}
		switch name {
		case "start":
			n, err := p.expectInt("start", v)
			if err != nil {
				return err
			}
			q.Start = n
		case "minimum":
			n, err := p.expectInt("minimum", v)
			if err != nil {
				return err
			}
			q.Minimum = n
		case "maximum":
			n, err := p.expectInt("maximum", v)
			if err != nil {
				return err
			}
			q.Maximum = n
		case "increment":
			n, err := p.expectInt("increment", v)
			if err != nil {
				return err
			}
			q.Increment = n
		case "cycle":
			b, err := p.expectBool("cycle", v)
			if err != nil {
				return err
			}
			q.Cycle = b
		default:
			return p.err("unknown sequence attribute %q", name)
		}
	}
	if err := p.expectRBrace(); err != nil {
		return err
	}
	return nil
}

func (p *parser) parseSynonymBody(s *Synonym) error {
	for !p.atEOF() && p.peek().kind != tRBrace {
		name, v, err := p.parseAttr()
		if err != nil {
			return err
		}
		switch name {
		case "target":
			str, err := p.expectString("target", v)
			if err != nil {
				return err
			}
			s.Target = str
		default:
			return p.err("unknown synonym attribute %q", name)
		}
	}
	if err := p.expectRBrace(); err != nil {
		return err
	}
	return nil
}
