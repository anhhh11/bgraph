package jvm

import (
	"slices"
	"strings"

	"github.com/qxbao/bgraph/internal/model"
)

// ScanScala extracts package declarations, imports, top-level types, and static path-like string literals from a Scala 2/3 file.
func ScanScala(src []byte) model.ScanResult {
	rawToks, lits, ok := LexScala(src)
	if !ok {
		return model.ScanResult{Uncertain: true, UncertainReason: "unterminated comment or string literal"}
	}
	// Keep statement boundaries (TokNL and ';') while parsing packages, imports and declarations.
	var pkgs, types []string
	var imports []model.ImportRef
	addPkg := func(p string) {
		if p != "" && !slices.Contains(pkgs, p) {
			pkgs = append(pkgs, p)
		}
	}
	addType := func(pkg, name string) {
		if name == "" {
			return
		}
		q := name
		if pkg != "" {
			q = pkg + "." + name
		}
		if !slices.Contains(types, q) {
			types = append(types, q)
		}
	}
	addImport := func(spec, suffix string, line int) {
		spec = strings.TrimPrefix(spec, "_root_.")
		spec = strings.Trim(spec, ".")
		if spec == "" {
			return
		}
		ref := model.ImportRef{Spec: spec, Suffix: suffix, Kind: model.ImportStatic, Line: line}
		if !slices.Contains(imports, ref) {
			imports = append(imports, ref)
		}
	}

	type pkgFrame struct {
		pkg   string
		depth int
	}
	basePkg := ""
	var frames []pkgFrame
	curPkg := func() string {
		if len(frames) > 0 {
			return frames[len(frames)-1].pkg
		}
		return basePkg
	}
	curPkgDepth := func() int {
		if len(frames) > 0 {
			return frames[len(frames)-1].depth
		}
		return 0
	}

	depth := 0
	parenDepth := 0
	for i := 0; i < len(rawToks); i++ {
		t := rawToks[i]
		if t.Kind == TokPunct {
			switch t.Text {
			case "{":
				depth++
				continue
			case "}":
				for len(frames) > 0 && frames[len(frames)-1].depth == depth {
					frames = frames[:len(frames)-1]
				}
				if depth > 0 {
					depth--
				}
				continue
			case "(", "[":
				parenDepth++
				continue
			case ")", "]":
				if parenDepth > 0 {
					parenDepth--
				}
				continue
			}
		}
		if t.Kind != TokIdent || t.Quoted {
			continue
		}

		switch t.Text {
		case "package":
			if parenDepth > 0 || depth != curPkgDepth() {
				continue
			}
			j := skipNL(rawToks, i+1)
			// `package object foo`
			if j < len(rawToks) && rawToks[j].Kind == TokIdent && !rawToks[j].Quoted && rawToks[j].Text == "object" {
				k := skipNL(rawToks, j+1)
				if k < len(rawToks) && rawToks[k].Kind == TokIdent {
					po := joinDotted(curPkg(), rawToks[k].Text)
					addPkg(po)
					addType(po, "package")
					i = k
				}
				continue
			}
			p, next, okP := parseDottedIdent(rawToks, j)
			if !okP {
				continue
			}
			full := joinDotted(curPkg(), strings.TrimPrefix(p, "_root_."))
			if strings.HasPrefix(p, "_root_.") {
				full = strings.TrimPrefix(p, "_root_.")
			}
			addPkg(full)
			k := skipNL(rawToks, next)
			if k < len(rawToks) && rawToks[k].Kind == TokPunct && rawToks[k].Text == "{" {
				depth++
				frames = append(frames, pkgFrame{pkg: full, depth: depth})
				i = k
			} else {
				if k < len(rawToks) && rawToks[k].Kind == TokPunct && rawToks[k].Text == ":" {
					k++
				}
				basePkg = full
				if len(frames) > 0 {
					frames[len(frames)-1].pkg = full
				}
				i = next - 1
			}

		case "import":
			if parenDepth > 0 {
				continue
			}
			line := t.Line
			j := i + 1
			// Scala 3 `export a.b.*` is handled below too; here parse comma-separated import clauses.
			j = parseScalaImportClauses(rawToks, j, line, addImport)
			if j > i {
				i = j - 1
			}

		case "export":
			if parenDepth > 0 {
				continue
			}
			line := t.Line
			j := parseScalaImportClauses(rawToks, i+1, line, addImport)
			if j > i {
				i = j - 1
			}

		case "class", "trait", "object", "enum", "type":
			if parenDepth > 0 || depth != curPkgDepth() {
				continue
			}
			if p := prevNonNL(rawToks, i); p >= 0 {
				// Ignore singleton types (`Foo.type`) and `package object` (handled in `case "package":`).
				if rawToks[p].Kind == TokPunct && rawToks[p].Text == "." {
					continue
				}
				if rawToks[p].Kind == TokIdent && !rawToks[p].Quoted && rawToks[p].Text == "package" {
					continue
				}
			}
			j := skipNL(rawToks, i+1)
			if j < len(rawToks) && rawToks[j].Kind == TokIdent {
				addPkg(curPkg())
				addType(curPkg(), rawToks[j].Text)
				i = j
			}

		case "def", "val", "given", "extension":
			// Scala 3 top-level definitions belong to the file's package.
			if parenDepth == 0 && depth == curPkgDepth() {
				addPkg(curPkg())
			}
		}
	}

	return model.ScanResult{
		Imports: imports,
		JVM: &model.JVMScan{
			Packages: pkgs,
			Types:    types,
			Strings:  lits,
		},
	}
}

func parseScalaImportClauses(toks []Token, i int, line int, add func(spec, suffix string, line int)) int {
	for i < len(toks) {
		i = skipNL(toks, i)
		i = parseOneScalaImport(toks, i, "", line, add)
		// Comma at the same level starts another import clause (`import a.Foo, b.Bar`).
		if i < len(toks) && toks[i].Kind == TokPunct && toks[i].Text == "," {
			i++
			continue
		}
		break
	}
	return i
}

func parseOneScalaImport(toks []Token, i int, prefix string, line int, add func(spec, suffix string, line int)) int {
	for i < len(toks) {
		t := toks[i]
		if t.Kind == TokNL || (t.Kind == TokPunct && (t.Text == ";" || t.Text == "}" || t.Text == ",")) {
			if prefix != "" {
				add(prefix, "", line)
			}
			return i
		}
		// Wildcard `._` (Scala 2) or `.*` (Scala 3)
		if (t.Kind == TokIdent && !t.Quoted && t.Text == "_") || (t.Kind == TokPunct && t.Text == "*") {
			if prefix != "" {
				add(prefix, "*", line)
			}
			return i + 1
		}
		// Scala 3 `import a.b.given`
		if t.Kind == TokIdent && !t.Quoted && t.Text == "given" {
			if prefix != "" {
				add(prefix, "*", line)
			}
			j := i + 1
			if j < len(toks) && toks[j].Kind == TokIdent {
				add(joinDotted(prefix, toks[j].Text), "", line)
				j++
			}
			return j
		}
		// Braced selector list: `import a.b.{Foo, Bar => Baz, given, _}`
		if t.Kind == TokPunct && t.Text == "{" {
			j := i + 1
			for j < len(toks) {
				j = skipNL(toks, j)
				if j >= len(toks) {
					return j
				}
				if toks[j].Kind == TokPunct && toks[j].Text == "}" {
					return j + 1
				}
				j = parseScalaSelector(toks, j, prefix, line, add)
				j = skipNL(toks, j)
				if j < len(toks) && toks[j].Kind == TokPunct && toks[j].Text == "," {
					j++
				}
			}
			return j
		}
		if t.Kind != TokIdent {
			if prefix != "" {
				add(prefix, "", line)
			}
			return i
		}
		seg := t.Text
		i++
		// Scala 3 top-level rename without braces: `import a.b.Foo as Bar`
		if i+1 < len(toks) && toks[i].Kind == TokIdent && !toks[i].Quoted && toks[i].Text == "as" &&
			(toks[i+1].Kind == TokIdent || (toks[i+1].Kind == TokPunct && toks[i+1].Text == "*")) {
			if toks[i+1].Text == "_" {
				add(prefix, "*", line)
			} else {
				add(joinDotted(prefix, seg), "", line)
			}
			return i + 2
		}
		prefix = joinDotted(prefix, seg)
		if i < len(toks) && toks[i].Kind == TokPunct && toks[i].Text == "." {
			i++
			i = skipNL(toks, i)
			continue
		}
		add(prefix, "", line)
		return i
	}
	if prefix != "" {
		add(prefix, "", line)
	}
	return i
}

func parseScalaSelector(toks []Token, j int, prefix string, line int, add func(spec, suffix string, line int)) int {
	j = skipNL(toks, j)
	if j >= len(toks) {
		return j
	}
	t := toks[j]
	if (t.Kind == TokIdent && !t.Quoted && (t.Text == "_" || t.Text == "given")) || (t.Kind == TokPunct && t.Text == "*") {
		add(prefix, "*", line)
		j++
		// `given SomeType` selector: skip until `,` or `}` while recording simple type name if present.
		if t.Text == "given" && j < len(toks) && toks[j].Kind == TokIdent {
			add(joinDotted(prefix, toks[j].Text), "", line)
		}
		for j < len(toks) && !(toks[j].Kind == TokPunct && (toks[j].Text == "," || toks[j].Text == "}")) {
			j++
		}
		return j
	}
	if t.Kind != TokIdent {
		return j + 1
	}
	// Nested selector path in Scala 3 (`import a.{b.C, d.{E, F}}`) or rename (`Foo => Bar` / `Foo as Bar` / `Foo => _`).
	name := t.Text
	k := skipNL(toks, j+1)
	if k < len(toks) && toks[k].Kind == TokPunct && toks[k].Text == "." {
		return parseOneScalaImport(toks, skipNL(toks, k+1), joinDotted(prefix, name), line, add)
	}
	if k < len(toks) && ((toks[k].Kind == TokPunct && toks[k].Text == "=>") || (toks[k].Kind == TokIdent && !toks[k].Quoted && toks[k].Text == "as")) {
		m := skipNL(toks, k+1)
		if m < len(toks) && toks[m].Kind == TokIdent && !toks[m].Quoted && toks[m].Text == "_" {
			add(prefix, "*", line)
			return m + 1
		}
		add(joinDotted(prefix, name), "", line)
		if m < len(toks) {
			return m + 1
		}
		return m
	}
	add(joinDotted(prefix, name), "", line)
	return j + 1
}

// ScanGroovy extracts package declarations, imports (including `import static`), declared types, Spock specification markers,
// and static path-like string literals from a Groovy source file.
func ScanGroovy(src []byte) model.ScanResult {
	rawToks, lits, ok := LexGroovy(src)
	if !ok {
		return model.ScanResult{Uncertain: true, UncertainReason: "unterminated comment or string literal"}
	}
	var pkgs, types []string
	var imports []model.ImportRef
	spockImported := false
	spockSpec := false

	addPkg := func(p string) {
		if p != "" && !slices.Contains(pkgs, p) {
			pkgs = append(pkgs, p)
		}
	}
	addType := func(pkg, name string) {
		if name == "" {
			return
		}
		q := name
		if pkg != "" {
			q = pkg + "." + name
		}
		if !slices.Contains(types, q) {
			types = append(types, q)
		}
	}
	addImport := func(spec, suffix string, line int) {
		spec = strings.Trim(spec, ".")
		if spec == "" {
			return
		}
		if spec == "spock.lang.Specification" || (spec == "spock.lang" && suffix == "*") {
			spockImported = true
		}
		ref := model.ImportRef{Spec: spec, Suffix: suffix, Kind: model.ImportStatic, Line: line}
		if !slices.Contains(imports, ref) {
			imports = append(imports, ref)
		}
	}

	curPkg := ""
	depth := 0
	parenDepth := 0
	for i := 0; i < len(rawToks); i++ {
		t := rawToks[i]
		if t.Kind == TokPunct {
			switch t.Text {
			case "{":
				depth++
				continue
			case "}":
				if depth > 0 {
					depth--
				}
				continue
			case "(", "[":
				parenDepth++
				continue
			case ")", "]":
				if parenDepth > 0 {
					parenDepth--
				}
				continue
			}
		}
		if t.Kind != TokIdent {
			continue
		}

		switch t.Text {
		case "package":
			if depth == 0 && parenDepth == 0 && curPkg == "" {
				p, next, okP := parseDottedIdent(rawToks, skipNL(rawToks, i+1))
				if okP {
					curPkg = p
					addPkg(curPkg)
					i = next - 1
				}
			}

		case "import":
			if parenDepth > 0 {
				continue
			}
			line := t.Line
			j := skipNL(rawToks, i+1)
			isStatic := false
			if j < len(rawToks) && rawToks[j].Kind == TokIdent && rawToks[j].Text == "static" {
				isStatic = true
				j = skipNL(rawToks, j+1)
			}
			spec, wildcard, next := parseGroovyImportPath(rawToks, j)
			if spec != "" {
				if isStatic {
					if wildcard {
						// `import static a.b.Foo.*` -> Foo is the owning type; also record package wildcard if Foo is a package.
						addImport(spec, "", line)
						if dot := strings.LastIndexByte(spec, '.'); dot > 0 {
							addImport(spec[:dot], "*", line)
						}
					} else {
						// `import static a.b.Foo.bar` -> strip member name to get owning type `a.b.Foo` (plus keep full spec).
						if dot := strings.LastIndexByte(spec, '.'); dot > 0 {
							addImport(spec[:dot], "", line)
						}
						addImport(spec, "", line)
					}
				} else if wildcard {
					addImport(spec, "*", line)
				} else {
					addImport(spec, "", line)
				}
			}
			// Optional `as Alias`
			k := skipNL(rawToks, next)
			if k+1 < len(rawToks) && rawToks[k].Kind == TokIdent && rawToks[k].Text == "as" && rawToks[k+1].Kind == TokIdent {
				next = k + 2
			}
			if next > i {
				i = next - 1
			}

		case "class", "interface", "trait", "enum":
			if depth != 0 || parenDepth != 0 {
				continue
			}
			if p := prevNonNL(rawToks, i); p >= 0 && rawToks[p].Kind == TokPunct && rawToks[p].Text == "." {
				continue // Ignore `Foo.class` class literals in Groovy scripts.
			}
			j := skipNL(rawToks, i+1)
			if j >= len(rawToks) || rawToks[j].Kind != TokIdent {
				continue
			}
			typeName := rawToks[j].Text
			addPkg(curPkg)
			addType(curPkg, typeName)
			// Check `extends ...` before `{` to detect Spock specifications.
			k := j + 1
			for k < len(rawToks) && !(rawToks[k].Kind == TokPunct && rawToks[k].Text == "{") {
				if rawToks[k].Kind == TokIdent && rawToks[k].Text == "extends" {
					sup, nextSup, okSup := parseDottedIdent(rawToks, skipNL(rawToks, k+1))
					if okSup {
						if sup == "Specification" || sup == "spock.lang.Specification" ||
							(spockImported && (strings.HasSuffix(sup, "Spec") || strings.HasSuffix(sup, "Specification"))) ||
							(strings.HasSuffix(typeName, "Spec") && strings.HasSuffix(sup, "Spec")) {
							spockSpec = true
						}
						k = nextSup
						continue
					}
				}
				k++
			}
			i = j
		}
	}

	return model.ScanResult{
		Imports: imports,
		JVM: &model.JVMScan{
			Packages:  pkgs,
			Types:     types,
			Strings:   lits,
			SpockSpec: spockSpec,
		},
	}
}

func skipNL(toks []Token, i int) int {
	for i < len(toks) && toks[i].Kind == TokNL {
		i++
	}
	return i
}

func prevNonNL(toks []Token, i int) int {
	for j := i - 1; j >= 0; j-- {
		if toks[j].Kind != TokNL {
			return j
		}
	}
	return -1
}

func joinDotted(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	default:
		return a + "." + b
	}
}

func parseDottedIdent(toks []Token, i int) (string, int, bool) {
	if i >= len(toks) || toks[i].Kind != TokIdent {
		return "", i, false
	}
	var b strings.Builder
	b.WriteString(toks[i].Text)
	j := i + 1
	for j+1 < len(toks) && toks[j].Kind == TokPunct && toks[j].Text == "." {
		k := skipNL(toks, j+1)
		if k >= len(toks) || toks[k].Kind != TokIdent {
			break
		}
		b.WriteByte('.')
		b.WriteString(toks[k].Text)
		j = k + 1
	}
	return b.String(), j, true
}

func parseGroovyImportPath(toks []Token, i int) (spec string, wildcard bool, next int) {
	if i >= len(toks) || toks[i].Kind != TokIdent {
		return "", false, i
	}
	var b strings.Builder
	b.WriteString(toks[i].Text)
	j := i + 1
	for j < len(toks) && toks[j].Kind == TokPunct && toks[j].Text == "." {
		k := skipNL(toks, j+1)
		if k >= len(toks) {
			break
		}
		if toks[k].Kind == TokPunct && toks[k].Text == "*" {
			return b.String(), true, k + 1
		}
		if toks[k].Kind != TokIdent {
			break
		}
		b.WriteByte('.')
		b.WriteString(toks[k].Text)
		j = k + 1
	}
	return b.String(), false, j
}
