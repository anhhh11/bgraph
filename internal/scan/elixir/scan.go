package elixir

import (
	"maps"
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/model"
)

// Scan extracts Elixir module declarations, protocol implementations, alias/import/require/use directives,
// qualified module references, compile-time resources, and dynamic dispatch sites from src.
func Scan(src []byte) model.ScanResult {
	lx := Lex(src)
	res := model.ScanResult{
		Imports:         []model.ImportRef{},
		Uncertain:       lx.Uncertain,
		UncertainReason: lx.UncertainReason,
		Elixir:          &model.ElixirScan{},
	}
	if lx.UncertainReason == "file_too_large" || lx.UncertainReason == "binary_content" || lx.UncertainReason == "invalid_utf8" {
		return res
	}

	toks := lx.Tokens
	var modStack []string                 // enclosing defmodule / defprotocol names
	aliasStack := []map[string]string{{}} // lexical alias scope per module block
	seenMod := map[string]bool{}
	seenImpl := map[model.ElixirImpl]bool{}

	// Track block nesting so `end` pops `modStack` and `aliasStack` only for `defmodule`/`defprotocol` blocks.
	type blockKind uint8
	const (
		blockOther blockKind = iota
		blockModule
	)
	var blocks []blockKind

	curModule := func() string {
		if len(modStack) == 0 {
			return ""
		}
		return modStack[len(modStack)-1]
	}

	curAliases := func() map[string]string {
		return aliasStack[len(aliasStack)-1]
	}

	resolveAlias := func(mod string) string {
		mod = strings.TrimPrefix(mod, "Elixir.")
		if mod == "" {
			return ""
		}
		if mod == "__MODULE__" {
			return curModule()
		}
		if strings.HasPrefix(mod, "__MODULE__.") {
			if cm := curModule(); cm != "" {
				return cm + mod[len("__MODULE__"):]
			}
			return ""
		}
		head, tail, hasTail := strings.Cut(mod, ".")
		if full, ok := curAliases()[head]; ok {
			if hasTail {
				return full + "." + tail
			}
			return full
		}
		return mod
	}

	recordMod := func(name string) {
		if name == "" || seenMod[name] {
			return
		}
		seenMod[name] = true
		res.Elixir.Modules = append(res.Elixir.Modules, name)
	}

	var scanToks func(toks []Token, interpDepth int)
	scanToks = func(toks []Token, interpDepth int) {
		for i := 0; i < len(toks); i++ {
			tk := toks[i]
			switch tk.Kind {
			case String, Atom:
				if interpDepth < 16 && HasInterpolation(tk.Text) {
					for _, seg := range extractInterpolations(tk.Text) {
						sub := Lex([]byte(seg.expr))
						if sub.Uncertain && !res.Uncertain {
							res.Uncertain = true
							res.UncertainReason = sub.UncertainReason
						}
						if len(sub.Tokens) > 0 {
							base := tk.Line + seg.lineOff - 1
							for k := range sub.Tokens {
								sub.Tokens[k].Line += base
							}
							// Isolate lexical stacks so code inside #{...} cannot corrupt enclosing scopes.
							savedBlocks := slices.Clone(blocks)
							savedMods := slices.Clone(modStack)
							savedAliasLen := len(aliasStack)
							aliasCopy := make(map[string]string, len(curAliases()))
							for k, v := range curAliases() {
								aliasCopy[k] = v
							}
							aliasStack = append(aliasStack, aliasCopy)
							scanToks(sub.Tokens, interpDepth+1)
							blocks = savedBlocks
							modStack = savedMods
							aliasStack = aliasStack[:savedAliasLen]
						}
					}
				}
				if tk.Kind == Atom && !HasInterpolation(tk.Text) && strings.HasPrefix(tk.Decoded, "Elixir.") {
					mod := strings.TrimPrefix(tk.Decoded, "Elixir.")
					if mod != "" && keepModRef(mod) {
						res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: mod, Line: tk.Line})
					}
				}

			case Word:
				if recv, ok := dynamicReceiverCall(toks, i); ok {
					// `mod.run()`, `impl().call(x)`, `@adapter.call()`: the module is a runtime value (often chosen in
					// config), so the target is unknown.
					res.Imports = append(res.Imports, model.ImportRef{
						Kind: model.ImportElixirDynamic, Spec: recv + "." + tk.Text, Dynamic: true, Line: tk.Line,
					})
				}
				switch tk.Text {
				case "__MODULE__":
					// `__MODULE__.Child.f()` / `%__MODULE__.State{}`: a module below the current one. A bare `__MODULE__`
					// is the current module itself (no edge).
					if i > 0 && toks[i-1].Kind == Punct && toks[i-1].Text == "." {
						continue
					}
					raw, next, ok := readModChain(toks, i)
					if ok && strings.Contains(raw, ".") {
						if full := resolveAlias(raw); keepModRef(full) {
							res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: full, Line: tk.Line})
						}
						i = next - 1
					}

				case "defmodule", "defprotocol":
					if isMethodOrKey(toks, i) {
						continue
					}
					name, next, ok := readModChain(toks, i+1)
					if ok && name != "" {
						full := name
						cm := curModule()
						switch {
						case strings.HasPrefix(name, "__MODULE__"):
							full = resolveAlias(name)
						case cm != "" && !strings.HasPrefix(name, "Elixir."):
							full = cm + "." + name
							// A nested `defmodule Inner` (or `Inner.Deep`) also aliases its first segment in the enclosing
							// module: `Inner` then means `Outer.Inner` there.
							first, _, _ := strings.Cut(name, ".")
							curAliases()[first] = cm + "." + first
						default:
							full = strings.TrimPrefix(name, "Elixir.")
						}
						if full == "" {
							i = next - 1
							continue
						}
						recordMod(full)
						// Aliases are lexical: a nested module sees the aliases of the module it is nested in.
						inherited := maps.Clone(curAliases())
						if doIdx := findBlockDo(toks, next); doIdx >= 0 {
							modStack = append(modStack, full)
							aliasStack = append(aliasStack, inherited)
							blocks = append(blocks, blockModule)
							i = doIdx
						} else if doColon := findInlineDoColon(toks, next); doColon >= 0 {
							bodyStart := doColon + 2
							bodyEnd := findInlineBodyEnd(toks, bodyStart)
							savedBlocks := slices.Clone(blocks)
							savedMods := slices.Clone(modStack)
							savedAliasLen := len(aliasStack)
							modStack = append(modStack, full)
							aliasStack = append(aliasStack, inherited)
							blocks = nil
							scanToks(toks[bodyStart:bodyEnd], interpDepth)
							blocks = savedBlocks
							modStack = savedMods
							aliasStack = aliasStack[:savedAliasLen]
							i = bodyEnd - 1
						} else {
							i = next - 1
						}
					}

				case "defimpl":
					if isMethodOrKey(toks, i) {
						continue
					}
					proto, next, ok := readModChain(toks, i+1)
					if ok && proto != "" {
						proto = resolveAlias(proto)
						if proto != "" && keepModRef(proto) {
							res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: proto, Line: tk.Line})
						}
						forMods := extractForTargets(toks, next, resolveAlias)
						if len(forMods) == 0 {
							im := model.ElixirImpl{Protocol: proto}
							if proto != "" && !seenImpl[im] {
								seenImpl[im] = true
								res.Elixir.Impls = append(res.Elixir.Impls, im)
							}
						} else {
							for _, fm := range forMods {
								im := model.ElixirImpl{Protocol: proto, For: fm}
								if !seenImpl[im] {
									seenImpl[im] = true
									res.Elixir.Impls = append(res.Elixir.Impls, im)
								}
								if keepModRef(fm) {
									res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: fm, Line: tk.Line})
								}
							}
						}
						if doIdx := findBlockDo(toks, next); doIdx >= 0 {
							blocks = append(blocks, blockOther)
							i = doIdx
						} else {
							i = next - 1
						}
					}

				case "fn":
					if !isMethodOrKey(toks, i) {
						blocks = append(blocks, blockOther)
					}

				case "do":
					// Standalone block `do` (not keyword `do:`).
					if i+1 >= len(toks) || toks[i+1].Text != ":" {
						if !isMethodOrKey(toks, i) {
							blocks = append(blocks, blockOther)
						}
					}

				case "end":
					if !isMethodOrKey(toks, i) && len(blocks) > 0 {
						top := blocks[len(blocks)-1]
						blocks = blocks[:len(blocks)-1]
						if top == blockModule {
							if len(modStack) > 0 {
								modStack = modStack[:len(modStack)-1]
							}
							if len(aliasStack) > 1 {
								aliasStack = aliasStack[:len(aliasStack)-1]
							}
						}
					}

				case "alias":
					if isMethodOrKey(toks, i) {
						continue
					}
					mods, asName, next, ok := parseDirectiveModules(toks, i+1, resolveAlias)
					if ok {
						for _, m := range mods {
							if keepModRef(m) {
								res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirAlias, Spec: m, Line: tk.Line})
							}
							short := lastSegment(m)
							if asName != "" && len(mods) == 1 {
								short = asName
							}
							if short != "" {
								curAliases()[short] = m
							}
						}
						i = next - 1
					}

				case "import":
					if isMethodOrKey(toks, i) {
						continue
					}
					mods, _, next, ok := parseDirectiveModules(toks, i+1, resolveAlias)
					if ok {
						for _, m := range mods {
							if keepModRef(m) {
								res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirImport, Spec: m, Line: tk.Line})
							}
						}
						i = next - 1
					}

				case "require":
					if isMethodOrKey(toks, i) {
						continue
					}
					mods, asName, next, ok := parseDirectiveModules(toks, i+1, resolveAlias)
					if ok {
						for _, m := range mods {
							if keepModRef(m) {
								res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRequire, Spec: m, Line: tk.Line})
							}
							if asName != "" && len(mods) == 1 {
								curAliases()[asName] = m
							}
						}
						i = next - 1
					}

				case "use":
					if isMethodOrKey(toks, i) {
						continue
					}
					mods, _, next, ok := parseDirectiveModules(toks, i+1, resolveAlias)
					if ok && len(mods) > 0 {
						for _, m := range mods {
							if keepModRef(m) {
								res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirUse, Spec: m, Line: tk.Line})
							}
						}
						i = next - 1
					} else if looksLikeCallArg(toks, i+1) {
						res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirUse, Dynamic: true, Line: tk.Line})
					}

				case "defdelegate":
					if isMethodOrKey(toks, i) {
						continue
					}
					if toMod := extractToTarget(toks, i+1, resolveAlias); toMod != "" && keepModRef(toMod) {
						res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: toMod, Line: tk.Line})
					}

				case "apply":
					if isMethodOrKey(toks, i) || isDefName(toks, i) {
						continue
					}
					// 3-arity apply(mod, fun, args), paren-free `apply mod, :f, args`, and piped `mod |> apply(:f, args)`.
					if ref, ok := scanApplyCall(toks, i, i-1, resolveAlias); ok {
						res.Imports = append(res.Imports, ref)
					}

				case "unquote":
					if isMethodOrKey(toks, i) || isDefName(toks, i) {
						continue
					}
					if _, closeIdx, ok := callArgsWithEnd(toks, i); ok {
						if closeIdx+1 < len(toks) && toks[closeIdx+1].Kind == Punct && toks[closeIdx+1].Text == "." {
							res.Imports = append(res.Imports, model.ImportRef{
								Kind: model.ImportElixirDynamic, Spec: "unquote", Dynamic: true, Line: tk.Line,
							})
						}
					}

				case "embed_templates":
					if isMethodOrKey(toks, i) || isDefName(toks, i) {
						continue
					}
					if ref, ok := scanEmbedTemplates(toks, i); ok {
						res.Imports = append(res.Imports, ref)
					}
				}

			case Attr:
				switch tk.Decoded {
				case "external_resource":
					nextIdx := skipSpaceTokens(toks, i+1)
					if spec, suffix, endIdx, ok := scanStaticPathExpr(toks, nextIdx); ok {
						res.Imports = append(res.Imports, model.ImportRef{
							Kind: model.ImportElixirResource, Spec: spec, Suffix: suffix, Line: tk.Line,
						})
						i = endIdx - 1
					} else if nextIdx < len(toks) && toks[nextIdx].Kind != Newline {
						res.Imports = append(res.Imports, model.ImportRef{
							Kind: model.ImportElixirResource, Dynamic: true, Line: tk.Line,
						})
					}

				case "behaviour", "behavior", "impl":
					if mod, next, ok := readModChain(toks, i+1); ok && mod != "" {
						full := resolveAlias(mod)
						if full != "" && keepModRef(full) {
							res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: full, Line: tk.Line})
						}
						i = next - 1
					}
				}

			case Alias:
				// Skip if immediately after `.` (continuation of a chain already consumed).
				if i > 0 && toks[i-1].Kind == Punct && toks[i-1].Text == "." {
					continue
				}
				raw, next, ok := readModChain(toks, i)
				if !ok || raw == "" {
					continue
				}
				// Check special stdlib runtime/compile-time calls BEFORE skipping stdlib modules.
				if next+1 < len(toks) && toks[next].Kind == Punct && toks[next].Text == "." && toks[next+1].Kind == Word {
					fnName := toks[next+1].Text
					switch raw {
					case "Application":
						if fnName == "compile_env" || fnName == "compile_env!" {
							// A configuration change already widens to the project (ClassifyChange): nothing to link.
							i = next + 1
							continue
						}
					case "Code":
						switch fnName {
						case "require_file", "eval_file":
							res.Imports = append(res.Imports, scanCodeFileCall(toks, next+1))
							i = next + 1
							continue
						case "compile_file", "eval_string", "eval_quoted":
							res.Imports = append(res.Imports, model.ImportRef{
								Kind: model.ImportElixirDynamic, Spec: "Code." + fnName, Dynamic: true, Line: tk.Line,
							})
							i = next + 1
							continue
						}
					case "Module":
						if fnName == "concat" || fnName == "safe_concat" {
							res.Imports = append(res.Imports, scanModuleConcat(toks, next+1, raw+"."+fnName, resolveAlias))
							i = next + 1
							continue
						}
					case "Kernel":
						if fnName == "apply" {
							if ref, ok := scanApplyCall(toks, next+1, i-1, resolveAlias); ok {
								res.Imports = append(res.Imports, ref)
							}
							i = next + 1
							continue
						}
					case "EEx":
						switch fnName {
						case "eval_file":
							res.Imports = append(res.Imports, scanFileArg(toks, next+1, 0, "EEx.eval_file"))
							i = next + 1
							continue
						case "function_from_file":
							res.Imports = append(res.Imports, scanFileArg(toks, next+1, 2, "EEx.function_from_file"))
							i = next + 1
							continue
						}
					}
				}

				full := resolveAlias(raw)
				if full != "" && keepModRef(full) {
					res.Imports = append(res.Imports, model.ImportRef{Kind: model.ImportElixirRef, Spec: full, Line: tk.Line})
				}
				i = next - 1
			}
		}
	}

	scanToks(toks, 0)
	return res
}

type interpSeg struct {
	expr    string
	lineOff int
}

func extractInterpolations(raw string) []interpSeg {
	// Strip outer delimiters so we scan only the literal body.
	bodyStart, bodyEnd := literalBodyBounds(raw)
	if bodyStart < 0 || bodyEnd <= bodyStart {
		return nil
	}
	lineOff := strings.Count(raw[:bodyStart], "\n")
	body := raw[bodyStart:bodyEnd]
	b := []byte(body)
	var out []interpSeg
	for i := 0; i < len(b); {
		if b[i] == '\\' && i+1 < len(b) {
			if b[i+1] == '\n' {
				lineOff++
			}
			i += 2
			continue
		}
		if b[i] == '#' && i+1 < len(b) && b[i+1] == '{' {
			end, newLine, ok := skipInterpolation(b, i+2, lineOff)
			if !ok || end <= i+2 {
				break
			}
			out = append(out, interpSeg{expr: body[i+2 : end-1], lineOff: lineOff})
			i = end
			lineOff = newLine
			continue
		}
		if b[i] == '\n' {
			lineOff++
		}
		i++
	}
	return out
}

func findInlineDoColon(toks []Token, from int) int {
	depth := 0
	for i := from; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth > 0 {
					depth--
				}
			}
			continue
		}
		if tk.Kind == Newline {
			if depth > 0 || (i > from && toks[i-1].Kind == Punct && toks[i-1].Text == ",") {
				continue
			}
			return -1
		}
		if depth == 0 && tk.Kind == Word && tk.Text == "do" && i+1 < len(toks) && toks[i+1].Kind == Punct && toks[i+1].Text == ":" {
			return i
		}
	}
	return -1
}

func findInlineBodyEnd(toks []Token, start int) int {
	i := start
	for i < len(toks) && toks[i].Kind == Newline {
		i++
	}
	if i >= len(toks) {
		return len(toks)
	}
	if toks[i].Kind == Punct && toks[i].Text == "(" {
		depth := 1
		for j := i + 1; j < len(toks); j++ {
			if toks[j].Kind == Punct {
				switch toks[j].Text {
				case "(":
					depth++
				case ")":
					depth--
					if depth == 0 {
						return j + 1
					}
				}
			}
		}
		return len(toks)
	}
	depth := 0
	for j := i; j < len(toks); j++ {
		tk := toks[j]
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth == 0 {
					return j
				}
				depth--
			case ";":
				if depth == 0 {
					return j
				}
			}
		}
		if depth == 0 && (tk.Kind == Newline || (tk.Kind == Word && tk.Text == "end")) {
			return j
		}
	}
	return len(toks)
}

func isMethodOrKey(toks []Token, i int) bool {
	if i > 0 && toks[i-1].Kind == Punct && (toks[i-1].Text == "." || toks[i-1].Text == "%") {
		return true
	}
	if i+1 < len(toks) && toks[i+1].Kind == Punct && toks[i+1].Text == ":" {
		return true
	}
	return false
}

func isDefName(toks []Token, i int) bool {
	return i > 0 && toks[i-1].Kind == Word && (toks[i-1].Text == "def" || toks[i-1].Text == "defp" || toks[i-1].Text == "defmacro" || toks[i-1].Text == "defmacrop")
}

func skipSpaceTokens(toks []Token, i int) int {
	// Lex already drops spaces; keep newlines visible for line-terminated directives.
	return i
}

// readModChain reads a dotted module alias starting at toks[i]: `Foo`, `Foo.Bar`, `__MODULE__.Bar`, `Elixir.Foo.Bar`.
func readModChain(toks []Token, i int) (string, int, bool) {
	if i >= len(toks) {
		return "", i, false
	}
	if toks[i].Kind != Alias && !(toks[i].Kind == Word && toks[i].Text == "__MODULE__") {
		return "", i, false
	}
	var parts []string
	parts = append(parts, toks[i].Text)
	j := i + 1
	for j+1 < len(toks) && toks[j].Kind == Punct && toks[j].Text == "." && toks[j+1].Kind == Alias {
		parts = append(parts, toks[j+1].Text)
		j += 2
	}
	return strings.Join(parts, "."), j, true
}

// parseDirectiveModules parses `Foo.Bar`, `Foo.{A, B.C}`, and optional `, as: Baz` for alias/import/require/use.
func parseDirectiveModules(toks []Token, i int, resolve func(string) string) (mods []string, asName string, next int, ok bool) {
	// Skip optional parens: `alias(Foo.Bar)`.
	inParen := false
	if i < len(toks) && toks[i].Kind == Punct && toks[i].Text == "(" {
		inParen = true
		i++
	}
	base, j, valid := readModChain(toks, i)
	if !valid {
		return nil, "", i, false
	}
	resolvedBase := resolve(base)

	// Multi-alias curly expansion: `Foo.{Bar, Baz.Qux}`.
	if j+1 < len(toks) && toks[j].Kind == Punct && toks[j].Text == "." && toks[j+1].Kind == Punct && toks[j+1].Text == "{" {
		k := j + 2
		for k < len(toks) && !(toks[k].Kind == Punct && toks[k].Text == "}") {
			if toks[k].Kind == Newline || (toks[k].Kind == Punct && toks[k].Text == ",") {
				k++
				continue
			}
			sub, nk, vok := readModChain(toks, k)
			if vok {
				if resolvedBase != "" {
					mods = append(mods, resolvedBase+"."+sub)
				} else {
					mods = append(mods, sub)
				}
				k = nk
			} else {
				k++
			}
		}
		if k < len(toks) && toks[k].Text == "}" {
			k++
		}
		j = k
	} else if resolvedBase != "" {
		mods = append(mods, resolvedBase)
	}

	// Check optional `, as: ShortName` on the same statement.
	if j+3 < len(toks) && toks[j].Text == "," && toks[j+1].Kind == Word && toks[j+1].Text == "as" && toks[j+2].Text == ":" && toks[j+3].Kind == Alias {
		asName = toks[j+3].Text
		j += 4
	}
	if inParen && j < len(toks) && toks[j].Text == ")" {
		j++
	}
	return mods, asName, j, len(mods) > 0
}

func findBlockDo(toks []Token, from int) int {
	depth := 0
	for i := from; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth > 0 {
					depth--
				}
			}
			continue
		}
		if tk.Kind == Newline {
			if depth > 0 || (i > from && toks[i-1].Kind == Punct && toks[i-1].Text == ",") {
				continue
			}
			return -1
		}
		if depth == 0 && tk.Kind == Word && tk.Text == "do" {
			if i+1 >= len(toks) || toks[i+1].Text != ":" {
				return i
			}
			return -1
		}
	}
	return -1
}

func extractForTargets(toks []Token, from int, resolve func(string) string) []string {
	var out []string
	depth := 0
	for i := from; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth > 0 {
					depth--
				}
			}
		}
		if tk.Kind == Newline {
			if depth > 0 || (i > from && toks[i-1].Kind == Punct && toks[i-1].Text == ",") {
				continue
			}
			break
		}
		if depth == 0 && tk.Kind == Word && tk.Text == "do" {
			break
		}
		if depth == 0 && tk.Kind == Word && tk.Text == "for" && i+1 < len(toks) && toks[i+1].Text == ":" {
			j := i + 2
			for j < len(toks) && toks[j].Kind == Newline {
				j++
			}
			if j < len(toks) && toks[j].Text == "[" {
				j++
				for j < len(toks) && toks[j].Text != "]" {
					if m, nj, ok := readModChain(toks, j); ok {
						if r := resolve(m); r != "" {
							out = append(out, r)
						}
						j = nj
					} else {
						j++
					}
				}
			} else if m, _, ok := readModChain(toks, j); ok {
				if r := resolve(m); r != "" {
					out = append(out, r)
				}
			}
			break
		}
	}
	return out
}

func extractToTarget(toks []Token, from int, resolve func(string) string) string {
	depth := 0
	for i := from; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth > 0 {
					depth--
				}
			}
		}
		if tk.Kind == Newline {
			if depth > 0 || (i > from && toks[i-1].Kind == Punct && toks[i-1].Text == ",") {
				continue
			}
			break
		}
		if depth == 0 && tk.Kind == Word && tk.Text == "to" && i+1 < len(toks) && toks[i+1].Text == ":" {
			j := i + 2
			for j < len(toks) && toks[j].Kind == Newline {
				j++
			}
			if m, _, ok := readModChain(toks, j); ok {
				return resolve(m)
			}
			break
		}
	}
	return ""
}

// scanStaticPathExpr resolves a literal string or simple Path.join / Path.expand expression anchored at __DIR__ or project root.
func scanStaticPathExpr(toks []Token, i int) (spec, suffix string, end int, ok bool) {
	if i >= len(toks) {
		return "", "", i, false
	}
	if toks[i].Kind == String && !hasInterpolation(toks[i].Text) && toks[i].Decoded != "" {
		return toks[i].Decoded, "root", i + 1, true
	}
	if i+2 < len(toks) && toks[i].Kind == Alias && toks[i].Text == "Path" &&
		toks[i+1].Kind == Punct && toks[i+1].Text == "." && toks[i+2].Kind == Word {
		fn := toks[i+2].Text
		args, closeIdx, valid := callArgsWithEnd(toks, i+2)
		if !valid || len(args) == 0 {
			return "", "", i, false
		}
		switch fn {
		case "join":
			elems := args
			if len(args) == 1 && len(args[0]) >= 2 && args[0][0].Text == "[" && args[0][len(args[0])-1].Text == "]" {
				elems = splitTopLevelCommas(args[0][1 : len(args[0])-1])
			}
			if len(elems) == 0 {
				return "", "", i, false
			}
			suf := "root"
			startIdx := 0
			if len(elems[0]) == 1 && elems[0][0].Kind == Word && elems[0][0].Text == "__DIR__" {
				suf = "rel"
				startIdx = 1
			}
			var segs []string
			for _, el := range elems[startIdx:] {
				if len(el) == 1 && el[0].Kind == String && !hasInterpolation(el[0].Text) && el[0].Decoded != "" {
					segs = append(segs, el[0].Decoded)
				} else {
					return "", "", i, false
				}
			}
			if len(segs) == 0 {
				return "", "", i, false
			}
			return strings.Join(segs, "/"), suf, closeIdx + 1, true
		case "expand":
			if len(args) == 2 && len(args[0]) == 1 && args[0][0].Kind == String && !hasInterpolation(args[0][0].Text) && args[0][0].Decoded != "" &&
				len(args[1]) == 1 && args[1][0].Kind == Word && args[1][0].Text == "__DIR__" {
				return args[0][0].Decoded, "rel", closeIdx + 1, true
			}
		}
	}
	return "", "", i, false
}

func splitTopLevelCommas(inner []Token) [][]Token {
	var out [][]Token
	start, d := 0, 0
	for j, tk := range inner {
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				d++
			case ")", "]", "}":
				d--
			case ",":
				if d == 0 {
					if part := trimNewlines(inner[start:j]); len(part) > 0 {
						out = append(out, part)
					}
					start = j + 1
				}
			}
		}
	}
	if tail := trimNewlines(inner[start:]); len(tail) > 0 {
		out = append(out, tail)
	}
	return out
}

func looksLikeCallArg(toks []Token, i int) bool {
	if i >= len(toks) {
		return false
	}
	tk := toks[i]
	return tk.Kind == Word || tk.Kind == Atom || tk.Kind == Attr || (tk.Kind == Punct && tk.Text == "(")
}

func callArgs(toks []Token, fnIdx int) ([][]Token, bool) {
	args, _, ok := callArgsWithEnd(toks, fnIdx)
	return args, ok
}

func callArgsWithEnd(toks []Token, fnIdx int) ([][]Token, int, bool) {
	if fnIdx+1 >= len(toks) || toks[fnIdx+1].Text != "(" {
		return nil, fnIdx, false
	}
	depth := 1
	end := -1
	for j := fnIdx + 2; j < len(toks); j++ {
		if toks[j].Kind == Punct {
			switch toks[j].Text {
			case "(":
				depth++
			case ")":
				depth--
				if depth == 0 {
					end = j
				}
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return nil, fnIdx, false
	}
	return splitTopLevelCommas(toks[fnIdx+2 : end]), end, true
}

func trimNewlines(toks []Token) []Token {
	for len(toks) > 0 && toks[0].Kind == Newline {
		toks = toks[1:]
	}
	for len(toks) > 0 && toks[len(toks)-1].Kind == Newline {
		toks = toks[:len(toks)-1]
	}
	return toks
}

func scanCodeFileCall(toks []Token, fnIdx int) model.ImportRef {
	line := toks[fnIdx].Line
	args, ok := callArgs(toks, fnIdx)
	if !ok || len(args) == 0 {
		return model.ImportRef{Kind: model.ImportElixirResource, Dynamic: true, Line: line}
	}
	if spec, suffix, endIdx, valid := scanStaticPathExpr(args[0], 0); valid && endIdx == len(args[0]) {
		if suffix == "root" && len(args) >= 2 && len(args[1]) == 1 && args[1][0].Kind == Word && args[1][0].Text == "__DIR__" {
			suffix = "rel"
		}
		return model.ImportRef{Kind: model.ImportElixirResource, Spec: spec, Suffix: suffix, Line: line}
	}
	return model.ImportRef{Kind: model.ImportElixirResource, Dynamic: true, Line: line}
}

func scanModuleConcat(toks []Token, fnIdx int, spec string, resolve func(string) string) model.ImportRef {
	line := toks[fnIdx].Line
	args, ok := callArgs(toks, fnIdx)
	if !ok || len(args) == 0 {
		return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: spec, Dynamic: true, Line: line}
	}
	// Flatten single list argument `Module.concat([Foo, Bar])` or 2-arg `Module.concat(Foo, Bar)`.
	var elems [][]Token
	if len(args) == 1 && len(args[0]) >= 2 && args[0][0].Text == "[" && args[0][len(args[0])-1].Text == "]" {
		inner := args[0][1 : len(args[0])-1]
		start, d := 0, 0
		for j, tk := range inner {
			if tk.Kind == Punct {
				switch tk.Text {
				case "(", "[", "{":
					d++
				case ")", "]", "}":
					d--
				case ",":
					if d == 0 {
						elems = append(elems, trimNewlines(inner[start:j]))
						start = j + 1
					}
				}
			}
		}
		if tail := trimNewlines(inner[start:]); len(tail) > 0 {
			elems = append(elems, tail)
		}
	} else {
		elems = args
	}
	var parts []string
	for _, el := range elems {
		if m, end, valid := readModChain(el, 0); valid && end == len(el) {
			if r := resolve(m); r != "" {
				parts = append(parts, r)
				continue
			}
		}
		if len(el) == 1 && el[0].Kind == String && !hasInterpolation(el[0].Text) && el[0].Decoded != "" {
			parts = append(parts, strings.TrimPrefix(el[0].Decoded, "Elixir."))
			continue
		}
		if len(el) == 1 && el[0].Kind == Atom && el[0].Decoded != "" {
			parts = append(parts, strings.TrimPrefix(el[0].Decoded, "Elixir."))
			continue
		}
		// Any non-literal element → dynamic!
		return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: spec, Dynamic: true, Line: line}
	}
	if len(parts) == 0 {
		return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: spec, Dynamic: true, Line: line}
	}
	return model.ImportRef{Kind: model.ImportElixirRef, Spec: strings.Join(parts, "."), Line: line}
}

func scanFileArg(toks []Token, fnIdx, argIdx int, spec string) model.ImportRef {
	line := toks[fnIdx].Line
	args, ok := callOrBareArgs(toks, fnIdx)
	if !ok || len(args) <= argIdx {
		return model.ImportRef{Kind: model.ImportElixirResource, Spec: spec, Dynamic: true, Line: line}
	}
	if p, suffix, endIdx, valid := scanStaticPathExpr(args[argIdx], 0); valid && endIdx == len(args[argIdx]) {
		return model.ImportRef{Kind: model.ImportElixirResource, Spec: p, Suffix: suffix, Line: line}
	}
	return model.ImportRef{Kind: model.ImportElixirResource, Spec: spec, Dynamic: true, Line: line}
}

func scanEmbedTemplates(toks []Token, fnIdx int) (model.ImportRef, bool) {
	line := toks[fnIdx].Line
	args, ok := callOrBareArgs(toks, fnIdx)
	if !ok || len(args) == 0 {
		return model.ImportRef{}, false
	}
	if len(args[0]) != 1 || args[0][0].Kind != String || HasInterpolation(args[0][0].Text) || args[0][0].Decoded == "" {
		return model.ImportRef{Kind: model.ImportElixirResource, Spec: "embed_templates", Dynamic: true, Line: line}, true
	}
	pat := args[0][0].Decoded
	// Check optional keyword `root: "..."` in remaining args.
	for _, a := range args[1:] {
		for j := 0; j+2 < len(a); j++ {
			if a[j].Kind == Word && a[j].Text == "root" && a[j+1].Kind == Punct && a[j+1].Text == ":" {
				v := a[j+2]
				if v.Kind == String && !HasInterpolation(v.Text) && v.Decoded != "" {
					pat = strings.TrimSuffix(v.Decoded, "/") + "/" + strings.TrimPrefix(pat, "/")
				} else {
					return model.ImportRef{Kind: model.ImportElixirResource, Spec: "embed_templates", Dynamic: true, Line: line}, true
				}
			}
		}
	}
	return model.ImportRef{Kind: model.ImportElixirResource, Spec: pat, Suffix: "glob_rel", Line: line}, true
}

func callOrBareArgs(toks []Token, fnIdx int) ([][]Token, bool) {
	if args, ok := callArgs(toks, fnIdx); ok {
		return args, true
	}
	return parenFreeArgs(toks, fnIdx)
}

func parenFreeArgs(toks []Token, fnIdx int) ([][]Token, bool) {
	start := fnIdx + 1
	if start >= len(toks) {
		return nil, false
	}
	// Do not interpret newline, operator, or block closer as paren-free arguments.
	first := toks[start]
	if first.Kind == Newline || (first.Kind == Punct && first.Text != "[" && first.Text != "{" && first.Text != "%" && first.Text != "(" && first.Text != "&") {
		return nil, false
	}
	if first.Kind == Word && (first.Text == "do" || first.Text == "end" || first.Text == "when" || first.Text == "else" || first.Text == "after" || first.Text == "rescue" || first.Text == "catch") {
		return nil, false
	}
	depth := 0
	end := len(toks)
	for j := start; j < len(toks); j++ {
		tk := toks[j]
		if tk.Kind == Punct {
			switch tk.Text {
			case "(", "[", "{":
				depth++
			case ")", "]", "}":
				if depth == 0 {
					end = j
					goto done
				}
				depth--
			case ";", "|>", "->":
				if depth == 0 {
					end = j
					goto done
				}
			}
		}
		if depth == 0 {
			if tk.Kind == Newline && (j == start || toks[j-1].Kind != Punct || toks[j-1].Text != ",") {
				end = j
				goto done
			}
			if tk.Kind == Word && (tk.Text == "do" || tk.Text == "end") {
				end = j
				goto done
			}
		}
	}
done:
	args := splitTopLevelCommas(toks[start:end])
	return args, len(args) > 0
}

func scanApplyCall(toks []Token, fnIdx, beforeCall int, resolve func(string) string) (model.ImportRef, bool) {
	line := toks[fnIdx].Line
	args, ok := callOrBareArgs(toks, fnIdx)
	if !ok {
		return model.ImportRef{}, false
	}
	// Check whether the call is piped (`expr |> apply(:fun, args)` or `expr |> Kernel.apply(:fun, args)`).
	pIdx := beforeCall
	for pIdx >= 0 && toks[pIdx].Kind == Newline {
		pIdx--
	}
	piped := pIdx >= 0 && toks[pIdx].Kind == Punct && toks[pIdx].Text == "|>"
	if piped {
		if len(args) != 2 {
			return model.ImportRef{}, false
		}
		// Inspect token immediately before `|>`: only static single-chain Alias or non-interpolated Atom is static.
		lhsEnd := pIdx - 1
		for lhsEnd >= 0 && toks[lhsEnd].Kind == Newline {
			lhsEnd--
		}
		if lhsEnd >= 0 && toks[lhsEnd].Kind == Atom {
			if HasInterpolation(toks[lhsEnd].Text) {
				return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: "apply", Dynamic: true, Line: line}, true
			}
			if strings.HasPrefix(toks[lhsEnd].Decoded, "Elixir.") {
				mod := strings.TrimPrefix(toks[lhsEnd].Decoded, "Elixir.")
				if mod != "" && keepModRef(mod) {
					return model.ImportRef{Kind: model.ImportElixirRef, Spec: mod, Line: line}, true
				}
			}
			return model.ImportRef{}, false
		}
		if lhsEnd >= 0 && toks[lhsEnd].Kind == Alias {
			lhsStart := lhsEnd
			for lhsStart >= 2 && toks[lhsStart-1].Kind == Punct && toks[lhsStart-1].Text == "." &&
				(toks[lhsStart-2].Kind == Alias || (toks[lhsStart-2].Kind == Word && toks[lhsStart-2].Text == "__MODULE__")) {
				lhsStart -= 2
			}
			if lhsStart == 0 || toks[lhsStart-1].Kind == Newline ||
				(toks[lhsStart-1].Kind == Punct && (toks[lhsStart-1].Text == "=" || toks[lhsStart-1].Text == "(" || toks[lhsStart-1].Text == "[" || toks[lhsStart-1].Text == "," || toks[lhsStart-1].Text == ";" || toks[lhsStart-1].Text == ":" || toks[lhsStart-1].Text == "->")) ||
				(toks[lhsStart-1].Kind == Word && (toks[lhsStart-1].Text == "do" || toks[lhsStart-1].Text == "else")) {
				if m, end, valid := readModChain(toks, lhsStart); valid && end == lhsEnd+1 {
					full := resolve(m)
					if full != "" && keepModRef(full) {
						return model.ImportRef{Kind: model.ImportElixirRef, Spec: full, Line: line}, true
					}
					return model.ImportRef{}, false
				}
			}
		}
		return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: "apply", Dynamic: true, Line: line}, true
	}

	if len(args) != 3 {
		return model.ImportRef{}, false
	}
	// Static module alias: `apply(MyApp.Foo, :bar, [1])` or `apply MyApp.Foo, :bar, [1]`.
	if m, end, valid := readModChain(args[0], 0); valid && end == len(args[0]) {
		full := resolve(m)
		if full != "" && keepModRef(full) {
			return model.ImportRef{Kind: model.ImportElixirRef, Spec: full, Line: line}, true
		}
		return model.ImportRef{}, false
	}
	// Atom first arg: `:Elixir.MyApp.Foo` / `:"Elixir.MyApp.Foo"` is an Elixir module; interpolated atom is dynamic;
	// plain Erlang atom (`:erlang`, `:lists`) is external stdlib.
	if len(args[0]) == 1 && args[0][0].Kind == Atom {
		if HasInterpolation(args[0][0].Text) {
			return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: "apply", Dynamic: true, Line: line}, true
		}
		if strings.HasPrefix(args[0][0].Decoded, "Elixir.") {
			mod := strings.TrimPrefix(args[0][0].Decoded, "Elixir.")
			if mod != "" && keepModRef(mod) {
				return model.ImportRef{Kind: model.ImportElixirRef, Spec: mod, Line: line}, true
			}
		}
		return model.ImportRef{}, false
	}
	// Non-literal module argument → fail closed as dynamic dispatch.
	return model.ImportRef{Kind: model.ImportElixirDynamic, Spec: "apply", Dynamic: true, Line: line}, true
}

func hasInterpolation(raw string) bool {
	return HasInterpolation(raw)
}

func lastSegment(mod string) string {
	if i := strings.LastIndexByte(mod, '.'); i >= 0 {
		return mod[i+1:]
	}
	return mod
}

var stdlibRoots = []string{
	"Access", "Agent", "Any", "Application", "ArgumentError", "ArithmeticError", "Atom",
	"BadArityError", "BadBooleanError", "BadFunctionError", "BadMapError", "BadStructError",
	"Base", "Behaviour", "BitString", "Bitwise", "Calendar", "CaseClauseError", "Code",
	"Collectable", "CompileError", "CondClauseError", "Config", "Date", "DateTime", "Dict",
	"Duration", "DynamicSupervisor", "EEx", "Enum", "Enumerable", "ErlangError", "ExUnit",
	"Exception", "File", "Float", "Function", "FunctionClauseError", "GenEvent", "GenServer",
	"HashDict", "HashSet", "IEx", "IO", "Inspect", "Integer", "JSON", "Kernel", "KeyError",
	"Keyword", "List", "Logger", "Macro", "Map", "MapSet", "MatchError",
	"MismatchedDelimiterError", "MissingTerminatorError", "Mix", "Module", "NaiveDateTime",
	"Node", "OptionParser", "PartitionSupervisor", "Path", "Port", "Process", "Protocol",
	"Range", "Record", "Regex", "Registry", "RuntimeError", "Set", "Stream", "String",
	"StringIO", "Supervisor", "SyntaxError", "System", "SystemLimitError", "Task", "Time",
	"TokenMissingError", "TryClauseError", "Tuple", "URI", "UndefinedFunctionError",
	"UnicodeConversionError", "Version", "WithClauseError",
}

func isStdlibModule(mod string) bool {
	root, _, _ := strings.Cut(mod, ".")
	_, ok := slices.BinarySearch(stdlibRoots, root)
	return ok
}

// IsStdlibModule reports whether mod lies under a standard-library namespace (Enum, Mix, Logger...). A reference to such a
// module that no project of the repository defines is not an unresolved import: it is the standard library.
func IsStdlibModule(mod string) bool { return isStdlibModule(mod) }

// keepModRef reports whether a reference to mod is worth reporting. A bare standard-library root (Enum, Logger, Mix) is
// never a repository module and is dropped here; a longer name under a standard-library root (Mix.Tasks.MyApp.Seed,
// Inspect.MyStruct) may be defined in the repository, so it is kept and the ecosystem decides.
func keepModRef(mod string) bool {
	return mod != "" && !(isStdlibModule(mod) && !strings.Contains(mod, "."))
}

// dynamicReceiverCall reports whether toks[i] is the function name of a remote call on a runtime value: `mod.run()`,
// `impl().call(x)`, `@adapter.call()`, `opts[:mod].f()`. It returns a short text for the receiver. A module alias
// (`Foo.run()`), `__MODULE__` and an Erlang module atom (`:crypto.hash()`) are static receivers and do not count; nor
// does a call without parentheses (`user.name` is field access).
func dynamicReceiverCall(toks []Token, i int) (string, bool) {
	if i < 2 || i+1 >= len(toks) {
		return "", false
	}
	if toks[i-1].Kind != Punct || toks[i-1].Text != "." || toks[i+1].Kind != Punct || toks[i+1].Text != "(" {
		return "", false
	}
	r := toks[i-2]
	switch r.Kind {
	case Word:
		switch r.Text {
		case "__MODULE__", "__ENV__", "__CALLER__", "__DIR__", "__STACKTRACE__", "true", "false", "nil", "do", "end", "fn":
			return "", false
		}
		return r.Text, true
	case Attr:
		return "@" + r.Decoded, true
	case Punct:
		switch r.Text {
		case ")":
			return "(...)", true
		case "]":
			return "[...]", true
		}
	}
	return "", false
}
