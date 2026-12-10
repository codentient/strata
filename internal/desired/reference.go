package desired

import "strings"

// referenceProblem classifies why decodeReference could not decode a
// reference, so each caller can report the defect in its own diagnostic
// vocabulary. At most one problem is reported: the first defect in scan
// order.
type referenceProblem struct {
	// EmptyPart is 1 when the schema part is empty and 2 when the name
	// part is empty. An empty-name problem still returns the decoded
	// schema part, so a caller can keep checking it.
	EmptyPart int
	// TooManyParts is set when the reference carries more than two parts —
	// cross-database and cross-server forms are outside the supported set.
	TooManyParts bool
	// Malformed is set for unterminated brackets, stray brackets inside a
	// bare part, and bytes between a closing bracket and the next
	// separator.
	Malformed bool
}

// decodeReference splits a SQL Server qualified reference into its owner
// schema and object name. A reference is one or two dot-separated parts;
// each part is either bracketed — [name], inside which ]] is an escaped ]
// — or bare. Bare parts are trimmed of surrounding whitespace; bracketed
// parts keep their bytes, because spaces inside brackets are significant
// identifier bytes. A one-part reference takes defaultSchema as its owner
// and reports qualified false; a two-part reference reports qualified true.
// More than two parts, empty parts, unterminated brackets, stray brackets,
// and junk after a closing bracket are problems, never guesses.
func decodeReference(ref, defaultSchema string) (schema, name string, qualified bool, problem *referenceProblem) {
	parts, problem := splitReference(ref)
	switch {
	case problem != nil:
		if problem.EmptyPart == 2 && len(parts) == 1 {
			return parts[0], "", true, problem
		}
		return "", "", false, problem
	case len(parts) == 1:
		return defaultSchema, parts[0], false, nil
	case len(parts) == 2:
		return parts[0], parts[1], true, nil
	default:
		// splitReference returns exactly two parts when it finds no
		// problem; the fallback keeps a broken invariant from panicking.
		return "", "", false, &referenceProblem{Malformed: true}
	}
}

// splitReference scans a qualified reference into its parts. It stops at
// the first defect — an empty part, a third part, an unterminated bracket,
// a stray bracket, or junk after a closing bracket — and returns the
// problem alongside the parts decoded before it.
func splitReference(ref string) (parts []string, problem *referenceProblem) {
	i, n := 0, len(ref)
	for {
		// Whitespace around a separator is insignificant — skip it before
		// deciding whether the next part is bracketed or bare.
		for i < n && (ref[i] == ' ' || ref[i] == '\t') {
			i++
		}
		if i < n && ref[i] == '[' {
			part, next, ok := scanBracketedPart(ref, i)
			if !ok {
				return parts, &referenceProblem{Malformed: true}
			}
			if strings.TrimSpace(part) == "" {
				return parts, &referenceProblem{EmptyPart: len(parts) + 1}
			}
			parts = append(parts, part)
			i = next
			// After a closing bracket only a separator — optionally
			// preceded by whitespace — may follow.
			for i < n && (ref[i] == ' ' || ref[i] == '\t') {
				i++
			}
			if i < n && ref[i] != '.' {
				return parts, &referenceProblem{Malformed: true}
			}
		} else {
			start := i
			for i < n && ref[i] != '.' {
				if ref[i] == '[' || ref[i] == ']' {
					return parts, &referenceProblem{Malformed: true}
				}
				i++
			}
			part := strings.TrimSpace(ref[start:i])
			if part == "" {
				return parts, &referenceProblem{EmptyPart: len(parts) + 1}
			}
			parts = append(parts, part)
		}
		if len(parts) == 2 {
			if i >= n {
				return parts, nil
			}
			// A third part exists — cross-database and cross-server forms
			// are outside the supported set.
			return parts, &referenceProblem{TooManyParts: true}
		}
		if i >= n {
			return parts, nil
		}
		// The separator: consume the dot and scan the next part. A dot at
		// the very end leaves the name part empty.
		i++
		if i >= n {
			return parts, &referenceProblem{EmptyPart: len(parts) + 1}
		}
	}
}

// scanBracketedPart reads a [bracketed] part starting at ref[i] == '['.
// Inside the brackets ]] is an escaped ]; the part ends at the first
// unescaped ], and the bracketed bytes are returned exactly as written.
// ok is false when the bracket is never closed.
func scanBracketedPart(ref string, i int) (part string, next int, ok bool) {
	var b strings.Builder
	i++ // consume '['
	n := len(ref)
	for i < n {
		if ref[i] == ']' {
			if i+1 < n && ref[i+1] == ']' {
				b.WriteByte(']')
				i += 2
				continue
			}
			return b.String(), i + 1, true
		}
		b.WriteByte(ref[i])
		i++
	}
	return "", i, false
}
