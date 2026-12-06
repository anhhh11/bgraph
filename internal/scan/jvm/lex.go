// Package jvm scans Scala (.scala, .sc) and Groovy (.groovy) source files for package declarations, imports,
// top-level type declarations, path-like string literals and Spock test specifications.
package jvm

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// TokKind classifies a lexical token.
type TokKind byte

const (
	TokIdent TokKind = 'i'
	TokStr   TokKind = 's'
	TokPunct TokKind = 'p'
	TokNL    TokKind = 'n'
)

// Token is one lexical token produced by LexScala or LexGroovy.
type Token struct {
	Kind   TokKind
	Text   string
	Dyn    bool // string literal containing $ interpolation
	Quoted bool // backtick-quoted Scala identifier (`core-api`)
	Line   int
}

func isIdentStart(r rune) bool { return r == '_' || r == '$' || unicode.IsLetter(r) }
func isIdentPart(r rune) bool  { return isIdentStart(r) || unicode.IsDigit(r) }

func isOpRune(r rune) bool {
	switch r {
	case '=', '<', '>', '!', '+', '-', '*', '/', '%', '&', '|', '^', '~', '?', ':':
		return true
	}
	return false
}

// keepPathLiteral reports whether s is a non-interpolated single-line string literal that could name a relative path.
func keepPathLiteral(s string, dyn bool) bool {
	return !dyn && len(s) > 1 && len(s) < 512 && strings.ContainsAny(s, `/\`) && !strings.ContainsAny(s, "\n\r")
}

// LexScala tokenizes Scala 2 and Scala 3 source text (including .sbt and .mill/.sc files).
// It handles // line comments, nested /* /* ... */ */ block comments, raw and interpolated """...""" strings
// (including closing runs of >3 quotes), single-line "..." / s"..." / raw"..." strings with nested ${...} blocks,
// character literals vs Scala 2 'symbol / Scala 3 'quote tokens, and `backtick` identifiers.
// ok is false when a comment or string literal is unterminated.
func LexScala(src []byte) (toks []Token, pathLits []string, ok bool) {
	s := string(src)
	n := len(s)
	i := 0
	line := 1
	if strings.HasPrefix(s, "#!") {
		for i < n && s[i] != '\n' {
			i++
		}
	}
	addLit := func(lit string, dyn bool) {
		if keepPathLiteral(lit, dyn) {
			pathLits = append(pathLits, lit)
		}
	}

	for i < n {
		c := s[i]
		switch {
		case c == '\n':
			toks = append(toks, Token{Kind: TokNL, Text: "\n", Line: line})
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case c == '/' && i+1 < n && s[i+1] == '/':
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			depth := 1
			i += 2
			for i < n && depth > 0 {
				if s[i] == '/' && i+1 < n && s[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if s[i] == '*' && i+1 < n && s[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				if s[i] == '\n' {
					line++
				}
				i++
			}
			if depth > 0 {
				return toks, pathLits, false
			}
		case c == '`':
			startLine := line
			j := i + 1
			for j < n && s[j] != '`' && s[j] != '\n' {
				j++
			}
			if j >= n || s[j] != '`' || j == i+1 {
				return toks, pathLits, false
			}
			toks = append(toks, Token{Kind: TokIdent, Text: s[i+1 : j], Quoted: true, Line: startLine})
			i = j + 1
		case c == '"':
			next, tok, okStr := lexScalaString(s, i, &line, false, false)
			if !okStr {
				return toks, pathLits, false
			}
			toks = append(toks, tok)
			addLit(tok.Text, tok.Dyn)
			i = next
		case c == '\'':
			if end, okChar := scanScalaCharLiteral(s, i); okChar {
				i = end
				continue
			}
			// Scala 2 symbol literal ('foo) or Scala 3 quote ('{...} / '[...]): emit punctuation '\'' and continue.
			toks = append(toks, Token{Kind: TokPunct, Text: "'", Line: line})
			i++
		default:
			r, sz := utf8.DecodeRuneInString(s[i:])
			if isIdentStart(r) {
				j := i + sz
				for j < n {
					r2, sz2 := utf8.DecodeRuneInString(s[j:])
					if !isIdentPart(r2) {
						break
					}
					j += sz2
				}
				ident := s[i:j]
				// Scala string interpolator: s"...", f"...", raw"...", custom"""..."""
				if j < n && s[j] == '"' {
					next, tok, okStr := lexScalaString(s, j, &line, true, ident == "raw")
					if !okStr {
						return toks, pathLits, false
					}
					// An interpolator without $ (e.g. raw"a/b") is static; $ident / ${...} sets tok.Dyn.
					if ident != "raw" && ident != "s" && ident != "f" {
						tok.Dyn = true
					}
					toks = append(toks, tok)
					addLit(tok.Text, tok.Dyn)
					i = next
					continue
				}
				toks = append(toks, Token{Kind: TokIdent, Text: ident, Line: line})
				i = j
				continue
			}
			if unicode.IsDigit(r) {
				j := i + sz
				for j < n && (unicode.IsDigit(rune(s[j])) || unicode.IsLetter(rune(s[j])) || s[j] == '_' ||
					(s[j] == '.' && j+1 < n && unicode.IsDigit(rune(s[j+1])))) {
					j++
				}
				i = j
				continue
			}
			// Multi-char Scala arrows/operators we care about (`=>`, `<-`).
			if c == '=' && i+1 < n && s[i+1] == '>' {
				toks = append(toks, Token{Kind: TokPunct, Text: "=>", Line: line})
				i += 2
				continue
			}
			if c == '<' && i+1 < n && s[i+1] == '-' {
				toks = append(toks, Token{Kind: TokPunct, Text: "<-", Line: line})
				i += 2
				continue
			}
			toks = append(toks, Token{Kind: TokPunct, Text: string(r), Line: line})
			i += sz
		}
	}
	return toks, dedupeKeepOrder(pathLits), true
}

func lexScalaString(s string, i int, line *int, interpolated, isRaw bool) (next int, tok Token, ok bool) {
	n := len(s)
	startLine := *line
	if i+2 < n && s[i+1] == '"' && s[i+2] == '"' {
		i += 3
		start := i
		dyn := false
		for i < n {
			if interpolated && s[i] == '$' && i+1 < n {
				if s[i+1] == '$' {
					i += 2
					continue
				}
				if s[i+1] == '{' {
					dyn = true
					endBrace, okB := skipScalaInterpBlock(s, i+2, line)
					if !okB {
						return n, Token{}, false
					}
					i = endBrace
					continue
				}
				r2, _ := utf8.DecodeRuneInString(s[i+1:])
				if isIdentStart(r2) {
					dyn = true
				}
			}
			if i+2 < n && s[i] == '"' && s[i+1] == '"' && s[i+2] == '"' {
				// Consume any extra consecutive quotes so """a"b"""" closes after the trailing quote.
				j := i + 3
				for j < n && s[j] == '"' {
					j++
				}
				endContent := j - 3
				return j, Token{Kind: TokStr, Text: s[start:endContent], Dyn: dyn, Line: startLine}, true
			}
			if s[i] == '\n' {
				*line++
			}
			i++
		}
		return n, Token{}, false
	}

	// Single-line string "..."
	i++
	start := i
	dyn := false
	for i < n {
		ch := s[i]
		if !isRaw && ch == '\\' {
			if i+1 >= n || s[i+1] == '\n' {
				return n, Token{}, false
			}
			i += 2
			continue
		}
		if interpolated && ch == '$' && i+1 < n {
			if s[i+1] == '$' {
				i += 2
				continue
			}
			if s[i+1] == '{' {
				dyn = true
				endBrace, okB := skipScalaInterpBlock(s, i+2, line)
				if !okB {
					return n, Token{}, false
				}
				i = endBrace
				continue
			}
			r2, _ := utf8.DecodeRuneInString(s[i+1:])
			if isIdentStart(r2) {
				dyn = true
			}
		}
		if ch == '"' {
			return i + 1, Token{Kind: TokStr, Text: s[start:i], Dyn: dyn, Line: startLine}, true
		}
		if ch == '\n' {
			return n, Token{}, false
		}
		i++
	}
	return n, Token{}, false
}

func skipScalaInterpBlock(s string, i int, line *int) (int, bool) {
	n := len(s)
	depth := 1
	for i < n && depth > 0 {
		switch s[i] {
		case '{':
			depth++
			i++
		case '}':
			depth--
			i++
		case '\n':
			*line++
			i++
		case '`':
			j := i + 1
			for j < n && s[j] != '`' && s[j] != '\n' {
				j++
			}
			if j >= n || s[j] != '`' || j == i+1 {
				return n, false
			}
			i = j + 1
		case '\'':
			if end, okChar := scanScalaCharLiteral(s, i); okChar {
				i = end
				continue
			}
			i++
		case '/':
			if i+1 < n && s[i+1] == '/' {
				i += 2
				for i < n && s[i] != '\n' {
					i++
				}
				continue
			}
			if i+1 < n && s[i+1] == '*' {
				cdepth := 1
				i += 2
				for i < n && cdepth > 0 {
					if s[i] == '/' && i+1 < n && s[i+1] == '*' {
						cdepth++
						i += 2
						continue
					}
					if s[i] == '*' && i+1 < n && s[i+1] == '/' {
						cdepth--
						i += 2
						continue
					}
					if s[i] == '\n' {
						*line++
					}
					i++
				}
				if cdepth > 0 {
					return n, false
				}
				continue
			}
			i++
		case '"':
			next, _, ok := lexScalaString(s, i, line, false, false)
			if !ok {
				return n, false
			}
			i = next
		default:
			r, sz := utf8.DecodeRuneInString(s[i:])
			if isIdentStart(r) {
				j := i + sz
				for j < n {
					r2, sz2 := utf8.DecodeRuneInString(s[j:])
					if !isIdentPart(r2) {
						break
					}
					j += sz2
				}
				ident := s[i:j]
				if j < n && s[j] == '"' {
					next, _, ok := lexScalaString(s, j, line, true, ident == "raw")
					if !ok {
						return n, false
					}
					i = next
					continue
				}
				i = j
				continue
			}
			i += sz
		}
	}
	return i, depth == 0
}

// scanScalaCharLiteral matches a valid Scala character literal ('a', '\n', '\u0041', '\123') and returns the index
// after the closing quote. Scala 2 symbol literals ('foo) return false because no closing '\” follows one char/escape.
func scanScalaCharLiteral(s string, i int) (int, bool) {
	n := len(s)
	if i+2 >= n || s[i] != '\'' {
		return 0, false
	}
	j := i + 1
	if s[j] == '\n' || s[j] == '\r' || s[j] == '\'' {
		return 0, false
	}
	if s[j] == '\\' {
		j++
		if j >= n {
			return 0, false
		}
		switch s[j] {
		case 'u', 'U':
			for j < n && (s[j] == 'u' || s[j] == 'U') {
				j++
			}
			if j+4 > n {
				return 0, false
			}
			for k := 0; k < 4; k++ {
				ch := s[j+k]
				if !((ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'f') || (ch >= 'A' && ch <= 'F')) {
					return 0, false
				}
			}
			j += 4
		case '0', '1', '2', '3', '4', '5', '6', '7':
			digits := 0
			for j < n && digits < 3 && s[j] >= '0' && s[j] <= '7' {
				j++
				digits++
			}
		default:
			_, sz := utf8.DecodeRuneInString(s[j:])
			j += sz
		}
	} else {
		_, sz := utf8.DecodeRuneInString(s[j:])
		j += sz
	}
	if j < n && s[j] == '\'' {
		return j + 1, true
	}
	return 0, false
}

// LexGroovy tokenizes Groovy source text (including Spock specifications).
// It handles // and /* ... */ comments, ”'...”', """...""", '...', "..." (GStrings with ${...}),
// slashy /.../ regexes (distinguished from division), and dollar-slashy $/.../$ strings.
func LexGroovy(src []byte) (toks []Token, pathLits []string, ok bool) {
	s := string(src)
	n := len(s)
	i := 0
	line := 1
	if strings.HasPrefix(s, "#!") {
		for i < n && s[i] != '\n' {
			i++
		}
	}
	addLit := func(lit string, dyn bool) {
		if keepPathLiteral(lit, dyn) {
			pathLits = append(pathLits, lit)
		}
	}

	for i < n {
		c := s[i]
		switch {
		case c == '\n':
			toks = append(toks, Token{Kind: TokNL, Text: "\n", Line: line})
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == '\f':
			i++
		case c == '/' && i+1 < n && s[i+1] == '/':
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			j := strings.Index(s[i+2:], "*/")
			if j < 0 {
				return toks, pathLits, false
			}
			line += strings.Count(s[i+2:i+2+j], "\n")
			i += j + 4
		case c == '$' && i+1 < n && s[i+1] == '/':
			// Dollar-slashy string: $/ ... /$ (escapes: $$, $/)
			startLine := line
			i += 2
			start := i
			dyn := false
			closed := false
			for i < n {
				if i+1 < n && s[i] == '/' && s[i+1] == '$' {
					lit := s[start:i]
					toks = append(toks, Token{Kind: TokStr, Text: lit, Dyn: dyn, Line: startLine})
					addLit(lit, dyn)
					i += 2
					closed = true
					break
				}
				if s[i] == '$' && i+1 < n {
					if s[i+1] == '$' || s[i+1] == '/' {
						i += 2
						continue
					}
					if s[i+1] == '{' {
						dyn = true
						endBrace, okB := skipGroovyInterpBlock(s, i+2, &line)
						if !okB {
							return toks, pathLits, false
						}
						i = endBrace
						continue
					}
					r2, _ := utf8.DecodeRuneInString(s[i+1:])
					if isIdentStart(r2) {
						dyn = true
					}
				}
				if s[i] == '\n' {
					line++
				}
				i++
			}
			if !closed {
				return toks, pathLits, false
			}
		case c == '"' || c == '\'':
			next, tok, okStr := lexGroovyQuoted(s, i, &line)
			if !okStr {
				return toks, pathLits, false
			}
			toks = append(toks, tok)
			addLit(tok.Text, tok.Dyn)
			i = next
		case c == '/' && groovyRegexAllowed(toks):
			if next, tok, okRx := tryGroovySlashy(s, i, &line); okRx {
				toks = append(toks, tok)
				i = next
				continue
			}
			toks = append(toks, Token{Kind: TokPunct, Text: "/", Line: line})
			i++
		default:
			r, sz := utf8.DecodeRuneInString(s[i:])
			if isIdentStart(r) {
				j := i + sz
				for j < n {
					r2, sz2 := utf8.DecodeRuneInString(s[j:])
					if !isIdentPart(r2) {
						break
					}
					j += sz2
				}
				toks = append(toks, Token{Kind: TokIdent, Text: s[i:j], Line: line})
				i = j
				continue
			}
			if unicode.IsDigit(r) {
				j := i + sz
				for j < n && (unicode.IsDigit(rune(s[j])) || unicode.IsLetter(rune(s[j])) || s[j] == '_' ||
					(s[j] == '.' && j+1 < n && unicode.IsDigit(rune(s[j+1])))) {
					j++
				}
				// Emit a synthetic identifier-like marker so `10 / 2` sees an expression-ending token before `/`.
				toks = append(toks, Token{Kind: TokIdent, Text: "0", Line: line})
				i = j
				continue
			}
			toks = append(toks, Token{Kind: TokPunct, Text: string(r), Line: line})
			i += sz
		}
	}
	return toks, dedupeKeepOrder(pathLits), true
}

func lexGroovyQuoted(s string, i int, line *int) (int, Token, bool) {
	n := len(s)
	quote := s[i]
	startLine := *line
	isDouble := quote == '"'
	if i+2 < n && s[i+1] == quote && s[i+2] == quote {
		i += 3
		start := i
		dyn := false
		for i < n {
			if s[i] == '\\' {
				if i+1 >= n {
					return n, Token{}, false
				}
				if s[i+1] == '\n' {
					*line++
				}
				i += 2
				continue
			}
			if isDouble && s[i] == '$' && i+1 < n {
				if s[i+1] == '{' {
					dyn = true
					endBrace, okB := skipGroovyInterpBlock(s, i+2, line)
					if !okB {
						return n, Token{}, false
					}
					i = endBrace
					continue
				}
				r2, _ := utf8.DecodeRuneInString(s[i+1:])
				if isIdentStart(r2) {
					dyn = true
				}
			}
			if i+2 < n && s[i] == quote && s[i+1] == quote && s[i+2] == quote {
				return i + 3, Token{Kind: TokStr, Text: s[start:i], Dyn: dyn, Line: startLine}, true
			}
			if s[i] == '\n' {
				*line++
			}
			i++
		}
		return n, Token{}, false
	}

	i++
	start := i
	dyn := false
	for i < n {
		ch := s[i]
		if ch == '\\' {
			if i+1 >= n || s[i+1] == '\n' {
				return n, Token{}, false
			}
			i += 2
			continue
		}
		if isDouble && ch == '$' && i+1 < n {
			if s[i+1] == '{' {
				dyn = true
				endBrace, okB := skipGroovyInterpBlock(s, i+2, line)
				if !okB {
					return n, Token{}, false
				}
				i = endBrace
				continue
			}
			r2, _ := utf8.DecodeRuneInString(s[i+1:])
			if isIdentStart(r2) {
				dyn = true
			}
		}
		if ch == quote {
			return i + 1, Token{Kind: TokStr, Text: s[start:i], Dyn: dyn, Line: startLine}, true
		}
		if ch == '\n' {
			return n, Token{}, false
		}
		i++
	}
	return n, Token{}, false
}

func skipGroovyInterpBlock(s string, i int, line *int) (int, bool) {
	n := len(s)
	depth := 1
	for i < n && depth > 0 {
		switch s[i] {
		case '{':
			depth++
			i++
		case '}':
			depth--
			i++
		case '\n':
			*line++
			i++
		case '/':
			if i+1 < n && s[i+1] == '/' {
				i += 2
				for i < n && s[i] != '\n' {
					i++
				}
				continue
			}
			if i+1 < n && s[i+1] == '*' {
				j := strings.Index(s[i+2:], "*/")
				if j < 0 {
					return n, false
				}
				*line += strings.Count(s[i+2:i+2+j], "\n")
				i += j + 4
				continue
			}
			i++
		case '"', '\'':
			next, _, ok := lexGroovyQuoted(s, i, line)
			if !ok {
				return n, false
			}
			i = next
		default:
			i++
		}
	}
	return i, depth == 0
}

func groovyRegexAllowed(toks []Token) bool {
	for idx := len(toks) - 1; idx >= 0; idx-- {
		t := toks[idx]
		if t.Kind == TokNL {
			continue
		}
		if t.Kind == TokPunct {
			switch t.Text {
			case ")", "]", "}":
				return false
			}
			if len(t.Text) == 1 && (isOpRune(rune(t.Text[0])) || strings.ContainsRune("([,;{", rune(t.Text[0]))) {
				return true
			}
			return false
		}
		if t.Kind == TokIdent {
			switch t.Text {
			case "return", "throw", "case", "assert", "in", "as", "new", "def", "if", "while",
				"when", "then", "expect", "where", "and", "given", "setup", "cleanup":
				return true
			}
		}
		return false
	}
	return true
}

func tryGroovySlashy(s string, i int, line *int) (int, Token, bool) {
	n := len(s)
	if i+1 >= n || s[i+1] == '=' || s[i+1] == ' ' || s[i+1] == '\t' || s[i+1] == '\n' || s[i+1] == '\r' {
		return 0, Token{}, false
	}
	j := i + 1
	lines := 0
	for j < n {
		if s[j] == '\\' && j+1 < n && s[j+1] == '/' {
			j += 2
			continue
		}
		if s[j] == '/' {
			*line += lines
			return j + 1, Token{Kind: TokStr, Text: s[i+1 : j], Dyn: strings.Contains(s[i+1:j], "$"), Line: *line - lines}, true
		}
		if s[j] == '\n' {
			// Avoid misclassifying multi-line division: keep slashy strings single-line unless explicitly dollar-slashy.
			return 0, Token{}, false
		}
		j++
	}
	return 0, Token{}, false
}

func dedupeKeepOrder(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}
