package dartdyn

// Fail-closed Dart function/method body guard (docs/dynamic-layer.md §14.2).
//
// A change to a Dart library file can be judged at function/method-body granularity only when every edit lies strictly inside
// the `{ ... }` body (lines strictly between the opening `{` line and closing `}` line) of an outermost named top-level
// function or class/mixin/extension/enum method (non-const, non-external, non-@pragma). Everything outside those bodies —
// directives, imports/exports, annotations, const/final/var declarations, fields, class/mixin/extension/enum headers,
// signatures, default parameter values, initializer lists, expression-bodied `=>` members, one-line `{ ... }` bodies, and the
// opening `{` and closing `}` lines themselves — forms the skeleton, which must be token-identical at base and head.
// Generated files (*.g.dart, *.freezed.dart, ...), part/part-of files, augmentations, and files the lexer marks uncertain are
// always refused.

import (
	"bytes"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/eco/dart"
	dartscan "github.com/qxbao/bgraph/internal/scan/dart"
)

// Span is a changed function or method in the base file: lines From (declaration start) to To (closing brace).
type Span struct {
	From, To int
	What     string
}

type bodySpan struct {
	id        string
	what      string
	startLine int // first line of declaration (signature start)
	openLine  int // line of opening '{'
	endLine   int // line of closing '}'
	openIdx   int // token index of '{' in seg0
	endIdx    int // token index of '}' in seg0
	startByte int // byte offset of '{'
	endByte   int // byte offset of '}'
	hasPragma bool
}

type dartFile struct {
	src     []byte
	seg0    []dartscan.Token
	interps [][]dartscan.Token // lx.Segments[1:]
	bodies  []*bodySpan
	inBody  []bool // len == len(seg0): true for tokens strictly inside a judgeable body (openLine < Line < endLine)
}

// BodyGuard returns why == "" when every change from base to head of Dart file p lies strictly inside judgeable function or
// method bodies (or only touches comments/whitespace); otherwise why starts with p.
// members lists the changed functions/methods (base line spans), once each. shift and first report whether any line number
// may move and the 1-based base line of the first unbalanced (or approximate) diff hunk.
func BodyGuard(p string, base, head []byte) (members []Span, shift bool, first int, why string) {
	if dart.IsGeneratedName(p) {
		return nil, false, 0, p + ": generated Dart file"
	}
	if bytes.Equal(base, head) {
		return nil, false, 0, ""
	}
	if !slices.Equal(semanticComments(base), semanticComments(head)) {
		return nil, false, 0, p + ": a comment that carries semantics changed (// @dart= language version or coverage:ignore marker)"
	}
	fb, w := parseDart(base)
	if w != "" {
		return nil, false, 0, p + ": base: " + w
	}
	fh, w := parseDart(head)
	if w != "" {
		return nil, false, 0, p + ": head: " + w
	}
	if !equalSkeleton(fb, fh) {
		return nil, false, 0, p + ": code outside function/method bodies changed (declaration, signature, const, field, annotation, directive or brace line)"
	}
	if len(fb.bodies) != len(fh.bodies) {
		return nil, false, 0, fmt.Sprintf("%s: %d function/method bodies at base, %d at head", p, len(fb.bodies), len(fh.bodies))
	}
	for i, b := range fb.bodies {
		h := fh.bodies[i]
		if b.id != h.id {
			return nil, false, 0, fmt.Sprintf("%s:%d: declaration %s became %s", p, b.startLine, b.id, h.id)
		}
		if equalBody(fb, b, fh, h) {
			continue
		}
		if b.hasPragma || h.hasPragma {
			return nil, false, 0, fmt.Sprintf("%s:%d: changed %s carries @pragma annotation", p, b.startLine, b.what)
		}
		members = append(members, Span{From: b.startLine, To: b.endLine, What: b.what})
	}
	shift, first = lineShift(base, head)
	return members, shift, first, ""
}

// semanticCommentRE matches comments the lexer drops but that change what runs or what coverage reports: the `// @dart=`
// language-version override (it changes the language rules of the whole library) and the coverage:ignore markers of
// package:coverage (they remove lines from the report a record is made from). Matching anywhere in the text, strings
// included, can only refuse more.
var semanticCommentRE = regexp.MustCompile(`@dart\s*=\s*\S*|coverage:ignore-[A-Za-z-]+`)

// semanticComments lists the semantics-carrying markers of src in order, without whitespace.
func semanticComments(src []byte) []string {
	var out []string
	for _, m := range semanticCommentRE.FindAll(src, -1) {
		out = append(out, strings.Join(strings.Fields(string(m)), ""))
	}
	return out
}

// lineShift reports whether the change moves any unchanged line of the file to another line number, and the first base line
// (1-based) from which lines may have moved (comment and blank-line hunks included). An approximate diff (edit distance > 1000)
// is treated conservatively as a shift from its first line.
func lineShift(base, head []byte) (bool, int) {
	hunks, exact := diffHunks(strings.Split(string(base), "\n"), strings.Split(string(head), "\n"))
	for _, h := range hunks {
		if h.b1-h.b0 != h.h1-h.h0 || !exact {
			return true, h.b0 + 1
		}
	}
	return false, 0
}

func parseDart(src []byte) (*dartFile, string) {
	lx := dartscan.Lex(src)
	if lx.Problem != "" {
		return nil, "the lexer cannot read the file with certainty (" + lx.Problem + ")"
	}
	if len(lx.Segments) == 0 {
		return &dartFile{src: src}, ""
	}
	ts := lx.Segments[0]
	// Verify bracket/brace balance across the entire top-level token stream.
	var stack []byte
	for _, t := range ts {
		if t.Kind != dartscan.Punct || len(t.Text) != 1 {
			continue
		}
		switch c := t.Text[0]; c {
		case '(', '[', '{':
			stack = append(stack, c)
		case ')', ']', '}':
			if len(stack) == 0 {
				return nil, fmt.Sprintf("line %d: unbalanced %q", t.Line, c)
			}
			want := byte('(')
			if c == ']' {
				want = '['
			} else if c == '}' {
				want = '{'
			}
			if stack[len(stack)-1] != want {
				return nil, fmt.Sprintf("line %d: mismatched %q", t.Line, c)
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) != 0 {
		return nil, "unclosed bracket or brace"
	}

	df := &dartFile{
		src:     src,
		seg0:    ts,
		interps: lx.Segments[1:],
		inBody:  make([]bool, len(ts)),
	}
	if why := df.scanContainer("", ts, 0, len(ts), false); why != "" {
		return nil, why
	}
	for _, b := range df.bodies {
		for k := b.openIdx + 1; k < b.endIdx; k++ {
			t := ts[k]
			endLine := t.Line
			if t.Kind == dartscan.String {
				_, lines := rawStringLiteral(src, t.Start)
				endLine += lines
			}
			if t.Line > b.openLine && endLine < b.endLine {
				df.inBody[k] = true
			}
		}
	}
	return df, ""
}

// scanContainer parses declarations in ts[start:end]. When scope == "", it parses top-level declarations; otherwise it parses
// members inside a top-level class/mixin/extension/enum body.
func (df *dartFile) scanContainer(scope string, ts []dartscan.Token, start, end int, isEnum bool) string {
	i := start
	if isEnum {
		// In an enum body, everything up to the first top-level ';' is enum constants (skeleton).
		foundSemi := false
		for i < end {
			if isPunct(ts[i], "{") || isPunct(ts[i], "(") || isPunct(ts[i], "[") {
				i = matchBracket(ts, i, end) + 1
				continue
			}
			if isPunct(ts[i], ";") {
				i++
				foundSemi = true
				break
			}
			i++
		}
		if !foundSemi {
			return ""
		}
	}

	for i < end {
		// Skip empty semicolons.
		if isPunct(ts[i], ";") {
			i++
			continue
		}
		// Skip metadata annotations (@foo, @foo.bar(...)), tracking @pragma.
		hasPragma := false
		for i < end && isPunct(ts[i], "@") {
			i++
			if i < end && ts[i].Kind == dartscan.Word && ts[i].Text == "pragma" {
				hasPragma = true
			}
			// Skip qualified annotation name + optional type args + optional call args.
			if i < end && ts[i].Kind == dartscan.Word {
				i++
				for i+1 < end && isPunct(ts[i], ".") && ts[i+1].Kind == dartscan.Word {
					i += 2
				}
			}
			if i < end && isPunct(ts[i], "<") {
				if next, ok := skipTypeArgs(ts, i, end); ok {
					i = next
				}
			}
			if i < end && isPunct(ts[i], "(") {
				i = matchBracket(ts, i, end) + 1
			}
		}
		if i >= end {
			break
		}

		// Top-level directives.
		if scope == "" && ts[i].Kind == dartscan.Word {
			switch ts[i].Text {
			case "part":
				return fmt.Sprintf("line %d: part / part of directive (declarations span multiple files)", ts[i].Line)
			case "augment":
				return fmt.Sprintf("line %d: augmentation directive (declarations span multiple files)", ts[i].Line)
			case "import":
				if i+1 < end && ts[i+1].Kind == dartscan.Word && ts[i+1].Text == "augment" {
					return fmt.Sprintf("line %d: import augment directive (declarations span multiple files)", ts[i].Line)
				}
				i = skipToSemi(ts, i, end)
				continue
			case "export", "library", "typedef":
				i = skipToSemi(ts, i, end)
				continue
			}
		}

		declStart := i
		// Scan header until the first top-level ';', '{', or '=>' (respecting (), [], <>).
		hasConst := false
		hasExternal := false
		hasAssign := false
		hasArrow := false
		typeKind := ""
		typeName := ""
		typeDeclIdx := -1
		parenPos := -1
		colonPos := -1

		j := declStart
		doneDecl := false
		for j < end {
			t := ts[j]
			if t.Kind == dartscan.Punct {
				switch t.Text {
				case "(":
					if parenPos < 0 && typeKind == "" && colonPos < 0 {
						parenPos = j
					}
					j = matchBracket(ts, j, end) + 1
					continue
				case "[":
					j = matchBracket(ts, j, end) + 1
					continue
				case "{":
					if colonPos >= 0 && isInitExprBrace(ts, j, end) {
						j = matchBracket(ts, j, end) + 1
						continue
					}
					goto endHeader
				case ";":
					j++
					doneDecl = true
					goto endHeader
				case "=":
					if j+1 < end && isPunct(ts[j+1], ">") {
						hasArrow = true
						j = skipToSemi(ts, j+2, end)
						doneDecl = true
						goto endHeader
					}
					if colonPos < 0 {
						hasAssign = true
					}
				case ":":
					if parenPos >= 0 && colonPos < 0 {
						colonPos = j
					}
				}
			} else if t.Kind == dartscan.Word {
				switch t.Text {
				case "const":
					if parenPos < 0 {
						hasConst = true
					}
				case "external":
					if parenPos < 0 {
						hasExternal = true
					}
				case "augment":
					return fmt.Sprintf("line %d: augmentation declaration (declarations span multiple files)", t.Line)
				case "class", "mixin", "extension", "enum":
					if scope == "" && typeKind == "" && parenPos < 0 && !hasAssign {
						// Distinguish `mixin class Foo` (class) and `extension type Foo` (extension type).
						if t.Text == "mixin" && j+1 < end && ts[j+1].Kind == dartscan.Word && ts[j+1].Text == "class" {
							j++
							typeKind = "class"
						} else if t.Text == "extension" && j+1 < end && ts[j+1].Kind == dartscan.Word && ts[j+1].Text == "type" {
							j++
							typeKind = "extension type"
							if j+1 < end && ts[j+1].Kind == dartscan.Word && ts[j+1].Text == "const" {
								j++
							}
						} else {
							typeKind = t.Text
						}
						typeDeclIdx = j
						if j+1 < end && ts[j+1].Kind == dartscan.Word && ts[j+1].Text != "on" {
							typeName = ts[j+1].Text
						}
					}
				}
			}
			j++
		}

	endHeader:
		if doneDecl || j >= end || !isPunct(ts[j], "{") {
			i = j
			continue
		}
		openIdx := j
		closeIdx := matchBracket(ts, openIdx, end)
		if closeIdx >= end {
			return fmt.Sprintf("line %d: unclosed brace", ts[openIdx].Line)
		}

		// Top-level type container (`class`, `mixin`, `extension`, `enum`): recurse into its members.
		if scope == "" && typeKind != "" && typeDeclIdx >= 0 && !hasAssign {
			name := typeName
			if name == "" {
				name = fmt.Sprintf("%s@%d", typeKind, ts[typeDeclIdx].Line)
			}
			if why := df.scanContainer(name, ts, openIdx+1, closeIdx, typeKind == "enum"); why != "" {
				return why
			}
			i = closeIdx + 1
			continue
		}

		// Candidate function or method body `{ ... }`.
		if !hasConst && !hasExternal && !hasAssign && !hasArrow && ts[openIdx].Line < ts[closeIdx].Line {
			fnName, ok := extractCallableName(ts, declStart, openIdx, parenPos, colonPos)
			if ok {
				id := fnName
				what := "function " + fnName
				if scope != "" {
					id = scope + "." + fnName
					what = "method " + id
				}
				df.bodies = append(df.bodies, &bodySpan{
					id:        id,
					what:      what,
					startLine: ts[declStart].Line,
					openLine:  ts[openIdx].Line,
					endLine:   ts[closeIdx].Line,
					openIdx:   openIdx,
					endIdx:    closeIdx,
					startByte: ts[openIdx].Start,
					endByte:   ts[closeIdx].Start,
					hasPragma: hasPragma,
				})
			}
		}
		i = closeIdx + 1
	}
	return ""
}

// extractCallableName extracts the name of a function, method, getter, setter, or operator from its header tokens
// ts[start:openIdx]. Returns ("", false) for anything that is not a recognizable named callable.
func extractCallableName(ts []dartscan.Token, start, openIdx, parenPos, colonPos int) (string, bool) {
	if openIdx <= start {
		return "", false
	}
	// Check for `operator <op>(...)`
	for k := start; k < openIdx; k++ {
		if ts[k].Kind == dartscan.Word && ts[k].Text == "operator" && parenPos > k {
			var op strings.Builder
			for m := k + 1; m < parenPos; m++ {
				op.WriteString(ts[m].Text)
			}
			if op.Len() > 0 {
				return "operator" + op.String(), true
			}
			return "", false
		}
	}
	// Getter: `[static] [ReturnType] get name [async|async*|sync*] {` (no top-level parameter list).
	if parenPos < 0 {
		for k := openIdx - 1; k >= start; k-- {
			if ts[k].Kind == dartscan.Word && isBodyModifier(ts[k].Text) {
				continue
			}
			if isPunct(ts[k], "*") {
				continue
			}
			if ts[k].Kind == dartscan.Word && k > start && ts[k-1].Kind == dartscan.Word && ts[k-1].Text == "get" {
				return "get " + ts[k].Text, true
			}
			return "", false
		}
		return "", false
	}
	// Function, method, setter, or constructor: find the identifier immediately before '(' (skipping optional <typeParams>).
	nameEnd := parenPos - 1
	if nameEnd >= start && isPunct(ts[nameEnd], ">") {
		depth := 0
		for nameEnd >= start {
			if isPunct(ts[nameEnd], ">") {
				depth++
			} else if isPunct(ts[nameEnd], "<") {
				depth--
				if depth == 0 {
					nameEnd--
					break
				}
			}
			nameEnd--
		}
	}
	if nameEnd < start || ts[nameEnd].Kind != dartscan.Word {
		return "", false
	}
	name := ts[nameEnd].Text
	if isForbiddenCallableName(name) {
		return "", false
	}
	// Named constructor `ClassName.named(...)`
	if nameEnd-2 >= start && isPunct(ts[nameEnd-1], ".") && ts[nameEnd-2].Kind == dartscan.Word {
		name = ts[nameEnd-2].Text + "." + name
	}
	// Setter `set foo(...)`
	if nameEnd-1 >= start && ts[nameEnd-1].Kind == dartscan.Word && ts[nameEnd-1].Text == "set" {
		name = "set " + name
	}
	// Verify tokens between ')' and '{' are only valid body modifiers (`async`, `async*`, `sync*`) or constructor initializer list.
	closeParen := matchBracket(ts, parenPos, openIdx)
	if closeParen >= openIdx {
		return "", false
	}
	if colonPos > closeParen && colonPos < openIdx {
		// Constructor initializer list `: ... {`: keep initializer list in skeleton, allow body.
		// Constructors cannot be async/sync*, so reject if a body modifier immediately precedes '{'.
		if openIdx-1 > colonPos && (isBodyModifier(ts[openIdx-1].Text) || isPunct(ts[openIdx-1], "*")) {
			return "", false
		}
		return name, true
	}
	for k := closeParen + 1; k < openIdx; k++ {
		if ts[k].Kind == dartscan.Word && isBodyModifier(ts[k].Text) {
			continue
		}
		if isPunct(ts[k], "*") && k > closeParen+1 && ts[k-1].Kind == dartscan.Word && (ts[k-1].Text == "async" || ts[k-1].Text == "sync") {
			continue
		}
		return "", false
	}
	return name, true
}

func isBodyModifier(w string) bool {
	return w == "async" || w == "sync"
}

func isForbiddenCallableName(w string) bool {
	switch w {
	case "if", "for", "while", "switch", "catch", "try", "else", "do", "return", "throw", "yield", "await", "assert",
		"class", "mixin", "extension", "enum", "typedef", "import", "export", "part", "library":
		return true
	}
	return false
}

func isPunct(t dartscan.Token, s string) bool { return t.Kind == dartscan.Punct && t.Text == s }

// isInitExprBrace reports whether the '{' at idx inside a constructor initializer list (`colonPos >= 0`) starts an
// expression (such as a map/set literal or closure) rather than the constructor's own trailing block body.
func isInitExprBrace(ts []dartscan.Token, idx, end int) bool {
	if idx > 0 {
		prev := ts[idx-1]
		if prev.Kind == dartscan.Punct {
			switch prev.Text {
			case "=", ",", ":", "?", ">", "+", "-", "*", "/", "%", "&", "|", "^", "!", "~":
				return true
			}
		} else if prev.Kind == dartscan.Word {
			switch prev.Text {
			case "const", "final", "var", "async", "sync", "return", "yield", "else", "in":
				return true
			}
		}
	}
	closeIdx := matchBracket(ts, idx, end)
	if closeIdx+1 < end {
		next := ts[closeIdx+1]
		if next.Kind == dartscan.Punct {
			switch next.Text {
			case ";", ",", "{", "(", "[", ".", "?", ":", "+", "-", "*", "/", "%", "&", "|", "^", "=", "!", "<", ">":
				return true
			}
		} else if next.Kind == dartscan.Word {
			switch next.Text {
			case "as", "is":
				return true
			}
		}
	}
	return false
}

func matchBracket(ts []dartscan.Token, open, limit int) int {
	if open >= limit || ts[open].Kind != dartscan.Punct || len(ts[open].Text) != 1 {
		return limit
	}
	op := ts[open].Text[0]
	var cl byte
	switch op {
	case '(':
		cl = ')'
	case '[':
		cl = ']'
	case '{':
		cl = '}'
	default:
		return limit
	}
	depth := 0
	for k := open; k < limit; k++ {
		if ts[k].Kind != dartscan.Punct || len(ts[k].Text) != 1 {
			continue
		}
		switch ts[k].Text[0] {
		case op:
			depth++
		case cl:
			depth--
			if depth == 0 {
				return k
			}
		}
	}
	return limit
}

func skipTypeArgs(ts []dartscan.Token, open, limit int) (int, bool) {
	depth := 0
	for k := open; k < limit; k++ {
		if isPunct(ts[k], "<") {
			depth++
		} else if isPunct(ts[k], ">") {
			depth--
			if depth == 0 {
				return k + 1, true
			}
		} else if isPunct(ts[k], ";") || isPunct(ts[k], "{") {
			return open, false
		}
	}
	return open, false
}

func skipToSemi(ts []dartscan.Token, i, limit int) int {
	for i < limit {
		if isPunct(ts[i], "(") || isPunct(ts[i], "[") || isPunct(ts[i], "{") {
			i = matchBracket(ts, i, limit) + 1
			continue
		}
		if isPunct(ts[i], ";") {
			return i + 1
		}
		i++
	}
	return limit
}

// rawStringLiteral returns the exact raw source slice of a Dart string literal starting at byte offset start
// (preserving $ident interpolations, \x/\u escapes, raw prefix, and quote style) plus the number of newlines inside it.
func rawStringLiteral(src []byte, start int) ([]byte, int) {
	if start < 0 || start >= len(src) {
		return nil, 0
	}
	i := start
	raw := false
	if (src[i] == 'r' || src[i] == 'R') && i+1 < len(src) && (src[i+1] == '\'' || src[i+1] == '"') {
		raw = true
		i++
	}
	if i >= len(src) || (src[i] != '\'' && src[i] != '"') {
		return nil, 0
	}
	q := src[i]
	triple := i+2 < len(src) && src[i+1] == q && src[i+2] == q
	if triple {
		i += 3
	} else {
		i++
	}
	newlines := 0
	for i < len(src) {
		c := src[i]
		switch {
		case c == q && (!triple || (i+2 < len(src) && src[i+1] == q && src[i+2] == q)):
			if triple {
				i += 3
			} else {
				i++
			}
			return src[start:i], newlines
		case c == '\\' && !raw && i+1 < len(src):
			if src[i+1] == '\n' {
				newlines++
			}
			i += 2
		case c == '$' && !raw && i+1 < len(src) && src[i+1] == '{':
			i += 2
			depth := 1
			for i < len(src) && depth > 0 {
				switch src[i] {
				case '\n':
					newlines++
					i++
				case '{':
					depth++
					i++
				case '}':
					depth--
					i++
				case '/':
					if i+1 < len(src) && src[i+1] == '/' {
						for i < len(src) && src[i] != '\n' {
							i++
						}
					} else if i+1 < len(src) && src[i+1] == '*' {
						i += 2
						cdepth := 1
						for i < len(src) && cdepth > 0 {
							if src[i] == '/' && i+1 < len(src) && src[i+1] == '*' {
								cdepth++
								i += 2
							} else if src[i] == '*' && i+1 < len(src) && src[i+1] == '/' {
								cdepth--
								i += 2
							} else {
								if src[i] == '\n' {
									newlines++
								}
								i++
							}
						}
					} else {
						i++
					}
				case '\'', '"':
					sub, nl := rawStringLiteral(src, i)
					if len(sub) == 0 {
						i++
					} else {
						newlines += nl
						i += len(sub)
					}
				case 'r', 'R':
					if i+1 < len(src) && (src[i+1] == '\'' || src[i+1] == '"') {
						sub, nl := rawStringLiteral(src, i)
						if len(sub) > 0 {
							newlines += nl
							i += len(sub)
							continue
						}
					}
					i++
				default:
					i++
				}
			}
		default:
			if c == '\n' {
				newlines++
			}
			i++
		}
	}
	return src[start:], newlines
}

func equalTok(fa *dartFile, a dartscan.Token, fb *dartFile, b dartscan.Token) bool {
	if a.Kind != b.Kind {
		return false
	}
	if a.Kind == dartscan.String {
		ra, _ := rawStringLiteral(fa.src, a.Start)
		rb, _ := rawStringLiteral(fb.src, b.Start)
		return bytes.Equal(ra, rb)
	}
	return a.Text == b.Text
}

func equalTokSlice(fa *dartFile, a []dartscan.Token, fb *dartFile, b []dartscan.Token) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !equalTok(fa, a[i], fb, b[i]) {
			return false
		}
	}
	return true
}

func (df *dartFile) interpInBody(seg []dartscan.Token) *bodySpan {
	if len(seg) == 0 {
		return nil
	}
	first := seg[0]
	for _, b := range df.bodies {
		if first.Start > b.startByte && first.Start < b.endByte && first.Line > b.openLine && first.Line < b.endLine {
			return b
		}
	}
	return nil
}

func equalSkeleton(a, b *dartFile) bool {
	var sa, sb []dartscan.Token
	for i, t := range a.seg0 {
		if !a.inBody[i] {
			sa = append(sa, t)
		}
	}
	for i, t := range b.seg0 {
		if !b.inBody[i] {
			sb = append(sb, t)
		}
	}
	if !equalTokSlice(a, sa, b, sb) {
		return false
	}
	var ia, ib [][]dartscan.Token
	for _, seg := range a.interps {
		if a.interpInBody(seg) == nil {
			ia = append(ia, seg)
		}
	}
	for _, seg := range b.interps {
		if b.interpInBody(seg) == nil {
			ib = append(ib, seg)
		}
	}
	if len(ia) != len(ib) {
		return false
	}
	for i := range ia {
		if !equalTokSlice(a, ia[i], b, ib[i]) {
			return false
		}
	}
	return true
}

func equalBody(fa *dartFile, ba *bodySpan, fb *dartFile, bb *bodySpan) bool {
	var ta, tb []dartscan.Token
	for k := ba.openIdx + 1; k < ba.endIdx; k++ {
		if fa.inBody[k] {
			ta = append(ta, fa.seg0[k])
		}
	}
	for k := bb.openIdx + 1; k < bb.endIdx; k++ {
		if fb.inBody[k] {
			tb = append(tb, fb.seg0[k])
		}
	}
	if !equalTokSlice(fa, ta, fb, tb) {
		return false
	}
	var ia, ib [][]dartscan.Token
	for _, seg := range fa.interps {
		if fa.interpInBody(seg) == ba {
			ia = append(ia, seg)
		}
	}
	for _, seg := range fb.interps {
		if fb.interpInBody(seg) == bb {
			ib = append(ib, seg)
		}
	}
	if len(ia) != len(ib) {
		return false
	}
	for i := range ia {
		if !equalTokSlice(fa, ia[i], fb, ib[i]) {
			return false
		}
	}
	return true
}
