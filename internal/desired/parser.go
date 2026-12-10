package desired

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/zclconf/go-cty/cty"
)

// Parse reads a desired-state file at path and returns the typed document.
// The source is parsed as native HCL v2 — no legacy syntax fallback. Syntax
// errors, shape errors, duplicate attributes, integer overflow, and unknown
// attributes are reported before the document is ever used; the CLI fails
// before opening a database connection.
//
// path is used only for diagnostics so real file, line, and column offsets
// survive into error messages. src is the untouched file bytes.
func Parse(path string, src []byte) (*Document, error) {
	file, diags := hclsyntax.ParseConfig(src, path, hcl.Pos{Line: 1, Column: 1})
	if diags.HasErrors() {
		return nil, syntaxError(diags)
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return nil, fmt.Errorf("%s: line 1, col 1: unexpected body representation %T", path, file.Body)
	}
	p := &parser{path: path, src: src}
	return p.parseRoot(body)
}

// syntaxError renders HCL diagnostics as a single error. Every diagnostic
// names its construct with its file, line, and column.
func syntaxError(diags hcl.Diagnostics) error {
	var msgs []string
	for _, d := range diags {
		if d == nil || d.Severity != hcl.DiagError {
			continue
		}
		loc := "line 1, col 1"
		if d.Subject != nil {
			loc = fmt.Sprintf("line %d, col %d", d.Subject.Start.Line, d.Subject.Start.Column)
		}
		msg := d.Summary
		if d.Detail != "" && d.Detail != d.Summary {
			msg = fmt.Sprintf("%s — %s", msg, d.Detail)
		}
		msgs = append(msgs, fmt.Sprintf("%s: %s", loc, msg))
	}
	if len(msgs) == 0 {
		return fmt.Errorf("line 1, col 1: parse error")
	}
	return fmt.Errorf("%s", strings.Join(msgs, "; "))
}

type parser struct {
	path string
	src  []byte
}

func (p *parser) errAt(r hcl.Range, format string, args ...any) error {
	return fmt.Errorf("%s: line %d, col %d: %s", p.path, r.Start.Line, r.Start.Column, fmt.Sprintf(format, args...))
}

// parseRoot processes the top-level body: at most default_schema, then the
// object blocks in source order.
func (p *parser) parseRoot(body *hclsyntax.Body) (*Document, error) {
	doc := &Document{}
	for _, item := range p.bodyItems(body) {
		if item.attr != nil {
			if item.attr.Name != "default_schema" {
				return nil, p.errAt(item.attr.NameRange, "unknown root attribute %q", item.attr.Name)
			}
			s, err := p.decodeLiteral(item.attr.Expr.Range(), item.attr.Expr, "default_schema", false)
			if err != nil {
				return nil, err
			}
			doc.DefaultSchema = s
			continue
		}
		if item.block.Type == "default_schema" {
			return nil, p.errAt(item.block.TypeRange, "default_schema must be an attribute, not a block")
		}
		if err := p.parseBlock(item.block, doc); err != nil {
			return nil, err
		}
	}
	resolveOwners(doc)
	return doc, nil
}

// resolveOwners gives every root-level schema-scoped object its resolved
// owner schema: the declared `schema` attribute when present, otherwise the
// document default. An absent default_schema leaves omitted owners empty —
// Validate names the missing default once, and no object identity is
// invented for it. Database-scoped DDL triggers never carry an owner.
func resolveOwners(doc *Document) {
	if strings.TrimSpace(doc.DefaultSchema) == "" {
		return
	}
	for _, t := range doc.Tables {
		if t != nil && t.Schema == "" {
			t.Schema = doc.DefaultSchema
		}
	}
	for _, v := range doc.Views {
		if v != nil && v.Schema == "" {
			v.Schema = doc.DefaultSchema
		}
	}
	for _, pr := range doc.Procedures {
		if pr != nil && pr.Schema == "" {
			pr.Schema = doc.DefaultSchema
		}
	}
	for _, fn := range doc.Functions {
		if fn != nil && fn.Schema == "" {
			fn.Schema = doc.DefaultSchema
		}
	}
	for _, tr := range doc.Triggers {
		if tr != nil && tr.Schema == "" {
			tr.Schema = doc.DefaultSchema
		}
	}
	for _, ty := range doc.Types {
		if ty != nil && ty.Schema == "" {
			ty.Schema = doc.DefaultSchema
		}
	}
	for _, q := range doc.Sequences {
		if q != nil && q.Schema == "" {
			q.Schema = doc.DefaultSchema
		}
	}
	for _, s := range doc.Synonyms {
		if s != nil && s.Schema == "" {
			s.Schema = doc.DefaultSchema
		}
	}
}

// bodyItem is one source-ordered item of a block body — an attribute or a
// nested block.
type bodyItem struct {
	attr  *hclsyntax.Attribute
	block *hclsyntax.Block
}

// bodyItems returns the body's attributes and nested blocks interleaved in
// source order, so the first interactive error reports the offending item in
// the order the developer wrote the file.
func (p *parser) bodyItems(body *hclsyntax.Body) []bodyItem {
	var items []bodyItem
	for _, a := range body.Attributes {
		items = append(items, bodyItem{attr: a})
	}
	for _, b := range body.Blocks {
		items = append(items, bodyItem{block: b})
	}
	sort.Slice(items, func(i, j int) bool {
		return itemStart(items[i]).Byte < itemStart(items[j]).Byte
	})
	return items
}

func itemStart(item bodyItem) hcl.Pos {
	if item.attr != nil {
		return item.attr.NameRange.Start
	}
	return item.block.TypeRange.Start
}

// blockLabel extracts exactly one quoted label, verifying the source range
// shows a quoted label (bare labels are rejected).
func (p *parser) blockLabel(block *hclsyntax.Block) (string, error) {
	if len(block.Labels) == 0 {
		return "", p.errAt(block.DefRange(), "block %q requires exactly one label, got none", block.Type)
	}
	if len(block.Labels) != 1 {
		return "", p.errAt(block.LabelRanges[1], "block %q requires exactly one label, got %d", block.Type, len(block.Labels))
	}
	labelRange := block.LabelRanges[0]
	if labelRange.Start.Byte >= len(p.src) || p.src[labelRange.Start.Byte] != '"' {
		return "", p.errAt(labelRange, "block %q has an unquoted label %q; block labels must be quoted strings", block.Type, block.Labels[0])
	}
	return block.Labels[0], nil
}

// parseBlock dispatches one supported object or records an unknown one.
func (p *parser) parseBlock(block *hclsyntax.Block, doc *Document) error {
	name, err := p.blockLabel(block)
	if err != nil {
		return err
	}
	switch block.Type {
	case "schema":
		if len(block.Body.Attributes) > 0 || len(block.Body.Blocks) > 0 {
			item := p.bodyItems(block.Body)[0]
			if item.attr != nil {
				return p.errAt(item.attr.NameRange, "schema %q must be an empty body", name)
			}
			return p.errAt(item.block.TypeRange, "schema %q must be an empty body", name)
		}
		doc.Schemas = append(doc.Schemas, &Schema{Name: name})
	case "table":
		t, err := p.convertTable(block, name)
		if err != nil {
			return err
		}
		doc.Tables = append(doc.Tables, t)
	case "view":
		v, err := p.convertView(block, name)
		if err != nil {
			return err
		}
		doc.Views = append(doc.Views, v)
	case "procedure", "function":
		body, schema, _, err := p.convertProcedural(block, name, true, false)
		if err != nil {
			return err
		}
		if block.Type == "procedure" {
			doc.Procedures = append(doc.Procedures, &Procedure{Name: name, Schema: schema, Body: body})
		} else {
			doc.Functions = append(doc.Functions, &Function{Name: name, Schema: schema, Body: body})
		}
	case "trigger":
		body, schema, on, err := p.convertProcedural(block, name, true, true)
		if err != nil {
			return err
		}
		doc.Triggers = append(doc.Triggers, &Trigger{Name: name, Schema: schema, On: on, Body: body})
	case "ddl_trigger":
		// Database-scoped: never assigned the default schema, and no DML
		// parent — a `schema` attribute is refused by name.
		body, _, _, err := p.convertProcedural(block, name, false, false)
		if err != nil {
			return err
		}
		doc.DDLTriggers = append(doc.DDLTriggers, &Trigger{Name: name, Body: body})
	case "type":
		t, err := p.convertType(block, name)
		if err != nil {
			return err
		}
		doc.Types = append(doc.Types, t)
	case "sequence":
		q, err := p.convertSequence(block, name)
		if err != nil {
			return err
		}
		doc.Sequences = append(doc.Sequences, q)
	case "synonym":
		s, err := p.convertSynonym(block, name)
		if err != nil {
			return err
		}
		doc.Synonyms = append(doc.Synonyms, s)
	default:
		// Unknown/unsupported kind: record and skip so validation can name
		// the object.
		doc.Unknown = append(doc.Unknown, &UnknownObject{Kind: block.Type, Name: name, Line: block.TypeRange.Start.Line})
	}
	return nil
}

func (p *parser) convertTable(block *hclsyntax.Block, name string) (*Table, error) {
	t := &Table{Name: name}
	for _, item := range p.bodyItems(block.Body) {
		if item.attr != nil {
			switch item.attr.Name {
			case "temporal":
				b, err := p.decodeBool(item.attr)
				if err != nil {
					return nil, err
				}
				t.Temporal = b
			case "partitioning":
				s, err := p.decodeLiteral(item.attr.Expr.Range(), item.attr.Expr, "partitioning", false)
				if err != nil {
					return nil, err
				}
				t.Partitioning = s
			case "schema":
				s, err := p.decodeNameLiteral(item.attr, "schema")
				if err != nil {
					return nil, err
				}
				t.Schema = s
			default:
				return nil, p.errAt(item.attr.NameRange, "unknown table attribute %q", item.attr.Name)
			}
			continue
		}
		switch item.block.Type {
		case "column":
			c, err := p.convertColumn(item.block, name)
			if err != nil {
				return nil, err
			}
			t.Columns = append(t.Columns, c)
		case "constraint":
			c, err := p.convertConstraint(item.block, name)
			if err != nil {
				return nil, err
			}
			t.Constraints = append(t.Constraints, c)
		case "index":
			idx, err := p.convertIndex(item.block, "table", name)
			if err != nil {
				return nil, err
			}
			t.Indexes = append(t.Indexes, idx)
		default:
			return nil, p.errAt(item.block.TypeRange, "unknown table nested block %q", item.block.Type)
		}
	}
	return t, nil
}

// convertColumn decodes a column block nested in the table parentName —
// the parent is named in the schema-inheritance rejection.
func (p *parser) convertColumn(block *hclsyntax.Block, parentName string) (*Column, error) {
	name, err := p.blockLabel(block)
	if err != nil {
		return nil, err
	}
	c := &Column{Name: name, Null: true} // SQL Server columns are nullable by default
	nullExplicit := false
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return nil, p.errAt(item.block.TypeRange, "unknown column nested block %q", item.block.Type)
		}
		attr := item.attr
		switch attr.Name {
		case "schema":
			return nil, p.errAt(attr.NameRange, "column %q cannot declare a schema; columns inherit their parent table %q's schema", name, parentName)
		case "type":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "type", false)
			if err != nil {
				return nil, err
			}
			c.Type = s
		case "length":
			n, err := p.decodeInt(attr)
			if err != nil {
				return nil, err
			}
			c.Length = n
		case "null":
			b, err := p.decodeBool(attr)
			if err != nil {
				return nil, err
			}
			c.Null = b
			nullExplicit = true
		case "identity":
			b, err := p.decodeBool(attr)
			if err != nil {
				return nil, err
			}
			c.Identity = b
		case "computed":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "computed", false)
			if err != nil {
				return nil, err
			}
			c.Computed = s
		case "sparse":
			b, err := p.decodeBool(attr)
			if err != nil {
				return nil, err
			}
			c.Sparse = b
		case "collation":
			s, err := p.decodeNameLiteral(attr, "collation")
			if err != nil {
				return nil, err
			}
			c.Collation = &s
		case "identity_seed":
			n, err := p.decodeSignedInt(attr)
			if err != nil {
				return nil, err
			}
			c.IdentitySeed = &n
		case "identity_increment":
			n, err := p.decodeSignedInt(attr)
			if err != nil {
				return nil, err
			}
			c.IdentityIncrement = &n
		case "persisted":
			b, err := p.decodeBool(attr)
			if err != nil {
				return nil, err
			}
			c.Persisted = &b
		default:
			return nil, p.errAt(attr.NameRange, "unknown column attribute %q", attr.Name)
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
	return c, nil
}

// convertConstraint decodes a constraint block nested in the table
// parentName — the parent is named in the schema-inheritance rejection.
func (p *parser) convertConstraint(block *hclsyntax.Block, parentName string) (*Constraint, error) {
	name, err := p.blockLabel(block)
	if err != nil {
		return nil, err
	}
	c := &Constraint{Name: name}
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return nil, p.errAt(item.block.TypeRange, "unknown constraint nested block %q", item.block.Type)
		}
		attr := item.attr
		switch attr.Name {
		case "schema":
			return nil, p.errAt(attr.NameRange, "constraint %q cannot declare a schema; constraints inherit their parent table %q's schema", name, parentName)
		case "kind":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "kind", false)
			if err != nil {
				return nil, err
			}
			c.Kind = s
		case "columns":
			list, err := p.decodeList(attr, "columns")
			if err != nil {
				return nil, err
			}
			c.Columns = list
		case "target":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "target", false)
			if err != nil {
				return nil, err
			}
			c.Target = s
		case "target_columns":
			list, err := p.decodeList(attr, "target_columns")
			if err != nil {
				return nil, err
			}
			c.TargetColumns = list
		case "expression":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "expression", false)
			if err != nil {
				return nil, err
			}
			c.Expression = s
		case "on_delete":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "on_delete", false)
			if err != nil {
				return nil, err
			}
			c.OnDelete = &s
		case "on_update":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "on_update", false)
			if err != nil {
				return nil, err
			}
			c.OnUpdate = &s
		default:
			return nil, p.errAt(attr.NameRange, "unknown constraint attribute %q", attr.Name)
		}
	}
	return c, nil
}

// convertIndex decodes an index block nested in the table or view
// parentName — the parent is named in the schema-inheritance rejection.
func (p *parser) convertIndex(block *hclsyntax.Block, parentKind, parentName string) (*Index, error) {
	name, err := p.blockLabel(block)
	if err != nil {
		return nil, err
	}
	idx := &Index{Name: name, Kind: "nonclustered"}
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return nil, p.errAt(item.block.TypeRange, "unknown index nested block %q", item.block.Type)
		}
		attr := item.attr
		switch attr.Name {
		case "schema":
			return nil, p.errAt(attr.NameRange, "index %q cannot declare a schema; indexes inherit their parent %s %q's schema", name, parentKind, parentName)
		case "kind":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "kind", false)
			if err != nil {
				return nil, err
			}
			idx.Kind = s
		case "unique":
			b, err := p.decodeBool(attr)
			if err != nil {
				return nil, err
			}
			idx.Unique = b
		case "columns":
			list, err := p.decodeList(attr, "columns")
			if err != nil {
				return nil, err
			}
			idx.Columns = list
		case "include":
			list, err := p.decodeList(attr, "include")
			if err != nil {
				return nil, err
			}
			idx.Included = list
		case "key_directions":
			list, err := p.decodeList(attr, "key_directions")
			if err != nil {
				return nil, err
			}
			idx.KeyDirections = list
		case "filter":
			s, err := p.decodeNameLiteral(attr, "filter")
			if err != nil {
				return nil, err
			}
			idx.Filter = &s
		default:
			return nil, p.errAt(attr.NameRange, "unknown index attribute %q", attr.Name)
		}
	}
	return idx, nil
}

func (p *parser) convertView(block *hclsyntax.Block, name string) (*View, error) {
	v := &View{Name: name}
	seen := false
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			switch item.block.Type {
			case "index":
				idx, err := p.convertIndex(item.block, "view", name)
				if err != nil {
					return nil, err
				}
				v.Indexes = append(v.Indexes, idx)
			default:
				return nil, p.errAt(item.block.TypeRange, "unknown view nested block %q", item.block.Type)
			}
			continue
		}
		attr := item.attr
		switch attr.Name {
		case "body":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "body", true)
			if err != nil {
				return nil, err
			}
			v.Body = s
			seen = true
		case "schema":
			s, err := p.decodeNameLiteral(attr, "schema")
			if err != nil {
				return nil, err
			}
			v.Schema = s
		default:
			return nil, p.errAt(attr.NameRange, "unknown view attribute %q", attr.Name)
		}
	}
	if !seen {
		return nil, p.errAt(block.DefRange(), "view %q requires a body", v.Name)
	}
	return v, nil
}

// convertProcedural decodes a body-bearing block — procedure, function,
// DML trigger, or database-scoped DDL trigger. The body is required
// (quoted string or plain heredoc). allowSchema admits the optional
// `schema` owner attribute; a database-scoped DDL trigger refuses it by
// name, because it is never assigned the default schema. allowOn admits
// the DML trigger's optional `on` parent reference. Nested blocks are
// refused.
func (p *parser) convertProcedural(block *hclsyntax.Block, name string, allowSchema, allowOn bool) (body, schema, on string, err error) {
	seen := false
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return "", "", "", p.errAt(item.block.TypeRange, "unexpected nested block %q in %s %q", item.block.Type, block.Type, name)
		}
		attr := item.attr
		switch attr.Name {
		case "body":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "body", true)
			if err != nil {
				return "", "", "", err
			}
			body = s
			seen = true
		case "schema":
			if !allowSchema {
				return "", "", "", p.errAt(attr.NameRange, "%s %q does not accept a schema attribute; DDL triggers are database-scoped", block.Type, name)
			}
			s, err := p.decodeNameLiteral(attr, "schema")
			if err != nil {
				return "", "", "", err
			}
			schema = s
		case "on":
			if !allowOn {
				return "", "", "", p.errAt(attr.NameRange, "unknown %s attribute %q", block.Type, attr.Name)
			}
			s, err := p.decodeNameLiteral(attr, "on")
			if err != nil {
				return "", "", "", err
			}
			on = s
		default:
			return "", "", "", p.errAt(attr.NameRange, "unknown %s attribute %q", block.Type, attr.Name)
		}
	}
	if !seen {
		return "", "", "", p.errAt(block.DefRange(), "%s %q requires a body", block.Type, name)
	}
	return body, schema, on, nil
}

// decodeNameLiteral decodes a quoted-string literal that must name or
// express something non-empty: the `schema` owner attribute, the DML
// trigger's `on` parent, a column `collation`, and an index `filter`. An
// empty or whitespace-only literal reaches no object and no predicate, so
// it is refused at its source with its location.
func (p *parser) decodeNameLiteral(attr *hclsyntax.Attribute, name string) (string, error) {
	s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, name, false)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(s) == "" {
		return "", p.errAt(attr.Expr.Range(), "%s cannot be empty", name)
	}
	return s, nil
}

func (p *parser) convertType(block *hclsyntax.Block, name string) (*Type, error) {
	t := &Type{Name: name}
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return nil, p.errAt(item.block.TypeRange, "unknown type nested block %q", item.block.Type)
		}
		attr := item.attr
		switch attr.Name {
		case "base":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "base", false)
			if err != nil {
				return nil, err
			}
			t.Base = s
		case "length":
			n, err := p.decodeInt(attr)
			if err != nil {
				return nil, err
			}
			t.Length = n
		case "schema":
			s, err := p.decodeNameLiteral(attr, "schema")
			if err != nil {
				return nil, err
			}
			t.Schema = s
		default:
			return nil, p.errAt(attr.NameRange, "unknown type attribute %q", attr.Name)
		}
	}
	return t, nil
}

func (p *parser) convertSequence(block *hclsyntax.Block, name string) (*Sequence, error) {
	q := &Sequence{Name: name}
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return nil, p.errAt(item.block.TypeRange, "unknown sequence nested block %q", item.block.Type)
		}
		attr := item.attr
		switch attr.Name {
		case "start":
			n, err := p.decodeSignedInt(attr)
			if err != nil {
				return nil, err
			}
			q.Start = n
		case "minimum":
			n, err := p.decodeSignedInt(attr)
			if err != nil {
				return nil, err
			}
			q.Minimum = n
		case "maximum":
			n, err := p.decodeSignedInt(attr)
			if err != nil {
				return nil, err
			}
			q.Maximum = n
		case "increment":
			n, err := p.decodeSignedInt(attr)
			if err != nil {
				return nil, err
			}
			q.Increment = &n
		case "cycle":
			b, err := p.decodeBool(attr)
			if err != nil {
				return nil, err
			}
			q.Cycle = b
		case "schema":
			s, err := p.decodeNameLiteral(attr, "schema")
			if err != nil {
				return nil, err
			}
			q.Schema = s
		case "data_type":
			s, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "data_type", false)
			if err != nil {
				return nil, err
			}
			q.DataType = &s
		default:
			return nil, p.errAt(attr.NameRange, "unknown sequence attribute %q", attr.Name)
		}
	}
	return q, nil
}

func (p *parser) convertSynonym(block *hclsyntax.Block, name string) (*Synonym, error) {
	s := &Synonym{Name: name}
	for _, item := range p.bodyItems(block.Body) {
		if item.block != nil {
			return nil, p.errAt(item.block.TypeRange, "unknown synonym nested block %q", item.block.Type)
		}
		attr := item.attr
		switch attr.Name {
		case "target":
			str, err := p.decodeLiteral(attr.Expr.Range(), attr.Expr, "target", false)
			if err != nil {
				return nil, err
			}
			s.Target = str
		case "schema":
			schema, err := p.decodeNameLiteral(attr, "schema")
			if err != nil {
				return nil, err
			}
			s.Schema = schema
		default:
			return nil, p.errAt(attr.NameRange, "unknown synonym attribute %q", attr.Name)
		}
	}
	return s, nil
}

// decodeLiteral decodes the expression at r. The permitted form is a quoted
// string everywhere; when allowHeredoc is set — procedural bodies only, per
// the declaration spec — a plain HCL heredoc (<<DELIMITER, not
// <<-DELIMITER) is also permitted. The source range is re-lexed and the
// literal tokens are decoded with hclsyntax.ParseStringLiteralToken, reusing
// HCL's own escape rules without routing string data through cty values —
// cty.StringVal NFC-normalizes, which would silently rewrite decomposed
// Unicode. The value is returned exactly as represented: no trimming,
// normalization, or re-scanning. Interpolation and directive tokens are
// rejected, never evaluated.
func (p *parser) decodeLiteral(r hcl.Range, expr hclsyntax.Expression, name string, allowHeredoc bool) (string, error) {
	forms := "a quoted string"
	if allowHeredoc {
		forms = "a quoted string or a plain heredoc"
	}
	if _, ok := expr.(*hclsyntax.TemplateExpr); !ok {
		return "", p.errAt(r, "%s must be "+forms, name)
	}
	src := p.src
	if r.Start.Byte >= len(src) || r.End.Byte > len(src) {
		return "", p.errAt(r, "%s must be "+forms, name)
	}
	start, end := r.Start.Byte, r.End.Byte

	var litType, openType, closeType hclsyntax.TokenType
	switch {
	case src[start] == '"':
		litType, openType, closeType = hclsyntax.TokenQuotedLit, hclsyntax.TokenOQuote, hclsyntax.TokenCQuote
	case start+1 < len(src) && src[start] == '<' && src[start+1] == '<':
		if !allowHeredoc {
			return "", p.errAt(r, "%s must be a quoted string; plain heredocs are only allowed for procedural bodies", name)
		}
		if start+2 < len(src) && src[start+2] == '-' {
			return "", p.errAt(r, "%s: indented (<<-) heredocs are not supported; use a plain heredoc (<<DELIMITER)", name)
		}
		litType, openType, closeType = hclsyntax.TokenStringLit, hclsyntax.TokenOHeredoc, hclsyntax.TokenCHeredoc
		// The scanner only recognizes a heredoc's closing delimiter when its
		// line ending follows it; without the ending the delimiter lexes as
		// payload. Extend the slice through the delimiter's line ending.
		for end < len(src) && (src[end] == '\r' || src[end] == '\n') {
			end++
		}
	default:
		return "", p.errAt(r, "%s must be "+forms, name)
	}

	toks, diags := hclsyntax.LexExpression(src[start:end], p.path, hcl.Pos{Line: r.Start.Line, Column: r.Start.Column})
	if diags.HasErrors() {
		return "", p.literalDiagError(name, diags)
	}

	// Shape: opener, literal tokens, closer, then only the heredoc's closing
	// line ending and EOF. Any interpolation or directive token is rejected
	// even when its contents would be constant.
	var out strings.Builder
	const (
		wantOpen = iota
		inLiteral
		afterClose
	)
	state := wantOpen
	for _, tok := range toks {
		switch state {
		case wantOpen:
			if tok.Type != openType {
				return "", p.unexpectedLiteralToken(name, tok)
			}
			state = inLiteral
		case inLiteral:
			switch tok.Type {
			case litType:
				s, litDiags := hclsyntax.ParseStringLiteralToken(tok)
				if litDiags.HasErrors() {
					return "", p.literalDiagError(name, litDiags)
				}
				out.WriteString(s)
			case closeType:
				state = afterClose
			default:
				return "", p.rejectedTemplateToken(name, tok)
			}
		case afterClose:
			if tok.Type != hclsyntax.TokenNewline && tok.Type != hclsyntax.TokenEOF {
				return "", p.errAt(tok.Range, "%s: unexpected %s after closing delimiter", name, tok.Type)
			}
		}
	}
	if state != afterClose {
		return "", p.errAt(r, "%s: unterminated string or heredoc", name)
	}
	return out.String(), nil
}

// rejectedTemplateToken names an interpolation or directive sequence found
// where only literal content is allowed.
func (p *parser) rejectedTemplateToken(name string, tok hclsyntax.Token) error {
	if tok.Type == hclsyntax.TokenTemplateInterp || tok.Type == hclsyntax.TokenTemplateControl || tok.Type == hclsyntax.TokenTemplateSeqEnd {
		return p.errAt(tok.Range, "%s contains an interpolation or directive sequence; escape it as $${ or %%%%{", name)
	}
	return p.unexpectedLiteralToken(name, tok)
}

func (p *parser) unexpectedLiteralToken(name string, tok hclsyntax.Token) error {
	return p.errAt(tok.Range, "%s: unexpected %s in literal", name, tok.Type)
}

// literalDiagError renders the first error diagnostic from HCL lexical or
// escape decoding, naming the attribute it occurred in.
func (p *parser) literalDiagError(name string, diags hcl.Diagnostics) error {
	for _, d := range diags {
		if d == nil || d.Severity != hcl.DiagError {
			continue
		}
		loc := "line 1, col 1"
		if d.Subject != nil {
			loc = fmt.Sprintf("line %d, col %d", d.Subject.Start.Line, d.Subject.Start.Column)
		}
		msg := d.Summary
		if d.Detail != "" && d.Detail != d.Summary {
			msg = fmt.Sprintf("%s — %s", msg, d.Detail)
		}
		return fmt.Errorf("%s: %s: %s: %s", p.path, loc, name, msg)
	}
	return fmt.Errorf("%s: %s: invalid literal", p.path, name)
}

// decodeList decodes the expression at r as a tuple of quoted strings. Every
// element must be a quoted string literal — no numbers, booleans, nested
// tuples, or other expressions.
func (p *parser) decodeList(attr *hclsyntax.Attribute, name string) ([]string, error) {
	expr := attr.Expr
	tuple, ok := expr.(*hclsyntax.TupleConsExpr)
	if !ok {
		return nil, p.errAt(expr.Range(), "%s must be a list of quoted strings", name)
	}
	items := make([]string, 0, len(tuple.Exprs))
	for i, el := range tuple.Exprs {
		if _, ok := el.(*hclsyntax.TemplateExpr); !ok {
			return nil, p.errAt(el.Range(), "%s: item %d must be a quoted string", name, i)
		}
		s, err := p.decodeLiteral(el.Range(), el, fmt.Sprintf("%s[%d]", name, i), false)
		if err != nil {
			return nil, err
		}
		items = append(items, s)
	}
	return items, nil
}

// decodeBool decodes the expression at attr as a boolean literal.
func (p *parser) decodeBool(attr *hclsyntax.Attribute) (bool, error) {
	expr := attr.Expr
	lv, ok := expr.(*hclsyntax.LiteralValueExpr)
	if !ok || lv.Val.IsNull() || !lv.Val.Type().Equals(cty.Bool) {
		return false, p.errAt(expr.Range(), "%s must be a boolean", attr.Name)
	}
	if lv.Val == cty.True {
		return true, nil
	}
	if lv.Val == cty.False {
		return false, nil
	}
	return false, p.errAt(expr.Range(), "%s must be a boolean", attr.Name)
}

// decodeInt decodes the expression at attr as a non-negative decimal integer
// literal. The source text must be decimal digits — no sign, no hex, no
// decimal point — and must fit in the existing signed integer range; overflow
// fails here, before engine-specific checks.
func (p *parser) decodeInt(attr *hclsyntax.Attribute) (int, error) {
	expr := attr.Expr
	lv, ok := expr.(*hclsyntax.LiteralValueExpr)
	if !ok || lv.Val.IsNull() || !lv.Val.Type().Equals(cty.Number) {
		return 0, p.errAt(expr.Range(), "%s must be a non-negative decimal integer", attr.Name)
	}
	r := expr.Range()
	if r.End.Byte > len(p.src) {
		return 0, p.errAt(r, "%s must be a non-negative decimal integer", attr.Name)
	}
	digits := string(p.src[r.Start.Byte:r.End.Byte])
	if len(digits) == 0 {
		return 0, p.errAt(r, "%s must be a non-negative decimal integer", attr.Name)
	}
	for _, c := range digits {
		if c < '0' || c > '9' {
			return 0, p.errAt(r, "%s must be a non-negative decimal integer literal, got %q", attr.Name, digits)
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0, p.errAt(r, "%s value %q does not fit in the platform integer range", attr.Name, digits)
	}
	return n, nil
}

// decodeSignedInt decodes the expression at attr as a decimal integer
// literal with an optional leading minus — the identity seed/increment and
// sequence start/minimum/maximum/increment facts, the only integer
// declaration facts that may be negative. The source text must be an
// optional '-' followed by decimal digits — no hex, no decimal point — and
// the value must fit in the platform signed integer range; overflow fails
// here, before engine-specific checks.
func (p *parser) decodeSignedInt(attr *hclsyntax.Attribute) (int, error) {
	expr := attr.Expr
	if !isDecimalNumber(expr) {
		return 0, p.errAt(expr.Range(), "%s must be a decimal integer", attr.Name)
	}
	r := expr.Range()
	if r.End.Byte > len(p.src) {
		return 0, p.errAt(r, "%s must be a decimal integer", attr.Name)
	}
	digits := string(p.src[r.Start.Byte:r.End.Byte])
	if len(digits) == 0 {
		return 0, p.errAt(r, "%s must be a decimal integer", attr.Name)
	}
	body := digits
	if body[0] == '-' {
		body = body[1:]
	}
	if len(body) == 0 {
		return 0, p.errAt(r, "%s must be a decimal integer, got %q", attr.Name, digits)
	}
	for _, c := range body {
		if c < '0' || c > '9' {
			return 0, p.errAt(r, "%s must be a decimal integer literal, got %q", attr.Name, digits)
		}
	}
	n, err := strconv.Atoi(digits)
	if err != nil {
		return 0, p.errAt(r, "%s value %q does not fit in the platform integer range", attr.Name, digits)
	}
	return n, nil
}

// isDecimalNumber reports whether expr is a decimal number literal, or a
// negation of one — HCL parses -1 as a UnaryOpExpr wrapping a number
// literal rather than a bare LiteralValueExpr, and the signed integer
// attributes must accept both forms. The source-text check in
// decodeSignedInt still enforces the digit-only spelling.
func isDecimalNumber(expr hclsyntax.Expression) bool {
	switch e := expr.(type) {
	case *hclsyntax.LiteralValueExpr:
		return !e.Val.IsNull() && e.Val.Type().Equals(cty.Number)
	case *hclsyntax.UnaryOpExpr:
		inner, ok := e.Val.(*hclsyntax.LiteralValueExpr)
		return e.Op == hclsyntax.OpNegate && ok && !inner.Val.IsNull() && inner.Val.Type().Equals(cty.Number)
	}
	return false
}
