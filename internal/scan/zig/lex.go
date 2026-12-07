// Package zig lexes and scans Zig source files (.zig) and ZON manifests (build.zig.zon)
// to extract @import, @embedFile, @cImport/@cInclude references and test declarations.
package zig

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf8"
)

// MaxFileSize caps lexical scanning (matching other bgraph scanners); larger files return Uncertain.
const MaxFileSize = 10 << 20

const maxNesting = 512

// TokenKind classifies a Zig lexical token.
type TokenKind uint8

const (
	Word    TokenKind = iota // identifier or keyword (including @"quoted")
	Builtin                  // @ident builtin (e.g. @import, @embedFile)
	String                   // "...", c"...", or \\ multiline string literal
	Char                     // '...' character literal
	Number                   // numeric literal
	Punct                    // punctuation / operator
)

// Token is one lexed Zig token.
type Token struct {
	Kind    TokenKind
	Text    string // raw token text (for Punct/Word/Builtin/Number)
	Decoded string // decoded value for String or @"quoted" Word
	Line    int
	Start   int
	End     int
	Quoted  bool // true for @"..." quoted identifiers
}

// LexResult is the output of Lex.
type LexResult struct {
	Tokens          []Token
	Uncertain       bool
	UncertainReason string
}

// Lex tokenizes Zig/ZON source text, stripping // line comments and tracking bracket balance.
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
	var stack []byte
	setUncertain := func(reason string) {
		if !res.Uncertain {
			res.Uncertain = true
			res.UncertainReason = reason
		}
	}

	n := len(src)
	for i < n {
		c := src[i]
		// Whitespace.
		if c == ' ' || c == '\t' || c == '\r' {
			i++
			continue
		}
		if c == '\n' {
			line++
			i++
			continue
		}

		// Line comments: //, ///, //! (Zig has no block comments).
		if c == '/' && i+1 < n && src[i+1] == '/' {
			i += 2
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		// Multiline string literal: \\ ... (contiguous lines starting with \\).
		if c == '\\' && i+1 < n && src[i+1] == '\\' {
			start := i
			startLine := line
			var sb strings.Builder
			first := true
			for {
				if !first {
					sb.WriteByte('\n')
				}
				first = false
				i += 2
				lineStart := i
				for i < n && src[i] != '\n' {
					i++
				}
				seg := src[lineStart:i]
				if len(seg) > 0 && seg[len(seg)-1] == '\r' {
					seg = seg[:len(seg)-1]
				}
				sb.Write(seg)
				if i >= n {
					break
				}
				// Peek past newline + horizontal whitespace for a continuation \\ line.
				j := i + 1
				for j < n && (src[j] == ' ' || src[j] == '\t' || src[j] == '\r') {
					j++
				}
				if j+1 < n && src[j] == '\\' && src[j+1] == '\\' {
					line++
					i = j
					continue
				}
				break
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:    String,
				Text:    string(src[start:i]),
				Decoded: sb.String(),
				Line:    startLine,
				Start:   start,
				End:     i,
			})
			continue
		}

		// C-string literal c"..." (or legacy c\\ multiline).
		if c == 'c' && i+1 < n && src[i+1] == '"' {
			start := i
			startLine := line
			dec, next, ok := lexQuotedString(src, i+1)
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
			continue
		}

		// Normal string literal "...".
		if c == '"' {
			start := i
			startLine := line
			dec, next, ok := lexQuotedString(src, i)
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
			continue
		}

		// Character literal '...'.
		if c == '\'' {
			start := i
			startLine := line
			dec, next, ok := lexCharLiteral(src, i)
			if !ok {
				setUncertain("unterminated_char")
				return res
			}
			res.Tokens = append(res.Tokens, Token{
				Kind:    Char,
				Text:    string(src[start:next]),
				Decoded: dec,
				Line:    startLine,
				Start:   start,
				End:     next,
			})
			i = next
			continue
		}

		// Quoted identifier @"..." or builtin @ident.
		if c == '@' {
			start := i
			startLine := line
			if i+1 < n && src[i+1] == '"' {
				dec, next, ok := lexQuotedString(src, i+1)
				if !ok {
					setUncertain("unterminated_string")
					return res
				}
				res.Tokens = append(res.Tokens, Token{
					Kind:    Word,
					Text:    dec,
					Decoded: dec,
					Line:    startLine,
					Start:   start,
					End:     next,
					Quoted:  true,
				})
				i = next
				continue
			}
			if i+1 < n && isIdentStart(src[i+1]) {
				j := i + 2
				for j < n && isIdentCont(src[j]) {
					j++
				}
				res.Tokens = append(res.Tokens, Token{
					Kind:  Builtin,
					Text:  string(src[start:j]),
					Line:  startLine,
					Start: start,
					End:   j,
				})
				i = j
				continue
			}
			res.Tokens = append(res.Tokens, Token{Kind: Punct, Text: "@", Line: line, Start: i, End: i + 1})
			i++
			continue
		}

		// Identifier / keyword.
		if isIdentStart(c) {
			start := i
			i++
			for i < n && isIdentCont(src[i]) {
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
				if isIdentCont(b) || (b == '.' && i+1 < n && src[i+1] != '.') {
					// Handle exponent sign in 1e-3 / 0x1p+2.
					if (b == 'e' || b == 'E' || b == 'p' || b == 'P') && i+1 < n && (src[i+1] == '+' || src[i+1] == '-') {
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

func isIdentStart(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
}

func isIdentCont(c byte) bool {
	return isIdentStart(c) || (c >= '0' && c <= '9')
}

// lexQuotedString parses a double-quoted Zig string starting at src[pos] == '"'.
func lexQuotedString(src []byte, pos int) (string, int, bool) {
	n := len(src)
	i := pos + 1
	var sb strings.Builder
	for i < n {
		c := src[i]
		if c == '"' {
			return sb.String(), i + 1, true
		}
		if c == '\n' {
			return "", i, false
		}
		if c == '\\' {
			if i+1 >= n {
				return "", n, false
			}
			esc := src[i+1]
			switch esc {
			case 'n':
				sb.WriteByte('\n')
				i += 2
			case 'r':
				sb.WriteByte('\r')
				i += 2
			case 't':
				sb.WriteByte('\t')
				i += 2
			case '\\':
				sb.WriteByte('\\')
				i += 2
			case '"':
				sb.WriteByte('"')
				i += 2
			case '\'':
				sb.WriteByte('\'')
				i += 2
			case 'x':
				if i+4 <= n {
					if v, err := strconv.ParseUint(string(src[i+2:i+4]), 16, 8); err == nil {
						sb.WriteByte(byte(v))
						i += 4
						continue
					}
				}
				sb.WriteByte(esc)
				i += 2
			case 'u':
				if i+2 < n && src[i+2] == '{' {
					end := bytes.IndexByte(src[i+3:], '}')
					if end > 0 && end <= 8 {
						if v, err := strconv.ParseUint(string(src[i+3:i+3+end]), 16, 32); err == nil && utf8.ValidRune(rune(v)) {
							sb.WriteRune(rune(v))
							i = i + 3 + end + 1
							continue
						}
					}
				}
				sb.WriteByte(esc)
				i += 2
			case '\n':
				return "", i + 1, false
			default:
				sb.WriteByte(esc)
				i += 2
			}
			continue
		}
		sb.WriteByte(c)
		i++
	}
	return "", n, false
}

// lexCharLiteral parses a Zig character literal starting at src[pos] == '\”.
func lexCharLiteral(src []byte, pos int) (string, int, bool) {
	n := len(src)
	i := pos + 1
	var sb strings.Builder
	for i < n {
		c := src[i]
		if c == '\'' {
			if i == pos+1 {
				return "", i + 1, false // empty ''
			}
			return sb.String(), i + 1, true
		}
		if c == '\n' {
			return "", i, false
		}
		if c == '\\' {
			if i+1 >= n || src[i+1] == '\n' {
				return "", i + 1, false
			}
			sb.WriteByte(src[i])
			sb.WriteByte(src[i+1])
			i += 2
			continue
		}
		sb.WriteByte(c)
		i++
	}
	return "", n, false
}
