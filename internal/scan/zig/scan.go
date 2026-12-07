package zig

import (
	"strings"

	"github.com/qxbao/bgraph/internal/model"
)

// Import classification suffixes on model.ImportZigImport refs.
const (
	ImportStd    = "std"    // "std" or "builtin"
	ImportFile   = "file"   // relative .zig file path
	ImportModule = "module" // named module (e.g. "root", "build_options", package module)
)

// ClassifyImportSpec categorizes a literal @import("...") specifier into ImportStd, ImportFile, or ImportModule.
func ClassifyImportSpec(spec string) string {
	if spec == "std" || spec == "builtin" {
		return ImportStd
	}
	// A .zon file (Zig 0.14+ imports ZON data with @import) is a file like a .zig one, never a named module.
	if strings.HasSuffix(spec, ".zig") || strings.HasSuffix(spec, ".zon") || strings.ContainsAny(spec, "/\\") || strings.HasPrefix(spec, ".") {
		return ImportFile
	}
	return ImportModule
}

// Scan extracts Zig @import, @embedFile, @cImport/@cInclude references and test declarations from src.
func Scan(src []byte) model.ScanResult {
	lx := Lex(src)
	res := model.ScanResult{
		Imports:         []model.ImportRef{},
		Uncertain:       lx.Uncertain,
		UncertainReason: lx.UncertainReason,
		Zig:             &model.ZigScan{},
	}
	if lx.UncertainReason == "file_too_large" || lx.UncertainReason == "binary_content" || lx.UncertainReason == "invalid_utf8" {
		return res
	}

	toks := lx.Tokens
	seenTestName := map[string]bool{}
	for i := 0; i < len(toks); i++ {
		tk := toks[i]
		switch tk.Kind {
		case Builtin:
			switch tk.Text {
			case "@import":
				res.Imports = append(res.Imports, scanImportCall(toks, i))
			case "@embedFile":
				res.Imports = append(res.Imports, scanStringBuiltin(toks, i, model.ImportZigEmbed))
			case "@cImport":
				res.Zig.HasCImport = true
				if ref, dynamic := scanCImport(toks, i); dynamic {
					res.Imports = append(res.Imports, ref)
				}
			case "@cInclude":
				res.Imports = append(res.Imports, scanStringBuiltin(toks, i, model.ImportZigCInclude))
			}

		case Word:
			if tk.Text == "test" && !tk.Quoted && isDeclBoundary(toks, i) {
				if name, ok := matchTestDecl(toks, i); ok {
					res.Zig.HasTests = true
					if name != "" && !seenTestName[name] {
						seenTestName[name] = true
						res.Zig.TestNames = append(res.Zig.TestNames, name)
					}
				}
			}
		}
	}
	return res
}

func scanImportCall(toks []Token, i int) model.ImportRef {
	line := toks[i].Line
	spec, ok := singleStringArg(toks, i)
	if !ok || spec == "" {
		return model.ImportRef{Kind: model.ImportZigImport, Dynamic: true, Line: line}
	}
	return model.ImportRef{
		Kind:   model.ImportZigImport,
		Spec:   spec,
		Suffix: ClassifyImportSpec(spec),
		Line:   line,
	}
}

func scanStringBuiltin(toks []Token, i int, kind model.ImportKind) model.ImportRef {
	line := toks[i].Line
	spec, ok := singleStringArg(toks, i)
	if !ok || spec == "" {
		return model.ImportRef{Kind: kind, Dynamic: true, Line: line}
	}
	return model.ImportRef{Kind: kind, Spec: spec, Line: line}
}

// scanCImport checks whether @cImport(...) wraps a literal `{ ... }` block (whose @cInclude calls are scanned normally).
// Non-block or malformed @cImport invocations fail closed as a dynamic C include.
func scanCImport(toks []Token, i int) (model.ImportRef, bool) {
	line := toks[i].Line
	end, ok := callEnd(toks, i)
	if !ok || end <= i+2 {
		return model.ImportRef{Kind: model.ImportZigCInclude, Dynamic: true, Line: line}, true
	}
	inner := toks[i+2 : end]
	if len(inner) >= 2 && inner[0].Kind == Punct && inner[0].Text == "{" && inner[len(inner)-1].Kind == Punct && inner[len(inner)-1].Text == "}" {
		return model.ImportRef{}, false
	}
	return model.ImportRef{Kind: model.ImportZigCInclude, Dynamic: true, Line: line}, true
}

// singleStringArg checks whether toks[i] is followed by `( "literal" [,] )`.
func singleStringArg(toks []Token, i int) (string, bool) {
	end, ok := callEnd(toks, i)
	if !ok {
		return "", false
	}
	inner := toks[i+2 : end]
	if len(inner) > 0 && inner[len(inner)-1].Kind == Punct && inner[len(inner)-1].Text == "," {
		inner = inner[:len(inner)-1]
	}
	if len(inner) == 1 && inner[0].Kind == String {
		return inner[0].Decoded, true
	}
	return "", false
}

// callEnd returns the index of the matching `)` for a call whose callee is at toks[i], expecting `(` at toks[i+1].
func callEnd(toks []Token, i int) (int, bool) {
	if i+1 >= len(toks) || toks[i+1].Kind != Punct || toks[i+1].Text != "(" {
		return 0, false
	}
	depth := 1
	for j := i + 2; j < len(toks); j++ {
		if toks[j].Kind == Punct {
			switch toks[j].Text {
			case "(":
				depth++
			case ")":
				depth--
				if depth == 0 {
					return j, true
				}
			}
		}
	}
	return 0, false
}

// isDeclBoundary reports whether toks[i] starts a container member: at the start of the file or after `;`, `}`, `{` or the
// `,` that ends a container field (`count: u32,` in a file used as a struct). `test` is a keyword, so it never follows a
// `,` as an argument or an element.
func isDeclBoundary(toks []Token, i int) bool {
	if i == 0 {
		return true
	}
	prev := toks[i-1]
	return prev.Kind == Punct && (prev.Text == ";" || prev.Text == "}" || prev.Text == "{" || prev.Text == ",")
}

// matchTestDecl recognizes Zig test declarations: `test { ... }`, `test "name" { ... }`, and `test Ident { ... }`.
func matchTestDecl(toks []Token, i int) (string, bool) {
	if i+1 >= len(toks) {
		return "", false
	}
	next := toks[i+1]
	if next.Kind == Punct && next.Text == "{" {
		return "", true
	}
	if i+2 < len(toks) && toks[i+2].Kind == Punct && toks[i+2].Text == "{" {
		if next.Kind == String {
			return next.Decoded, true
		}
		if next.Kind == Word {
			return next.Text, true
		}
	}
	return "", false
}
