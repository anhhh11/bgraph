package rustdyn

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Span is a changed Rust function: its base lines (the line of the fn keyword to the line of its closing brace).
type Span struct {
	From, To int
	What     string // e.g. "add", "Cart::total", "math::add"
}

type rsKind uint8

const (
	tkIdent rsKind = iota + 1
	tkPunct
	tkStr
	tkChar
	tkNum
	tkLife
	tkDocComment // ///, //!, /**, /*! — desugars to #[doc = "..."], kept in skeleton (proc-macros read doc comments)
	tkBody       // placeholder for an eligible concrete fn body in the skeleton
)

type rsTok struct {
	kind    rsKind
	line    int
	endLine int
	text    string
}

const maxRustTokens = 4 << 20

// lexRust tokenizes Rust source, preserving doc comments (///, //!, /**, /*! — which desugar to #[doc] attributes read by
// proc-macros such as clap and schemars) while dropping plain comments. It also verifies balanced (), [], {} delimiters and
// returns match[i] = index of the matching closer for every opener.
func lexRust(src []byte) (toks []rsTok, match []int, reason string) {
	n := len(src)
	i := 0
	line := 1
	if n >= 3 && src[0] == 0xEF && src[1] == 0xBB && src[2] == 0xBF {
		i = 3
	}
	// Shebang (cargo scripts): `#!` that does not start an inner attribute `#![`.
	if i+1 < n && src[i] == '#' && src[i+1] == '!' {
		j := i + 2
		for j < n && (src[j] == ' ' || src[j] == '\t') {
			j++
		}
		if j >= n || src[j] != '[' {
			for i < n && src[i] != '\n' {
				i++
			}
		}
	}
	toks = make([]rsTok, 0, n/6+16)
	add := func(k rsKind, start, end, ln, endLn int) {
		toks = append(toks, rsTok{kind: k, line: ln, endLine: endLn, text: string(src[start:end])})
	}
	for i < n {
		if len(toks) > maxRustTokens {
			return nil, nil, "too many tokens"
		}
		c := src[i]
		switch {
		case c == '\n':
			line++
			i++
		case c == ' ' || c == '\t' || c == '\r' || c == 0x0b || c == 0x0c:
			i++
		case c == '/' && i+1 < n && src[i+1] == '/':
			start := i
			ln := line
			for i < n && src[i] != '\n' {
				i++
			}
			// Doc comments: `///` (not `////`) and `//!`.
			seg := src[start:i]
			if (len(seg) >= 3 && seg[2] == '!') || (len(seg) >= 3 && seg[2] == '/' && (len(seg) == 3 || seg[3] != '/')) {
				add(tkDocComment, start, i, ln, ln)
			}
		case c == '/' && i+1 < n && src[i+1] == '*':
			start := i
			ln := line
			depth := 1
			i += 2
			for i < n && depth > 0 {
				switch {
				case src[i] == '/' && i+1 < n && src[i+1] == '*':
					depth++
					i += 2
				case src[i] == '*' && i+1 < n && src[i+1] == '/':
					depth--
					i += 2
				default:
					if src[i] == '\n' {
						line++
					}
					i++
				}
			}
			if depth > 0 {
				return nil, nil, "unterminated block comment"
			}
			seg := src[start:i]
			// Block doc comments: `/*! ... */` or `/** ... */` (excluding `/**/` and `/***...`).
			if len(seg) >= 5 && (seg[2] == '!' || (seg[2] == '*' && seg[3] != '*')) {
				add(tkDocComment, start, i, ln, line)
			}
		case c == '"':
			ln := line
			end, nl, ok := scanCookedStr(src, i)
			if !ok {
				return nil, nil, "unterminated string literal"
			}
			line += nl
			add(tkStr, i, end, ln, line)
			i = end
		case c == '\'':
			end, kind, ok := scanQuoteTok(src, i)
			if !ok {
				return nil, nil, "malformed character literal"
			}
			add(kind, i, end, line, line)
			i = end
		case isRsIdentStart(c):
			if c == 'r' || c == 'b' || c == 'c' {
				k := i
				if c != 'r' {
					k++
				}
				if k < n && src[k] == 'r' && k+1 < n && (src[k+1] == '"' || src[k+1] == '#') {
					h := 0
					m := k + 1
					for m < n && src[m] == '#' {
						h++
						m++
					}
					if m < n && src[m] == '"' {
						ln := line
						end, nl, ok := scanRawStr(src, m, h)
						if !ok {
							return nil, nil, "unterminated raw string literal"
						}
						line += nl
						add(tkStr, i, end, ln, line)
						i = end
						continue
					}
				}
				if k > i && k < n && src[k] == '"' {
					ln := line
					end, nl, ok := scanCookedStr(src, k)
					if !ok {
						return nil, nil, "unterminated string literal"
					}
					line += nl
					add(tkStr, i, end, ln, line)
					i = end
					continue
				}
				if c == 'b' && k < n && src[k] == '\'' {
					end, kind, ok := scanQuoteTok(src, k)
					if !ok || kind != tkChar {
						return nil, nil, "malformed byte literal"
					}
					add(tkChar, i, end, line, line)
					i = end
					continue
				}
				if c == 'r' && i+2 < n && src[i+1] == '#' && isRsIdentStart(src[i+2]) {
					j := i + 2
					for j < n && isRsIdentCont(src[j]) {
						j++
					}
					add(tkIdent, i, j, line, line)
					i = j
					continue
				}
			}
			j := i + 1
			for j < n && isRsIdentCont(src[j]) {
				j++
			}
			add(tkIdent, i, j, line, line)
			i = j
		case c >= '0' && c <= '9':
			j := i + 1
			for j < n {
				switch {
				case isRsIdentCont(src[j]) && src[j] < 0x80:
					j++
					continue
				case src[j] == '.' && j+1 < n && src[j+1] >= '0' && src[j+1] <= '9':
					j++
					continue
				}
				break
			}
			add(tkNum, i, j, line, line)
			i = j
		case c >= 0x80:
			_, sz := utf8.DecodeRune(src[i:])
			if sz < 1 {
				sz = 1
			}
			add(tkPunct, i, i+sz, line, line)
			i += sz
		default:
			add(tkPunct, i, i+1, line, line)
			i++
		}
	}
	match = make([]int, len(toks))
	for idx := range match {
		match[idx] = -1
	}
	type frame struct {
		idx  int
		open byte
	}
	var stack []frame
	for idx, t := range toks {
		if t.kind != tkPunct || len(t.text) != 1 {
			continue
		}
		switch b := t.text[0]; b {
		case '(', '[', '{':
			stack = append(stack, frame{idx, b})
		case ')', ']', '}':
			if len(stack) == 0 {
				return nil, nil, fmt.Sprintf("unmatched %q at line %d", b, t.line)
			}
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			want := byte(')')
			if top.open == '[' {
				want = ']'
			} else if top.open == '{' {
				want = '}'
			}
			if b != want {
				return nil, nil, fmt.Sprintf("mismatched delimiter %q (closed %q) at line %d", b, top.open, t.line)
			}
			match[top.idx] = idx
			match[idx] = top.idx
		}
	}
	if len(stack) > 0 {
		top := stack[len(stack)-1]
		return nil, nil, fmt.Sprintf("unclosed %q at line %d", top.open, toks[top.idx].line)
	}
	return toks, match, ""
}

func isRsIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isRsIdentCont(c byte) bool { return isRsIdentStart(c) || (c >= '0' && c <= '9') }

func scanCookedStr(src []byte, i int) (end, newlines int, ok bool) {
	n := len(src)
	j := i + 1
	for j < n {
		switch src[j] {
		case '\\':
			if j+1 < n && src[j+1] == '\n' {
				newlines++
			}
			j += 2
			continue
		case '"':
			return j + 1, newlines, true
		case '\n':
			newlines++
		}
		j++
	}
	return 0, 0, false
}

func scanRawStr(src []byte, q, h int) (end, newlines int, ok bool) {
	n := len(src)
	j := q + 1
	for j < n {
		if src[j] == '\n' {
			newlines++
		} else if src[j] == '"' {
			k := 0
			for k < h && j+1+k < n && src[j+1+k] == '#' {
				k++
			}
			if k == h {
				return j + 1 + h, newlines, true
			}
		}
		j++
	}
	return 0, 0, false
}

func scanQuoteTok(src []byte, i int) (end int, kind rsKind, ok bool) {
	n := len(src)
	if i+1 >= n {
		return 0, 0, false
	}
	if src[i+1] == '\\' {
		j := i + 3
		for j < n && j < i+16 && src[j] != '\'' && src[j] != '\n' {
			j++
		}
		if j < n && src[j] == '\'' {
			return j + 1, tkChar, true
		}
		return 0, 0, false
	}
	_, sz := utf8.DecodeRune(src[i+1:])
	if sz < 1 {
		sz = 1
	}
	if i+1+sz < n && src[i+1+sz] == '\'' {
		return i + 2 + sz, tkChar, true
	}
	if isRsIdentStart(src[i+1]) {
		j := i + 1
		for j < n && isRsIdentCont(src[j]) {
			j++
		}
		return j, tkLife, true
	}
	return i + 1, tkLife, true
}

// unquoteRsStr decodes a Rust string literal token text into its string value.
func unquoteRsStr(raw string) string {
	k := 0
	for k < len(raw) && (raw[k] == 'b' || raw[k] == 'c') {
		k++
	}
	isRaw := false
	if k < len(raw) && raw[k] == 'r' {
		isRaw = true
		k++
	}
	h := 0
	for k < len(raw) && raw[k] == '#' {
		h++
		k++
	}
	if k >= len(raw) || raw[k] != '"' {
		return ""
	}
	body := raw[k+1:]
	if len(body) < 1+h {
		return ""
	}
	body = body[:len(body)-1-h]
	if isRaw || !strings.ContainsRune(body, '\\') {
		return body
	}
	var b strings.Builder
	for i := 0; i < len(body); i++ {
		c := body[i]
		if c != '\\' || i+1 >= len(body) {
			b.WriteByte(c)
			continue
		}
		i++
		switch body[i] {
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case '0':
			b.WriteByte(0)
		case '\\', '"', '\'':
			b.WriteByte(body[i])
		case 'x':
			if i+2 < len(body) {
				if v, err := strconv.ParseUint(body[i+1:i+3], 16, 8); err == nil {
					b.WriteByte(byte(v))
					i += 2
				}
			}
		case 'u':
			if i+1 < len(body) && body[i+1] == '{' {
				if e := strings.IndexByte(body[i:], '}'); e > 0 {
					if v, err := strconv.ParseUint(strings.ReplaceAll(body[i+2:i+e], "_", ""), 16, 32); err == nil {
						b.WriteRune(rune(v))
					}
					i += e
				}
			}
		case '\n', '\r':
			for i+1 < len(body) && (body[i+1] == ' ' || body[i+1] == '\t' || body[i+1] == '\n' || body[i+1] == '\r') {
				i++
			}
		default:
			b.WriteByte('\\')
			b.WriteByte(body[i])
		}
	}
	return b.String()
}

type skelTok struct {
	kind rsKind
	text string
}

type rsFunc struct {
	what     string
	fromLine int
	toLine   int
	body     []skelTok
}

type parsedRs struct {
	skel   []skelTok
	skelAt []int
	funcs  []rsFunc
}

// safeAttrNames are built-in non-rewriting outer attributes that do not change conditional compilation, proc-macro expansion,
// test discovery, caller location tracking or symbol export. They are STILL kept in the skeleton (so editing any attribute
// refuses), and when unchanged they do not disqualify a concrete fn/mod/impl from body-only narrowing.
var safeAttrNames = map[string]bool{
	"allow":      true,
	"warn":       true,
	"deny":       true,
	"forbid":     true,
	"expect":     true,
	"must_use":   true,
	"deprecated": true,
	"cold":       true,
	"inline":     true,
	"doc":        true,
}

// attrName extracts the simple attribute name of `#[...]` or `#![...]` (inner slice strictly between `[` and `]`).
// Returns ("", false) for paths with `::` (proc-macro / scoped attributes) or non-identifier forms.
func attrName(toks []rsTok) (string, bool) {
	if len(toks) == 0 || toks[0].kind != tkIdent {
		return "", false
	}
	if len(toks) > 1 && toks[1].kind == tkPunct && toks[1].text == ":" {
		return "", false // scoped path such as tokio::test, clippy::all, tracing::instrument
	}
	return toks[0].text, true
}

// attrIsSafe reports whether an outer attribute `#[inner...]` is safe when unchanged.
func attrIsSafe(inner []rsTok) bool {
	// Allow clippy/rustdoc lint paths inside allow/warn/deny/forbid/expect (the outer name is allow/warn/...).
	name, ok := attrName(inner)
	return ok && safeAttrNames[name]
}

// fileRefusal checks whole-file constructs that make coverage-based narrowing unsafe on this file:
// `#![feature(...)]` and proc-macro definitions (`#[proc_macro*]`).
func fileRefusal(toks []rsTok, match []int) string {
	for i := 0; i < len(toks); i++ {
		if toks[i].kind != tkPunct || toks[i].text != "#" {
			continue
		}
		// Inner attribute `#![...]`
		if i+2 < len(toks) && toks[i+1].kind == tkPunct && toks[i+1].text == "!" && toks[i+2].kind == tkPunct && toks[i+2].text == "[" {
			end := match[i+2]
			if name, ok := attrName(toks[i+3 : end]); ok && name == "feature" {
				return fmt.Sprintf("uses #![feature(...)] at line %d", toks[i].line)
			}
			i = end
			continue
		}
		// Outer attribute `#[...]`
		if i+1 < len(toks) && toks[i+1].kind == tkPunct && toks[i+1].text == "[" {
			end := match[i+1]
			if name, ok := attrName(toks[i+2 : end]); ok {
				if name == "proc_macro" || name == "proc_macro_derive" || name == "proc_macro_attribute" {
					return fmt.Sprintf("defines a %s at line %d (proc-macros execute inside rustc, not the test binary)", name, toks[i].line)
				}
			}
			i = end
			continue
		}
	}
	return ""
}

// parseRsSide lexes and splits src into its declaration skeleton and eligible concrete function bodies.
func parseRsSide(src []byte) (*parsedRs, string) {
	toks, match, reason := lexRust(src)
	if reason != "" {
		return nil, "does not lex: " + reason
	}
	if why := fileRefusal(toks, match); why != "" {
		return nil, why
	}
	p := &parsedRs{}
	p.walkItems(toks, match, 0, len(toks), "")
	return p, ""
}

func (p *parsedRs) emit(toks []rsTok, lo, hi int) {
	for i := lo; i < hi; i++ {
		p.skel = append(p.skel, skelTok{toks[i].kind, toks[i].text})
		p.skelAt = append(p.skelAt, toks[i].line)
	}
}

func (p *parsedRs) emitOne(t rsTok) {
	p.skel = append(p.skel, skelTok{t.kind, t.text})
	p.skelAt = append(p.skelAt, t.line)
}

func isPunct(t rsTok, s string) bool { return t.kind == tkPunct && t.text == s }
func isIdent(t rsTok, s string) bool { return t.kind == tkIdent && t.text == s }

// hasUnsafeInnerAttr checks whether a container block's leading inner attributes (`#![...]`) contain anything outside safeAttrNames
// (for example `#![cfg(...)]`).
func hasUnsafeInnerAttr(toks []rsTok, match []int, lo, hi int) bool {
	i := lo
	for i < hi {
		if toks[i].kind == tkDocComment && strings.HasPrefix(toks[i].text, "//!") ||
			toks[i].kind == tkDocComment && strings.HasPrefix(toks[i].text, "/*!") {
			i++
			continue
		}
		if isPunct(toks[i], "#") && i+2 < hi && isPunct(toks[i+1], "!") && isPunct(toks[i+2], "[") {
			end := match[i+2]
			if !attrIsSafe(toks[i+3 : end]) {
				return true
			}
			i = end + 1
			continue
		}
		break
	}
	return false
}

// skipGenerics skips a balanced `< ... >` generic argument/parameter list starting at toks[i] == '<', returning the index
// after `>` and whether it contains any type or const generic parameter (as opposed to lifetime-only `<'a, 'b: 'a>`).
// Balanced (), [] and {} groups inside `<...>` (e.g. const generic expressions `<{ 1 < 2 }>`, `<[u8; 4]>`) are jumped via
// match, `->` and `=>` are not mistaken for closing `>`, and a top-level `;` aborts cleanly with ok=false.
func skipGenerics(toks []rsTok, match []int, i, hi int) (next int, hasTypeOrConst bool, ok bool) {
	if i >= hi || !isPunct(toks[i], "<") {
		return i, false, false
	}
	depth := 0
	for j := i; j < hi; j++ {
		t := toks[j]
		if depth > 0 && (isPunct(t, "(") || isPunct(t, "[") || isPunct(t, "{")) {
			hasTypeOrConst = true
			j = match[j]
			continue
		}
		if depth > 0 && isPunct(t, ";") {
			return i, true, false
		}
		if isPunct(t, "<") {
			depth++
			continue
		}
		if isPunct(t, ">") {
			// Do not close generics on `->` (function pointer / Fn trait return type) or `=>`.
			if j > i && (isPunct(toks[j-1], "-") || isPunct(toks[j-1], "=")) {
				hasTypeOrConst = true
				continue
			}
			depth--
			if depth == 0 {
				return j + 1, hasTypeOrConst, true
			}
			continue
		}
		if depth > 0 {
			// Inside `<...>`, only lifetimes and separators `,`, `:`, `+` are non-monomorphized lifetime params.
			if t.kind != tkLife && !(t.kind == tkPunct && (t.text == "," || t.text == ":" || t.text == "+")) {
				hasTypeOrConst = true
			}
		}
	}
	return i, true, false
}

// safeBody reports whether the tokens strictly inside a function body `{ ... }` are free of crate-global or compile-time items
// that can take effect even when the function is never executed at runtime.
func safeBody(toks []rsTok) bool {
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind == tkIdent {
			switch t.text {
			case "const", "static", "impl", "trait", "mod", "extern", "macro_rules":
				return false
			case "include", "include_str", "include_bytes", "env", "option_env", "compile_error", "global_asm", "naked_asm":
				if i+1 < len(toks) && isPunct(toks[i+1], "!") {
					return false
				}
			}
		}
		if isPunct(t, "#") && i+1 < len(toks) && (isPunct(toks[i+1], "[") || isPunct(toks[i+1], "!")) {
			return false // attribute inside body (#[cfg], #[no_mangle], #[export_name], proc-macro attr...)
		}
	}
	return true
}

// skipItem advances past one item starting at i (after attributes and visibility) to the token immediately following its
// terminating `;` or top-level `{ ... }`. Items that always terminate with `;` (`const`, `static`, `type`, `use`) jump over
// balanced `{...}` expressions/groups (such as `const X: Buf<{ 4 }> = Buf { a: 1 };` or `use std::{fs, io};`) until `;`.
func skipItem(toks []rsTok, match []int, i, hi int) int {
	semiOnly := i < hi && toks[i].kind == tkIdent &&
		(toks[i].text == "const" || toks[i].text == "static" || toks[i].text == "type" || toks[i].text == "use")
	for i < hi {
		t := toks[i]
		if isPunct(t, ";") {
			return i + 1
		}
		if isPunct(t, "{") {
			end := match[i]
			if semiOnly {
				i = end + 1
				continue
			}
			return end + 1
		}
		if isPunct(t, "(") || isPunct(t, "[") {
			i = match[i] + 1
			continue
		}
		if !semiOnly && isPunct(t, "<") {
			if next, _, ok := skipGenerics(toks, match, i, hi); ok {
				i = next
				continue
			}
		}
		i++
	}
	return hi
}

// walkItems walks a list of Rust items in toks[lo:hi], emitting declarations into p.skel and extracting eligible concrete fn
// bodies into p.funcs.
func (p *parsedRs) walkItems(toks []rsTok, match []int, lo, hi int, prefix string) {
	i := lo
	for i < hi {
		// Inner attributes and inner doc comments at the start of a file/mod/impl.
		if toks[i].kind == tkDocComment && (strings.HasPrefix(toks[i].text, "//!") || strings.HasPrefix(toks[i].text, "/*!")) {
			p.emitOne(toks[i])
			i++
			continue
		}
		if isPunct(toks[i], "#") && i+2 < hi && isPunct(toks[i+1], "!") && isPunct(toks[i+2], "[") {
			end := match[i+2]
			p.emit(toks, i, end+1)
			i = end + 1
			continue
		}

		// Collect outer attributes and outer doc comments attached to the upcoming item.
		itemStart := i
		attrsSafe := true
		for i < hi {
			if toks[i].kind == tkDocComment {
				i++
				continue
			}
			if isPunct(toks[i], "#") && i+1 < hi && isPunct(toks[i+1], "[") {
				end := match[i+1]
				if !attrIsSafe(toks[i+2 : end]) {
					attrsSafe = false
				}
				i = end + 1
				continue
			}
			break
		}
		if i >= hi {
			p.emit(toks, itemStart, hi)
			return
		}

		// Optional visibility: `pub` or `pub(...)`.
		visEnd := i
		if isIdent(toks[visEnd], "pub") {
			visEnd++
			if visEnd < hi && isPunct(toks[visEnd], "(") {
				visEnd = match[visEnd] + 1
			}
		}
		if visEnd >= hi {
			p.emit(toks, itemStart, hi)
			return
		}

		// Case 1: inline `mod name { ... }`
		if isIdent(toks[visEnd], "mod") && visEnd+2 < hi && toks[visEnd+1].kind == tkIdent && isPunct(toks[visEnd+2], "{") {
			modName := toks[visEnd+1].text
			brace := visEnd + 2
			end := match[brace]
			if attrsSafe && !hasUnsafeInnerAttr(toks, match, brace+1, end) {
				p.emit(toks, itemStart, brace+1)
				p.walkItems(toks, match, brace+1, end, prefix+modName+"::")
				p.emitOne(toks[end])
			} else {
				p.emit(toks, itemStart, end+1)
			}
			i = end + 1
			continue
		}

		// Case 2: concrete `impl ... { ... }` (no `unsafe impl`, no `const impl`, no type/const generics, no `where`).
		if isIdent(toks[visEnd], "impl") {
			j := visEnd + 1
			implGeneric := false
			if j < hi && isPunct(toks[j], "<") {
				var ok bool
				j, implGeneric, ok = skipGenerics(toks, match, j, hi)
				if !ok {
					implGeneric = true
				}
			}
			// Scan header to `{`, checking for `where`, `const`, or non-lifetime generics on target type.
			brace := -1
			hasWhere := false
			for k := j; k < hi; k++ {
				if isPunct(toks[k], "{") {
					brace = k
					break
				}
				if isPunct(toks[k], ";") {
					break
				}
				if isPunct(toks[k], "(") || isPunct(toks[k], "[") {
					k = match[k]
					continue
				}
				if isIdent(toks[k], "where") {
					hasWhere = true
				}
				if isPunct(toks[k], "<") {
					nk, tg, ok := skipGenerics(toks, match, k, hi)
					if !ok {
						brace = -1
						break
					}
					if tg {
						implGeneric = true
					}
					k = nk - 1
				}
			}
			if brace < 0 {
				next := skipItem(toks, match, visEnd, hi)
				p.emit(toks, itemStart, next)
				i = next
				continue
			}
			end := match[brace]
			if attrsSafe && !implGeneric && !hasWhere && !hasUnsafeInnerAttr(toks, match, brace+1, end) {
				lbl := implLabel(toks[j:brace])
				p.emit(toks, itemStart, brace+1)
				p.walkItems(toks, match, brace+1, end, prefix+lbl+"::")
				p.emitOne(toks[end])
			} else {
				p.emit(toks, itemStart, end+1)
			}
			i = end + 1
			continue
		}

		// Case 3: `[default] [const] [async] [unsafe] [extern ["ABI"]] fn <name>... { ... }`
		j := visEnd
		fnUnsafe := false
		for j < hi {
			switch {
			case isIdent(toks[j], "async"), isIdent(toks[j], "unsafe"):
				j++
				continue
			case isIdent(toks[j], "const"), isIdent(toks[j], "default"):
				fnUnsafe = true
				j++
				continue
			case isIdent(toks[j], "extern"):
				fnUnsafe = true
				j++
				if j < hi && toks[j].kind == tkStr {
					j++
				}
				continue
			}
			break
		}
		if j < hi && isIdent(toks[j], "fn") && j+1 < hi && toks[j+1].kind == tkIdent {
			fnKw := j
			fnName := toks[j+1].text
			k := j + 2
			fnGeneric := false
			if k < hi && isPunct(toks[k], "<") {
				var ok bool
				k, fnGeneric, ok = skipGenerics(toks, match, k, hi)
				if !ok {
					fnGeneric = true
				}
			}
			if k >= hi || !isPunct(toks[k], "(") {
				next := skipItem(toks, match, visEnd, hi)
				p.emit(toks, itemStart, next)
				i = next
				continue
			}
			paramClose := match[k]
			// `fn f(x: impl Trait)` is anonymous generics (monomorphized); keep it in the skeleton.
			for m := k + 1; m < paramClose; m++ {
				if isIdent(toks[m], "impl") {
					fnGeneric = true
					break
				}
			}
			k = paramClose + 1 // past parameter list
			brace := -1
			hasWhere := false
			for m := k; m < hi; m++ {
				if isPunct(toks[m], "{") {
					brace = m
					break
				}
				if isPunct(toks[m], ";") {
					break
				}
				if isPunct(toks[m], "(") || isPunct(toks[m], "[") {
					m = match[m]
					continue
				}
				if isPunct(toks[m], "<") {
					nm, _, ok := skipGenerics(toks, match, m, hi)
					if !ok {
						brace = -1
						break
					}
					m = nm - 1
					continue
				}
				if isIdent(toks[m], "where") {
					hasWhere = true
				}
			}
			if brace < 0 {
				next := skipItem(toks, match, visEnd, hi)
				p.emit(toks, itemStart, next)
				i = next
				continue
			}
			// `-> impl Trait` (including nested forms like `Result<impl Display, E>` or `(impl Copy, i32)`) exposes an opaque
			// return type inferred from the body: changing the body can change callers' types.
			for m := k; m < brace; m++ {
				if isIdent(toks[m], "impl") {
					fnGeneric = true
					break
				}
			}
			end := match[brace]
			bodySlice := toks[brace+1 : end]
			if attrsSafe && !fnUnsafe && !fnGeneric && !hasWhere && safeBody(bodySlice) {
				p.emit(toks, itemStart, brace+1)
				p.skel = append(p.skel, skelTok{kind: tkBody})
				p.skelAt = append(p.skelAt, toks[brace].line)
				p.emitOne(toks[end])
				bt := make([]skelTok, len(bodySlice))
				for bi, t := range bodySlice {
					bt[bi] = skelTok{t.kind, t.text}
				}
				p.funcs = append(p.funcs, rsFunc{
					what:     prefix + fnName,
					fromLine: toks[fnKw].line,
					toLine:   toks[end].endLine,
					body:     bt,
				})
			} else {
				p.emit(toks, itemStart, end+1)
			}
			i = end + 1
			continue
		}

		// Any other item (struct, enum, union, trait, type, const, static, use, extern block, macro_rules!, macro call...):
		// emit verbatim into skeleton.
		next := skipItem(toks, match, visEnd, hi)
		p.emit(toks, itemStart, next)
		i = next
	}
}

// implLabel extracts a concise display name from an `impl` header (e.g. "Cart" from `impl Cart`, or "Display for Cart").
func implLabel(hdr []rsTok) string {
	var parts []string
	for _, t := range hdr {
		if t.kind == tkIdent {
			parts = append(parts, t.text)
		}
	}
	if len(parts) == 0 {
		return "impl"
	}
	return parts[len(parts)-1]
}

func sameSkel(a, b []skelTok) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// BodyGuard checks a changed Rust source file (both base and head versions) and returns the changed concrete functions (base
// spans), whether the change alters the line count of the file below some point (shift) and the first base line from which
// lines move (first). why is non-empty when the change cannot be judged per function: a lex/balance error on either side,
// `#![feature(...)]`, proc-macro definitions, or any change outside eligible concrete function bodies (signatures, generics,
// `const fn`, `extern fn`, `trait` blocks, `#[cfg]`/`#[cfg(test)]`/unknown attributes, doc comments `///`/`//!`, imports,
// `mod` declarations, types, `const`/`static`, macros, or nested items/attributes inside a body).
func BodyGuard(name string, base, head []byte) (spans []Span, shift bool, first int, why string) {
	b, w := parseRsSide(base)
	if w != "" {
		return nil, false, 0, "base " + w
	}
	h, w := parseRsSide(head)
	if w != "" {
		return nil, false, 0, "head " + w
	}
	if !sameSkel(b.skel, h.skel) || len(b.funcs) != len(h.funcs) {
		line := 0
		for i := 0; i < len(b.skel) && i < len(h.skel); i++ {
			if b.skel[i] != h.skel[i] {
				line = b.skelAt[i]
				break
			}
		}
		if line == 0 && len(b.skelAt) > 0 {
			line = b.skelAt[min(len(b.skelAt), len(h.skelAt))-1]
		}
		return nil, false, 0, fmt.Sprintf("a change outside eligible concrete function bodies near base line %d (declaration, signature, generic, const fn, attribute, doc comment, macro or #[cfg(test)] block)", line)
	}
	for i, fb := range b.funcs {
		fh := h.funcs[i]
		if fb.what != fh.what {
			return nil, false, 0, fmt.Sprintf("function %s at base line %d does not pair with %s", fb.what, fb.fromLine, fh.what)
		}
		if sameSkel(fb.body, fh.body) {
			continue
		}
		spans = append(spans, Span{From: fb.fromLine, To: fb.toLine, What: fb.what})
	}
	bl := strings.Split(string(base), "\n")
	hl := strings.Split(string(head), "\n")
	hunks, exact := diffHunks(bl, hl)
	for _, hk := range hunks {
		if hk.b1-hk.b0 != hk.h1-hk.h0 || !exact {
			return spans, true, hk.b0 + 1, ""
		}
	}
	return spans, false, 0, ""
}

// SpawnCalls scans Rust source for process-spawning API calls (Command::new, aliased `Command as Alias`::new,
// Command::cargo_bin, assert_cmd `cargo_bin!` / `::cargo_bin`, CARGO_BIN_EXE_, duct::cmd, libc::exec*/fork/posix_spawn/system)
// and returns a map of 1-based line → description. Because libstd is precompiled without LLVM coverage counters, RecordOf uses
// this against each test's executed lines to mark subprocess-spawning tests incomplete.
func SpawnCalls(src []byte) (map[int]string, bool) {
	toks, _, reason := lexRust(src)
	if reason != "" {
		return nil, false
	}
	cmdAliases := map[string]bool{"Command": true}
	for i := 0; i+2 < len(toks); i++ {
		if isIdent(toks[i], "Command") && isIdent(toks[i+1], "as") && toks[i+2].kind == tkIdent {
			cmdAliases[toks[i+2].text] = true
		}
	}
	out := map[int]string{}
	add := func(line int, what string) {
		if _, exists := out[line]; !exists {
			out[line] = what
		}
	}
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind == tkStr && strings.Contains(unquoteRsStr(t.text), "CARGO_BIN_EXE_") {
			add(t.line, "CARGO_BIN_EXE_")
			continue
		}
		if t.kind != tkIdent {
			continue
		}
		// `Command::new`, `Command::cargo_bin` (including aliases via `use ...::Command as Cmd;`)
		if cmdAliases[t.text] && i+3 < len(toks) && isPunct(toks[i+1], ":") && isPunct(toks[i+2], ":") && toks[i+3].kind == tkIdent {
			method := toks[i+3].text
			if method == "new" || method == "cargo_bin" {
				add(t.line, t.text+"::"+method)
				add(toks[i+3].line, t.text+"::"+method)
			}
		}
		// `assert_cmd` 2.x `cargo_bin!("...")` or `::cargo_bin("...")` without `Command::`
		if t.text == "cargo_bin" {
			if i+1 < len(toks) && isPunct(toks[i+1], "!") {
				add(t.line, "cargo_bin!")
			} else if i >= 2 && isPunct(toks[i-1], ":") && isPunct(toks[i-2], ":") {
				add(t.line, "::cargo_bin")
			}
		}
		// `duct::cmd`
		if t.text == "duct" && i+3 < len(toks) && isPunct(toks[i+1], ":") && isPunct(toks[i+2], ":") && isIdent(toks[i+3], "cmd") {
			add(t.line, "duct::cmd")
			add(toks[i+3].line, "duct::cmd")
		}
		// `libc::exec*`, `libc::fork`, `libc::posix_spawn*`, `libc::system`
		if t.text == "libc" && i+3 < len(toks) && isPunct(toks[i+1], ":") && isPunct(toks[i+2], ":") && toks[i+3].kind == tkIdent {
			fn := toks[i+3].text
			if fn == "fork" || fn == "vfork" || fn == "system" || strings.HasPrefix(fn, "exec") || strings.HasPrefix(fn, "posix_spawn") {
				add(t.line, "libc::"+fn)
				add(toks[i+3].line, "libc::"+fn)
			}
		}
	}
	return out, true
}
