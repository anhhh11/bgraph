// Package elixir lexes and scans Elixir source files (.ex, .exs) to extract
// module declarations, protocol implementations, alias/import/require/use directives,
// qualified module references, compile-time resources, and dynamic dispatch sites.
package elixir

import (
	"bytes"
	"strings"
	"unicode/utf8"
)

// MaxFileSize caps lexical scanning (matching other bgraph scanners); larger files return Uncertain.
const MaxFileSize = 10 << 20

const maxNesting = 512

// TokenKind classifies an Elixir lexical token.
type TokenKind uint8

const (
	Word    TokenKind = iota // lowercase identifier or keyword (may end in ? or !)
	Alias                    // capitalized module alias segment (e.g. Foo, MyApp)
	Atom                     // :atom or :"quoted"
	Attr                     // @attr module attribute
	String                   // "...", """...""", '...', '''...''', or ~sigil
	Char                     // ?a, ?\n, ?", ?# codepoint literal
	Number                   // numeric literal
	Punct                    // punctuation / operator
	Newline                  // line terminator (significant for statement boundaries in Elixir)
)

// Token is one lexed Elixir token.
type Token struct {
	Kind    TokenKind
	Text    string // raw text
	Decoded string // decoded content for String / Atom / Attr
	Line    int
	Start   int
	End     int
}

// LexResult is the output of Lex.
type LexResult struct {
	Tokens          []Token
	Uncertain       bool
	UncertainReason string
}

// Lex tokenizes Elixir source text, stripping # line comments, respecting strings,
// heredocs, #{...} interpolations, sigils, charlists, codepoints, and atoms.
func Lex(src []byte) LexResult {
	var res LexResult
	if len(src) > MaxFileSize {
		res.Uncertain = true
		res.UncertainReason = "file_too_large"
		return res
	}
	if bytes.IndexByte(src, 0) >= 0 {
		res.Uncertain = true
		res.UncertainReason = "binary_content"
		return res
	}
	if !utf8.Valid(src) {
		res.Uncertain = true
		res.UncertainReason = "invalid_utf8"
		return res
	}

	i := 0
	if bytes.HasPrefix(src, []byte{0xEF, 0xBB, 0xBF}) {
		i = 3
	}
	line := 1
	n := len(src)
	var stack []byte
	setUncertain := func(reason string) {
		if !res.Uncertain {
			res.Uncertain = true
			res.UncertainReason = reason
		}
	}

	for i < n {
		c := src[i]
		// Horizontal whitespace.
		if c == ' ' || c == '\t' || c == '\r' {
			i++
			continue
		}
		// Line continuation `\` followed by newline.
		if c == '\\' && (i+1 < n && src[i+1] == '\n' || i+2 < n && src[i+1] == '\r' && src[i+2] == '\n') {
			if src[i+1] == '\r' {
				i += 3
			} else {
				i += 2
			}
			line++
			continue
		}
		if c == '\n' {
			res.Tokens = append(res.Tokens, Token{Kind: Newline, Text: "\n", Line: line, Start: i, End: i + 1})
			line++
			i++
			continue
		}

		// # line comment.
		if c == '#' {
			i++
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		// Character codepoint literal: ?x, ?\n, ?", ?(, ?#
		if c == '?' && i+1 < n {
			start := i
			startLine := line
			i++
			if src[i] == '\\' && i+1 < n {
				if src[i+1] == '\n' {
					line++
				}
				i += 2
				// Skip hex/unicode escape digits if present (?\x41, ?\u{...}).
				if i-1 < n && (src[i-1] == 'x' || src[i-1] == 'u') {
					if i < n && src[i] == '{' {
						for i < n && src[i] != '}' && src[i] != '\n' {
							i++
						}
						if i < n && src[i] == '}' {
							i++
						}
					} else {
						for k := 0; k < 4 && i < n && isHex(src[i]); k++ {
							i++
						}
					}
				}
			} else {
				_, size := utf8.DecodeRune(src[i:])
				if src[i] == '\n' {
					line++
				}
				i += size
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:  Char,
				Text:  string(src[start:i]),
				Line:  startLine,
				Start: start,
				End:   i,
			})
			continue
		}

		// Sigil: ~r/foo/i, ~s(hello #{x}), ~S"""heredoc""", ~MY_SIGIL(...)
		if c == '~' && i+1 < n && isASCIIAlpha(src[i+1]) {
			start := i
			startLine := line
			dec, next, newLine, ok, reason := lexSigil(src, i, line)
			if !ok {
				setUncertain(reason)
				return res
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:    String,
				Text:    string(src[start:next]),
				Decoded: dec,
				Line:    startLine,
				Start:   start,
				End:     next,
			})
			i = next
			line = newLine
			continue
		}

		// Heredocs """...""" and '''...'''
		if (c == '"' && i+2 < n && src[i+1] == '"' && src[i+2] == '"') ||
			(c == '\'' && i+2 < n && src[i+1] == '\'' && src[i+2] == '\'') {
			start := i
			startLine := line
			dec, next, newLine, ok := lexHeredoc(src, i, c, line, true)
			if !ok {
				setUncertain("unterminated_heredoc")
				return res
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:    String,
				Text:    string(src[start:next]),
				Decoded: dec,
				Line:    startLine,
				Start:   start,
				End:     next,
			})
			i = next
			line = newLine
			continue
		}

		// Normal string "..." or charlist '...'
		if c == '"' || c == '\'' {
			start := i
			startLine := line
			dec, next, newLine, ok := lexDelimited(src, i, c, c, line, true)
			if !ok {
				setUncertain("unterminated_string")
				return res
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:    String,
				Text:    string(src[start:next]),
				Decoded: dec,
				Line:    startLine,
				Start:   start,
				End:     next,
			})
			i = next
			line = newLine
			continue
		}

		// Module attribute: @attr
		if c == '@' && i+1 < n && isLowerStart(src[i+1]) {
			start := i
			i += 2
			for i < n && isIdentCont(src[i]) {
				i++
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:    Attr,
				Text:    string(src[start:i]),
				Decoded: string(src[start+1 : i]),
				Line:    line,
				Start:   start,
				End:     i,
			})
			continue
		}

		// Atom: :foo, :"foo", :'foo', :Elixir.Foo (not :: typespec and not keyword colon after word)
		if c == ':' {
			if i+1 < n && src[i+1] == ':' {
				res.Tokens = append(res.Tokens, Token{Kind: Punct, Text: "::", Line: line, Start: i, End: i + 2})
				i += 2
				continue
			}
			if i+1 < n && (src[i+1] == '"' || src[i+1] == '\'') {
				start := i
				startLine := line
				q := src[i+1]
				dec, next, newLine, ok := lexDelimited(src, i+1, q, q, line, true)
				if !ok {
					setUncertain("unterminated_string")
					return res
				}
				res.Tokens = append(res.Tokens, Token{
					Kind:    Atom,
					Text:    string(src[start:next]),
					Decoded: dec,
					Line:    startLine,
					Start:   start,
					End:     next,
				})
				i = next
				line = newLine
				continue
			}
			if i+1 < n && isAtomStart(src[i+1]) {
				start := i
				i += 2
				for i < n && (isIdentCont(src[i]) || src[i] == '@' || src[i] == '.') {
					// Only allow `.` inside an unquoted `:Elixir.Foo.Bar` module atom before capitalized segments,
					// stopping before method calls like `:Elixir.Foo.bar()` or `:erlang.node()`.
					if src[i] == '.' && (i+1 >= n || src[i+1] < 'A' || src[i+1] > 'Z') {
						break
					}
					i++
				}
				if i < n && (src[i] == '?' || src[i] == '!') {
					i++
				}
				res.Tokens = append(res.Tokens, Token{
					Kind:    Atom,
					Text:    string(src[start:i]),
					Decoded: string(src[start+1 : i]),
					Line:    line,
					Start:   start,
					End:     i,
				})
				continue
			}
			res.Tokens = append(res.Tokens, Token{Kind: Punct, Text: ":", Line: line, Start: i, End: i + 1})
			i++
			continue
		}

		// Capitalized module alias: Foo, MyApp, HTTP2
		if c >= 'A' && c <= 'Z' {
			start := i
			i++
			for i < n && isIdentCont(src[i]) {
				i++
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:  Alias,
				Text:  string(src[start:i]),
				Line:  line,
				Start: start,
				End:   i,
			})
			continue
		}

		// Lowercase identifier or keyword (optional trailing ? or !).
		if isLowerStart(c) {
			start := i
			i++
			for i < n && isIdentCont(src[i]) {
				i++
			}
			if i < n && (src[i] == '?' || src[i] == '!') {
				i++
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:  Word,
				Text:  string(src[start:i]),
				Line:  line,
				Start: start,
				End:   i,
			})
			continue
		}

		// Numeric literal.
		if c >= '0' && c <= '9' {
			start := i
			i++
			for i < n {
				b := src[i]
				if isIdentCont(b) || (b == '.' && i+1 < n && src[i+1] >= '0' && src[i+1] <= '9') {
					if (b == 'e' || b == 'E') && i+1 < n && (src[i+1] == '+' || src[i+1] == '-') {
						i += 2
						continue
					}
					i++
					continue
				}
				break
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:  Number,
				Text:  string(src[start:i]),
				Line:  line,
				Start: start,
				End:   i,
			})
			continue
		}

		// Multi-char punctuation: ->, |>, ..
		if c == '-' && i+1 < n && src[i+1] == '>' {
			res.Tokens = append(res.Tokens, Token{Kind: Punct, Text: "->", Line: line, Start: i, End: i + 2})
			i += 2
			continue
		}
		if c == '|' && i+1 < n && src[i+1] == '>' {
			res.Tokens = append(res.Tokens, Token{Kind: Punct, Text: "|>", Line: line, Start: i, End: i + 2})
			i += 2
			continue
		}

		// Track bracket balance.
		switch c {
		case '(', '[', '{':
			if len(stack) >= maxNesting {
				setUncertain("deep_nesting")
				return res
			}
			stack = append(stack, c)
		case ')', ']', '}':
			if len(stack) == 0 || !matchesBracket(stack[len(stack)-1], c) {
				setUncertain("unbalanced_brackets")
			} else {
				stack = stack[:len(stack)-1]
			}
		}

		res.Tokens = append(res.Tokens, Token{
			Kind:  Punct,
			Text:  string(src[i : i+1]),
			Line:  line,
			Start: i,
			End:   i + 1,
		})
		i++
	}

	if len(stack) > 0 {
		setUncertain("unbalanced_brackets")
	}
	return res
}

func matchesBracket(open, close byte) bool {
	return (open == '(' && close == ')') || (open == '[' && close == ']') || (open == '{' && close == '}')
}

func isASCIIAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
func isLowerStart(c byte) bool { return (c >= 'a' && c <= 'z') || c == '_' }
func isAtomStart(c byte) bool  { return isASCIIAlpha(c) || c == '_' }
func isIdentCont(c byte) bool  { return isASCIIAlpha(c) || (c >= '0' && c <= '9') || c == '_' }
func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// lexSigil parses ~r/.../, ~s(...), ~S"""...""", ~W(...)a, ~MY_SIGIL[...].
func lexSigil(src []byte, pos, line int) (string, int, int, bool, string) {
	n := len(src)
	i := pos + 1
	interp := src[i] >= 'a' && src[i] <= 'z'
	if src[i] >= 'A' && src[i] <= 'Z' {
		i++
		for i < n && ((src[i] >= 'A' && src[i] <= 'Z') || (src[i] >= '0' && src[i] <= '9')) {
			i++
		}
	} else {
		i++
	}
	if i >= n {
		return "", n, line, false, "unterminated_sigil"
	}
	open := src[i]
	// Heredoc sigil ~s""" or ~S'''.
	if (open == '"' || open == '\'') && i+2 < n && src[i+1] == open && src[i+2] == open {
		dec, next, newLine, ok := lexHeredoc(src, i, open, line, interp)
		if !ok {
			return "", next, newLine, false, "unterminated_sigil"
		}
		for next < n && isIdentCont(src[next]) {
			next++
		}
		return dec, next, newLine, true, ""
	}
	var closeCh byte
	switch open {
	case '(':
		closeCh = ')'
	case '[':
		closeCh = ']'
	case '{':
		closeCh = '}'
	case '<':
		closeCh = '>'
	case '/', '|', '"', '\'':
		closeCh = open
	default:
		// Not a recognized sigil delimiter; treat ~ as punctuation fallback? No, fail closed on invalid sigil.
		return "", i, line, false, "unterminated_sigil"
	}
	dec, next, newLine, ok := lexDelimited(src, i, open, closeCh, line, interp)
	if !ok {
		return "", next, newLine, false, "unterminated_sigil"
	}
	// Consume trailing sigil modifiers (e.g. ~r/abc/iu, ~w(a b)a).
	for next < n && isIdentCont(src[next]) {
		next++
	}
	return dec, next, newLine, true, ""
}

// lexHeredoc scans """...""" or ”'...”' starting at src[pos] == q.
func lexHeredoc(src []byte, pos int, q byte, line int, interp bool) (string, int, int, bool) {
	n := len(src)
	i := pos + 3
	var sb strings.Builder
	for i < n {
		c := src[i]
		if c == q && i+2 < n && src[i+1] == q && src[i+2] == q {
			return sb.String(), i + 3, line, true
		}
		if c == '\\' && i+1 < n {
			if src[i+1] == '\n' {
				line++
			}
			if interp {
				sb.WriteByte(unescapeByte(src[i+1]))
			} else {
				sb.WriteByte('\\')
				sb.WriteByte(src[i+1])
			}
			i += 2
			continue
		}
		if interp && c == '#' && i+1 < n && src[i+1] == '{' {
			next, newLine, ok := skipInterpolation(src, i+2, line)
			if !ok {
				return "", next, newLine, false
			}
			sb.Write(src[i:next])
			i = next
			line = newLine
			continue
		}
		if c == '\n' {
			line++
		}
		sb.WriteByte(c)
		i++
	}
	return "", n, line, false
}

// lexDelimited scans a string, charlist, or sigil starting at src[pos] == open, ending at closeCh.
func lexDelimited(src []byte, pos int, open, closeCh byte, line int, interp bool) (string, int, int, bool) {
	n := len(src)
	i := pos + 1
	var sb strings.Builder
	for i < n {
		c := src[i]
		if c == closeCh {
			return sb.String(), i + 1, line, true
		}
		if c == '\\' && i+1 < n {
			if src[i+1] == '\n' {
				line++
			}
			if interp {
				sb.WriteByte(unescapeByte(src[i+1]))
			} else {
				// In uppercase sigils, only escaped closing delimiter unescapes.
				if src[i+1] == closeCh {
					sb.WriteByte(closeCh)
				} else {
					sb.WriteByte('\\')
					sb.WriteByte(src[i+1])
				}
			}
			i += 2
			continue
		}
		if interp && c == '#' && i+1 < n && src[i+1] == '{' {
			next, newLine, ok := skipInterpolation(src, i+2, line)
			if !ok {
				return "", next, newLine, false
			}
			sb.Write(src[i:next])
			i = next
			line = newLine
			continue
		}
		if c == '\n' {
			line++
		}
		sb.WriteByte(c)
		i++
	}
	return "", n, line, false
}

// skipInterpolation skips past a `#{...}` interpolation body (starting right after `#{`), tracking nested braces/strings/comments.
func skipInterpolation(src []byte, pos, line int) (int, int, bool) {
	n := len(src)
	i := pos
	depth := 1
	for i < n && depth > 0 {
		c := src[i]
		switch c {
		case '\n':
			line++
			i++
		case '#':
			for i < n && src[i] != '\n' {
				i++
			}
		case '{':
			depth++
			if depth > maxNesting {
				return n, line, false
			}
			i++
		case '}':
			depth--
			i++
		case '~':
			if i+1 < n && isASCIIAlpha(src[i+1]) {
				_, next, newLine, ok, _ := lexSigil(src, i, line)
				if !ok {
					return next, newLine, false
				}
				i, line = next, newLine
				continue
			}
			i++
		case '"', '\'':
			if i+2 < n && src[i+1] == c && src[i+2] == c {
				_, next, newLine, ok := lexHeredoc(src, i, c, line, true)
				if !ok {
					return next, newLine, false
				}
				i, line = next, newLine
				continue
			}
			_, next, newLine, ok := lexDelimited(src, i, c, c, line, true)
			if !ok {
				return next, newLine, false
			}
			i, line = next, newLine
		case '?':
			// `?c` is a character literal only where an expression starts; after an identifier character it is the
			// suffix of a predicate name (`user.admin?`), and the byte after it (often the closing `}`) is code.
			if i > pos && isIdentCont(src[i-1]) {
				i++
				continue
			}
			if i+1 < n {
				if src[i+1] == '\\' && i+2 < n {
					i += 3
				} else {
					i += 2
				}
			} else {
				i++
			}
		default:
			i++
		}
	}
	return i, line, depth == 0
}

func unescapeByte(esc byte) byte {
	switch esc {
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 't':
		return '\t'
	case 's':
		return ' '
	default:
		return esc
	}
}

// HasInterpolation reports whether raw Elixir literal token text contains an unescaped `#{...}` interpolation.
// Uppercase raw sigils (~S"...", ~R/...) and escaped `\#{...}` return false.
func HasInterpolation(raw string) bool {
	if len(raw) < 2 {
		return false
	}
	switch raw[0] {
	case '"', '\'':
	case ':':
		if raw[1] != '"' && raw[1] != '\'' {
			return false
		}
	case '~':
		if raw[1] < 'a' || raw[1] > 'z' {
			return false
		}
	default:
		return false
	}
	bodyStart, bodyEnd := literalBodyBounds(raw)
	if bodyStart < 0 || bodyEnd <= bodyStart {
		return false
	}
	body := raw[bodyStart:bodyEnd]
	for i := 0; i < len(body); i++ {
		if body[i] == '\\' && i+1 < len(body) {
			i++
			continue
		}
		if body[i] == '#' && i+1 < len(body) && body[i+1] == '{' {
			return true
		}
	}
	return false
}

func literalBodyBounds(raw string) (int, int) {
	n := len(raw)
	if n < 2 {
		return -1, -1
	}
	start := 0
	if raw[0] == ':' {
		start = 1
	} else if raw[0] == '~' {
		start = 2 // lowercase single-letter sigil ~s...
		for n > start && isIdentCont(raw[n-1]) {
			n--
		}
	}
	if start >= n {
		return -1, -1
	}
	if (raw[start] == '"' || raw[start] == '\'') && start+6 <= n &&
		raw[start+1] == raw[start] && raw[start+2] == raw[start] &&
		raw[n-3] == raw[start] && raw[n-2] == raw[start] && raw[n-1] == raw[start] {
		return start + 3, n - 3
	}
	if start+2 <= n {
		return start + 1, n - 1
	}
	return -1, -1
}
