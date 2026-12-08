package desired

import (
	"fmt"
	"strings"
)

type tokenKind int

const (
	tEOF tokenKind = iota
	tIdent
	tString
	tTripleString
	tNumber
	tBool
	tLBrace
	tRBrace
	tLBracket
	tRBracket
	tComma
	tEq
)

type token struct {
	kind tokenKind
	text string
	line int
	col  int
}

// lex tokenizes the file. It errors with a location when a character is not part of the grammar.
func lex(file string) ([]token, error) {
	var toks []token
	i, line, col := 0, 1, 1

	advance := func(n int) {
		for k := 0; k < n; k++ {
			if file[i] == '\n' {
				line++
				col = 1
			} else {
				col++
			}
			i++
		}
	}

	for i < len(file) {
		c := file[i]
		switch {
		case c == ' ' || c == '\t' || c == '\r':
			advance(1)
			continue
		case c == '\n':
			advance(1)
			continue
		case c == '#' || (c == '/' && i+1 < len(file) && file[i+1] == '/'):
			for i < len(file) && file[i] != '\n' {
				advance(1)
			}
			continue
		case c == '{':
			toks = append(toks, token{tLBrace, "{", line, col})
			advance(1)
		case c == '}':
			toks = append(toks, token{tRBrace, "}", line, col})
			advance(1)
		case c == '[':
			toks = append(toks, token{tLBracket, "[", line, col})
			advance(1)
		case c == ']':
			toks = append(toks, token{tRBracket, "]", line, col})
			advance(1)
		case c == ',':
			toks = append(toks, token{tComma, ",", line, col})
			advance(1)
		case c == '=':
			toks = append(toks, token{tEq, "=", line, col})
			advance(1)
		case c == '"' && i+3 <= len(file) && file[i:i+3] == `"""`:
			// Triple-quoted opaque body: literal text, never interpolated.
			startLine, startCol := line, col
			i += 3
			col += 3
			content := i
			end := strings.Index(file[i:], `"""`)
			if end == -1 {
				return nil, fmt.Errorf("unterminated triple-quoted string at line %d, col %d", startLine, startCol)
			}
			body := file[content : content+end]
			for k := content; k < content+end; k++ {
				if file[k] == '\n' {
					line++
					col = 1
				} else {
					col++
				}
			}
			i = content + end + 3 // skip closing triple quotes
			col += 3              // the closing triple quotes
			toks = append(toks, token{tTripleString, body, startLine, startCol})
		case c == '"':
			startLine, startCol := line, col
			i++
			col++
			var sb strings.Builder
			for i < len(file) && file[i] != '"' {
				if file[i] == '\\' && i+1 < len(file) {
					switch file[i+1] {
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					case '"':
						sb.WriteByte('"')
					case '\\':
						sb.WriteByte('\\')
					default:
						return nil, fmt.Errorf("unknown escape \\%c at line %d, col %d", file[i+1], startLine, startCol)
					}
					i += 2
					col += 2
					continue
				}
				sb.WriteByte(file[i])
				if file[i] == '\n' {
					line++
					col = 1
				} else {
					col++
				}
				i++
			}
			if i >= len(file) {
				return nil, fmt.Errorf("unterminated string at line %d, col %d", startLine, startCol)
			}
			i++ // skip closing quote
			col++
			toks = append(toks, token{tString, sb.String(), startLine, startCol})
		case isDigit(c):
			startLine, startCol := line, col
			j := i
			for j < len(file) && isDigit(file[j]) {
				j++
			}
			tokText := file[i:j]
			i = j
			col += len(tokText)
			toks = append(toks, token{tNumber, tokText, startLine, startCol})
		case isAlpha(c) || c == '_':
			startLine, startCol := line, col
			j := i
			for j < len(file) && (isAlpha(file[j]) || isDigit(file[j]) || file[j] == '_') {
				j++
			}
			tokText := file[i:j]
			i = j
			for k := 0; k < len(tokText); k++ {
				col++
			}
			if tokText == "true" || tokText == "false" {
				toks = append(toks, token{tBool, tokText, startLine, startCol})
			} else {
				toks = append(toks, token{tIdent, tokText, startLine, startCol})
			}
		default:
			return nil, fmt.Errorf("unexpected character '%c' at line %d, col %d", c, line, col)
		}
	}
	toks = append(toks, token{tEOF, "", line, col})
	return toks, nil
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
