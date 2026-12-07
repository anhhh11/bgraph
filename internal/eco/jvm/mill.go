package jvm

import (
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/model"
	jvmscan "github.com/qxbao/bgraph/internal/scan/jvm"
	"github.com/qxbao/bgraph/internal/tree"
)

// millMod is one module discovered in a Mill build (`object core extends ScalaModule { ... }`).
type millMod struct {
	path     string   // "core" or "foo.bar"
	dir      string   // repo-relative module directory
	deps     []string // raw moduleDeps references
	testObjs []string // names of the nested test objects (`object test extends ScalaTests`, `object it ...`), in source order
	unplaced bool
}

// millBuild is one Mill build (`build.mill`, `build.mill.scala` or `build.sc`).
type millBuild struct {
	dir        string
	rootFile   string
	extraFiles []string // package.mill, *.mill, .mill-version, mill, millw
	mods       map[string]*millMod
	order      []*millMod
	dynamic    []string
}

type millModel struct {
	t      tree.Tree
	builds []*millBuild
	byDir  map[string]*millBuild
}

func skipMillPath(p string) bool {
	if skipFile(p) {
		return true
	}
	for _, seg := range []string{"out", "target", ".bsp", ".bloop", ".metals"} {
		if hasPathSeg(p, seg) {
			return true
		}
	}
	return false
}

func isMillRootScript(t tree.Tree, p string) bool {
	base := path.Base(p)
	if base == "build.mill" || base == "build.mill.scala" {
		return true
	}
	if base != "build.sc" {
		return false
	}
	dir := path.Dir(p)
	for _, marker := range []string{".mill-version", ".config/mill-version", "mill", "millw", "mill.bat"} {
		if t.Has(path.Join(dir, marker)) {
			return true
		}
	}
	raw, err := t.Read(p)
	if err != nil {
		return true // unreadable build.sc: treat as Mill fail-closed
	}
	s := string(raw)
	return strings.Contains(s, "mill") || strings.Contains(s, "ScalaModule") || strings.Contains(s, "JavaModule") || strings.Contains(s, "KotlinModule")
}

func loadMill(t tree.Tree) *millModel {
	m := &millModel{t: t, byDir: map[string]*millBuild{}}
	if t == nil {
		return m
	}
	hasAny := func(p string) bool { return t.Has(p) }
	var roots []string
	for _, p := range t.Files() {
		base := path.Base(p)
		if base != "build.mill" && base != "build.mill.scala" && base != "build.sc" {
			continue
		}
		if skipMillPath(p) || underAllSrc(p, hasAny) {
			continue
		}
		if isMillRootScript(t, p) {
			roots = append(roots, p)
		}
	}
	if len(roots) == 0 {
		return m
	}
	sort.Strings(roots)
	for _, rf := range roots {
		dir := path.Dir(rf)
		if _, dup := m.byDir[dir]; dup {
			continue
		}
		// Skip nested build.sc if an enclosing directory is already a Mill build.
		hasParent := false
		for _, prev := range m.builds {
			if eco.Within(dir, prev.dir) {
				hasParent = true
				break
			}
		}
		if hasParent {
			continue
		}
		mb := &millBuild{dir: dir, rootFile: rf, mods: map[string]*millMod{}}
		m.byDir[dir] = mb
		m.builds = append(m.builds, mb)
	}

	for _, p := range t.Files() {
		if !maybeMillClassifyPath(p) || skipMillPath(p) {
			continue
		}
		mb := m.rootAbove(path.Dir(p))
		if mb == nil || p == mb.rootFile {
			continue
		}
		base := path.Base(p)
		rel := p
		if mb.dir != "." {
			rel = strings.TrimPrefix(p, mb.dir+"/")
		}
		if base == "package.mill" || base == "package.mill.scala" || strings.HasSuffix(base, ".mill") || strings.HasSuffix(base, ".mill.scala") {
			mb.extraFiles = append(mb.extraFiles, p)
			mb.dynamic = append(mb.dynamic, "multi-file Mill script "+rel)
		} else if isMillGlobalConfig(rel) {
			mb.extraFiles = append(mb.extraFiles, p)
		}
	}

	for _, mb := range m.builds {
		m.parseMillBuild(mb)
	}
	return m
}

func (m *millModel) rootAbove(dir string) *millBuild {
	var best *millBuild
	for _, mb := range m.builds {
		if eco.Within(dir, mb.dir) && (best == nil || len(mb.dir) > len(best.dir)) {
			best = mb
		}
	}
	return best
}

func (m *millModel) parseMillBuild(mb *millBuild) {
	raw, err := m.t.Read(mb.rootFile)
	if err != nil {
		mb.dynamic = append(mb.dynamic, mb.rootFile+" is unreadable")
		return
	}
	rawToks, _, ok := jvmscan.LexScala(raw)
	if !ok {
		mb.dynamic = append(mb.dynamic, mb.rootFile+" cannot be tokenized")
		return
	}
	toks := compactSbtTokens(rawToks)
	// Detect $file imports, Cross[...] modules, or custom millSourcePath overrides -> mark dynamic (fail-closed).
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.Kind == jvmscan.TokIdent && !t.Quoted {
			if strings.HasPrefix(t.Text, "$file") || t.Text == "Cross" || t.Text == "millSourcePath" {
				mb.dynamic = append(mb.dynamic, t.Text+" in "+mb.rootFile)
			}
		}
	}
	traits := scanMillTraits(mb, toks)
	parseMillObjects(mb, traits, toks, 0, len(toks), "")
	sort.Slice(mb.order, func(i, j int) bool { return mb.order[i].path < mb.order[j].path })
	for _, mod := range mb.order {
		if mod.unplaced {
			mb.dynamic = append(mb.dynamic, "non-literal moduleDeps on "+mod.path)
		}
		for _, d := range mod.deps {
			if mb.resolveDep(mod.path, d) == nil {
				mod.unplaced = true
				mb.dynamic = append(mb.dynamic, "unresolved Mill moduleDeps "+d)
			}
		}
	}
	mb.dynamic = slices.Compact(mb.dynamic)
}

type millTraitInfo struct {
	parents      []string
	isModule     bool
	isTest       bool
	deps         []string
	unplaced     bool
	hasSubObject bool
}

func scanMillTraits(mb *millBuild, toks []jvmscan.Token) map[string]*millTraitInfo {
	traits := map[string]*millTraitInfo{}
	depth := 0
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if isSbtPunct(t, "{") {
			depth++
			continue
		}
		if isSbtPunct(t, "}") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || !isSbtIdent(t, "trait") || i+1 >= len(toks) || toks[i+1].Kind != jvmscan.TokIdent {
			continue
		}
		name := toks[i+1].Text
		braceOpen, headerEnd := scanMillHeaderEnd(toks, i+2, len(toks))
		header := toks[i+2 : headerEnd]
		if headerMentionsRootModule(header) {
			mb.dynamic = append(mb.dynamic, "RootModule on trait "+name+" in "+mb.rootFile)
		}
		if braceOpen < 0 {
			if headerHasColon(header) {
				mb.dynamic = append(mb.dynamic, "braceless trait "+name+" in "+mb.rootFile)
			} else if headerContainsExtends(header) {
				traits[name] = &millTraitInfo{
					parents:  headerBaseTraits(header),
					isModule: headerMentionsModule(header),
					isTest:   headerMentionsTests(header),
				}
			}
			if headerEnd > i+1 {
				i = headerEnd - 1
			}
			continue
		}
		braceClose := matchBrace(toks, braceOpen, len(toks))
		if braceClose < 0 {
			mb.dynamic = append(mb.dynamic, "unclosed trait "+name)
			return traits
		}
		body := toks[braceOpen+1 : braceClose]
		deps, unplaced := parseMillModuleDeps(body)
		traits[name] = &millTraitInfo{
			parents:      headerBaseTraits(header),
			isModule:     headerMentionsModule(header),
			isTest:       headerMentionsTests(header),
			deps:         deps,
			unplaced:     unplaced,
			hasSubObject: traitBodyHasSubModule(body),
		}
		i = braceClose
	}

	// Propagate module/test kind and inherited moduleDeps across trait hierarchies.
	for iter := 0; iter < len(traits)+1; iter++ {
		changed := false
		for _, tr := range traits {
			for _, p := range tr.parents {
				pt := traits[p]
				if pt == nil {
					continue
				}
				if pt.isModule && !tr.isModule {
					tr.isModule = true
					changed = true
				}
				if pt.isTest && !tr.isTest {
					tr.isTest = true
					changed = true
				}
				if pt.unplaced && !tr.unplaced {
					tr.unplaced = true
					changed = true
				}
				if pt.hasSubObject && !tr.hasSubObject {
					tr.hasSubObject = true
					changed = true
				}
				for _, d := range pt.deps {
					if !slices.Contains(tr.deps, d) {
						tr.deps = append(tr.deps, d)
						changed = true
					}
				}
			}
		}
		if !changed {
			break
		}
	}
	return traits
}

func traitBodyHasSubModule(body []jvmscan.Token) bool {
	depth := 0
	for i := 0; i < len(body); i++ {
		if isSbtPunct(body[i], "{") {
			depth++
			continue
		}
		if isSbtPunct(body[i], "}") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth == 0 && isSbtIdent(body[i], "object") && i+1 < len(body) && body[i+1].Kind == jvmscan.TokIdent {
			name := body[i+1].Text
			if name != "test" && name != "it" {
				return true
			}
		}
	}
	return false
}

func scanMillHeaderEnd(toks []jvmscan.Token, from, end int) (braceOpen, headerEnd int) {
	pDepth := 0
	for j := from; j < end; j++ {
		if isSbtPunct(toks[j], "(") || isSbtPunct(toks[j], "[") {
			pDepth++
		} else if isSbtPunct(toks[j], ")") || isSbtPunct(toks[j], "]") {
			if pDepth > 0 {
				pDepth--
			}
		} else if pDepth == 0 && isSbtPunct(toks[j], "{") {
			return j, j
		} else if pDepth == 0 && isMillMemberBoundary(toks[j]) {
			return -1, j
		}
	}
	return -1, end
}

func isMillMemberBoundary(t jvmscan.Token) bool {
	if isSbtPunct(t, ";") || isSbtPunct(t, "@") {
		return true
	}
	if t.Kind != jvmscan.TokIdent || t.Quoted {
		return false
	}
	switch t.Text {
	case "object", "trait", "class", "def", "val", "var", "lazy", "override", "private", "protected", "final", "type", "import":
		return true
	}
	return false
}

func parseMillObjects(mb *millBuild, traits map[string]*millTraitInfo, toks []jvmscan.Token, start, end int, prefix string) {
	depth := 0
	for i := start; i < end; i++ {
		t := toks[i]
		if isSbtPunct(t, "{") {
			depth++
			continue
		}
		if isSbtPunct(t, "}") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || !isSbtIdent(t, "object") || i+1 >= end || toks[i+1].Kind != jvmscan.TokIdent {
			continue
		}
		objName := toks[i+1].Text
		braceOpen, headerEnd := scanMillHeaderEnd(toks, i+2, end)
		header := toks[i+2 : headerEnd]
		if headerMentionsRootModule(header) {
			mb.dynamic = append(mb.dynamic, "RootModule on "+objName+" in "+mb.rootFile)
		}
		var body []jvmscan.Token
		nextIdx := i + 1
		if braceOpen < 0 {
			if headerEnd > nextIdx {
				nextIdx = headerEnd - 1
			}
			if headerHasColon(header) {
				mb.dynamic = append(mb.dynamic, "braceless object "+objName+" in "+mb.rootFile)
				i = nextIdx
				continue
			}
		} else {
			braceClose := matchBrace(toks, braceOpen, end)
			if braceClose < 0 {
				mb.dynamic = append(mb.dynamic, "unclosed object "+objName)
				return
			}
			body = toks[braceOpen+1 : braceClose]
			nextIdx = braceClose
		}

		tMod, tTest, tDeps, tUnplaced, tSubObj := classifyMillHeader(header, traits)
		isTestObj := objName == "test" || objName == "it" || tTest
		if isTestObj {
			if prefix == "" {
				mb.dynamic = append(mb.dynamic, "top-level test object "+objName+" in "+mb.rootFile)
			} else if parent := mb.mods[prefix]; parent != nil {
				if !slices.Contains(parent.testObjs, objName) {
					parent.testObjs = append(parent.testObjs, objName)
				}
				bDeps, bUnplaced := parseMillModuleDeps(body)
				parent.deps = append(parent.deps, tDeps...)
				parent.deps = append(parent.deps, bDeps...)
				if tUnplaced || bUnplaced {
					parent.unplaced = true
				}
			} else {
				mb.dynamic = append(mb.dynamic, "orphan test object "+prefix+"."+objName+" in "+mb.rootFile)
			}
		} else {
			modPath := objName
			if prefix != "" {
				modPath = prefix + "." + objName
			}
			if tMod {
				if tSubObj {
					mb.dynamic = append(mb.dynamic, "trait with nested object on "+modPath+" in "+mb.rootFile)
				}
				modDir := path.Join(mb.dir, strings.ReplaceAll(modPath, ".", "/"))
				deps, unplaced := parseMillModuleDeps(body)
				mod := &millMod{
					path:     modPath,
					dir:      modDir,
					deps:     append(slices.Clone(tDeps), deps...),
					unplaced: tUnplaced || unplaced,
				}
				mb.mods[modPath] = mod
				mb.order = append(mb.order, mod)
			} else if headerContainsExtends(header) {
				mb.dynamic = append(mb.dynamic, "unrecognized base trait on object "+modPath+" in "+mb.rootFile)
			}
			if braceOpen >= 0 {
				parseMillObjects(mb, traits, toks, braceOpen+1, nextIdx, modPath)
			}
		}
		i = nextIdx
	}
}

func classifyMillHeader(header []jvmscan.Token, traits map[string]*millTraitInfo) (isMod, isTest bool, deps []string, unplaced, hasSubObj bool) {
	isMod = headerMentionsModule(header)
	isTest = headerMentionsTests(header)
	for _, b := range headerBaseTraits(header) {
		if tr := traits[b]; tr != nil {
			if tr.isModule {
				isMod = true
			}
			if tr.isTest {
				isTest = true
			}
			if tr.unplaced {
				unplaced = true
			}
			if tr.hasSubObject {
				hasSubObj = true
			}
			deps = append(deps, tr.deps...)
		}
	}
	return
}

func headerContainsExtends(header []jvmscan.Token) bool {
	return slices.ContainsFunc(header, func(t jvmscan.Token) bool { return isSbtIdent(t, "extends") })
}

func headerHasColon(header []jvmscan.Token) bool {
	pDepth := 0
	for _, t := range header {
		if isSbtPunct(t, "(") || isSbtPunct(t, "[") {
			pDepth++
		} else if isSbtPunct(t, ")") || isSbtPunct(t, "]") {
			if pDepth > 0 {
				pDepth--
			}
		} else if pDepth == 0 && isSbtPunct(t, ":") {
			return true
		}
	}
	return false
}

func headerMentionsRootModule(header []jvmscan.Token) bool {
	for _, t := range header {
		if t.Kind == jvmscan.TokIdent && strings.HasSuffix(t.Text, "RootModule") {
			return true
		}
	}
	return false
}

func headerBaseTraits(header []jvmscan.Token) []string {
	var out []string
	pDepth := 0
	afterExt := false
	for i := 0; i < len(header); i++ {
		t := header[i]
		if isSbtPunct(t, "(") || isSbtPunct(t, "[") {
			pDepth++
			continue
		}
		if isSbtPunct(t, ")") || isSbtPunct(t, "]") {
			if pDepth > 0 {
				pDepth--
			}
			continue
		}
		if pDepth != 0 {
			continue
		}
		if isSbtIdent(t, "extends") {
			afterExt = true
			continue
		}
		if !afterExt || isSbtIdent(t, "with") || isSbtPunct(t, ",") {
			continue
		}
		if t.Kind == jvmscan.TokIdent {
			last := t.Text
			for i+2 < len(header) && isSbtPunct(header[i+1], ".") && header[i+2].Kind == jvmscan.TokIdent {
				i += 2
				last = header[i].Text
			}
			out = append(out, last)
		}
	}
	return out
}

func headerMentionsModule(header []jvmscan.Token) bool {
	for _, t := range header {
		if t.Kind == jvmscan.TokIdent && (strings.HasSuffix(t.Text, "Module") || t.Text == "Module") &&
			!strings.Contains(t.Text, "Test") && !strings.HasSuffix(t.Text, "RootModule") {
			return true
		}
	}
	return false
}

func headerMentionsTests(header []jvmscan.Token) bool {
	for _, t := range header {
		if t.Kind == jvmscan.TokIdent && (strings.HasSuffix(t.Text, "Tests") || strings.Contains(t.Text, "TestModule")) {
			return true
		}
	}
	return false
}

func isMillModuleDepsName(t jvmscan.Token) bool {
	return isSbtIdent(t, "moduleDeps") || isSbtIdent(t, "compileModuleDeps") || isSbtIdent(t, "runModuleDeps")
}

func parseMillModuleDeps(body []jvmscan.Token) (deps []string, unplaced bool) {
	depth := 0
	for i := 0; i < len(body); i++ {
		t := body[i]
		if isSbtPunct(t, "{") {
			depth++
			continue
		}
		if isSbtPunct(t, "}") {
			if depth > 0 {
				depth--
			}
			continue
		}
		if depth != 0 || !isMillModuleDepsName(t) {
			continue
		}
		if i > 0 && isSbtPunct(body[i-1], ".") {
			continue
		}
		// Scan `def moduleDeps [: Seq[JavaModule]] = Seq(core, common.util)` (or `super.moduleDeps ++ Seq(...)`).
		j := i + 1
		if j+1 < len(body) && isSbtPunct(body[j], "(") && isSbtPunct(body[j+1], ")") {
			j += 2
		}
		if j < len(body) && isSbtPunct(body[j], ":") {
			j++
			tDepth := 0
			for j < len(body) {
				if isSbtPunct(body[j], "[") || isSbtPunct(body[j], "(") {
					tDepth++
				} else if isSbtPunct(body[j], "]") || isSbtPunct(body[j], ")") {
					if tDepth > 0 {
						tDepth--
					}
				} else if tDepth == 0 && (isSbtPunct(body[j], "=") || isMillMemberBoundary(body[j])) {
					break
				}
				j++
			}
		}
		if j >= len(body) || !isSbtPunct(body[j], "=") {
			if i > 0 && (isSbtIdent(body[i-1], "def") || isSbtIdent(body[i-1], "val")) {
				unplaced = true
			}
			continue
		}
		j++ // consume `=`
		sawExpr := false
		for j < len(body) {
			if isMillMemberBoundary(body[j]) {
				break
			}
			// `Seq(...)` / `List(...)` / `Vector(...)`
			if (isSbtIdent(body[j], "Seq") || isSbtIdent(body[j], "List") || isSbtIdent(body[j], "Vector")) &&
				j+1 < len(body) && isSbtPunct(body[j+1], "(") {
				endP := matchParen(body, j+1)
				if endP < 0 {
					return deps, true
				}
				items, okItems := parseDottedRefList(body[j+2 : endP])
				deps = append(deps, items...)
				if !okItems {
					unplaced = true
				}
				sawExpr = true
				j = endP + 1
				continue
			}
			// `Seq.empty[...]` / `List.empty` / `Vector.empty` / `Nil`
			if isSbtIdent(body[j], "Nil") {
				sawExpr = true
				j++
				continue
			}
			if (isSbtIdent(body[j], "Seq") || isSbtIdent(body[j], "List") || isSbtIdent(body[j], "Vector")) &&
				j+2 < len(body) && isSbtPunct(body[j+1], ".") && isSbtIdent(body[j+2], "empty") {
				j += 3
				if j < len(body) && isSbtPunct(body[j], "[") {
					bDepth := 1
					j++
					for j < len(body) && bDepth > 0 {
						if isSbtPunct(body[j], "[") {
							bDepth++
						} else if isSbtPunct(body[j], "]") {
							bDepth--
						}
						j++
					}
				}
				sawExpr = true
				continue
			}
			// `super.moduleDeps` (or `super[Trait].moduleDeps`)
			if isSbtIdent(body[j], "super") {
				k := j + 1
				if k < len(body) && isSbtPunct(body[k], "[") {
					bDepth := 1
					k++
					for k < len(body) && bDepth > 0 {
						if isSbtPunct(body[k], "[") {
							bDepth++
						} else if isSbtPunct(body[k], "]") {
							bDepth--
						}
						k++
					}
				}
				if k+1 < len(body) && isSbtPunct(body[k], ".") && isMillModuleDepsName(body[k+1]) {
					sawExpr = true
					j = k + 2
					continue
				}
			}
			// `++` sequence concatenation
			if j+1 < len(body) && isSbtPunct(body[j], "+") && isSbtPunct(body[j+1], "+") {
				j += 2
				continue
			}
			// Any other RHS token (variable ref, block, method call, conditional) cannot be resolved statically -> fail closed!
			unplaced = true
			if isSbtPunct(body[j], "{") {
				endB := matchBrace(body, j, len(body))
				if endB < 0 {
					return deps, true
				}
				j = endB + 1
				continue
			}
			if isSbtPunct(body[j], "(") {
				endP := matchParen(body, j)
				if endP < 0 {
					return deps, true
				}
				j = endP + 1
				continue
			}
			j++
		}
		if !sawExpr {
			unplaced = true
		}
		i = j - 1
	}
	return deps, unplaced
}

func (mb *millBuild) resolveDep(fromModPath, raw string) *millMod {
	candidates := []string{raw}
	if dot := strings.LastIndexByte(fromModPath, '.'); dot > 0 {
		candidates = append(candidates, fromModPath[:dot]+"."+raw)
	}
	for _, c := range candidates {
		if mod := mb.mods[c]; mod != nil {
			return mod
		}
		for _, suf := range []string{".test", ".it"} {
			if trimmed, ok := strings.CutSuffix(c, suf); ok {
				if mod := mb.mods[trimmed]; mod != nil {
					return mod
				}
			}
		}
	}
	return nil
}

func parseDottedRefList(inner []jvmscan.Token) ([]string, bool) {
	if len(inner) == 0 {
		return nil, true
	}
	var out []string
	i := 0
	for i < len(inner) {
		if inner[i].Kind != jvmscan.TokIdent {
			return out, false
		}
		var sb strings.Builder
		sb.WriteString(inner[i].Text)
		i++
		for i+1 < len(inner) && isSbtPunct(inner[i], ".") && inner[i+1].Kind == jvmscan.TokIdent {
			sb.WriteByte('.')
			sb.WriteString(inner[i+1].Text)
			i += 2
		}
		out = append(out, sb.String())
		if i < len(inner) {
			if !isSbtPunct(inner[i], ",") {
				return out, false
			}
			i++
		}
	}
	return out, true
}

func matchBrace(toks []jvmscan.Token, openIdx, limit int) int {
	depth := 1
	for i := openIdx + 1; i < limit; i++ {
		if isSbtPunct(toks[i], "{") {
			depth++
		} else if isSbtPunct(toks[i], "}") {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func millWrapperFor(t tree.Tree, dir string) string {
	for _, name := range []string{"mill", "millw"} {
		if w := wrapperFor(t, dir, name); w != "" {
			return w
		}
	}
	return ""
}

func (m *millModel) analyze(b *builder) []*unit {
	var units []*unit
	for _, mb := range m.builds {
		wrapper := millWrapperFor(m.t, mb.dir)
		cfg := LaunchConfig(mb.rootFile, wrapper)
		isOpaque := len(mb.dynamic) > 0
		byMod := map[*millMod]*unit{}

		if len(mb.order) == 0 || isOpaque {
			// Whole-build fallback unit (`mill __.test`) owns the root build directory so no file goes unowned.
			id := UnitID(RunnerMill, mb.dir, ":")
			u := &unit{
				kind:   RunnerMill,
				id:     id,
				dir:    mb.dir,
				node:   Node(id),
				pkg:    "",
				config: cfg,
				own:    []string{mb.rootFile},
				whole:  true,
			}
			units = append(units, u)
		}
		if !isOpaque {
			for _, mod := range mb.order {
				pp := ":" + strings.ReplaceAll(mod.path, ".", ":")
				id := UnitID(RunnerMill, mb.dir, pp)
				u := &unit{
					kind:     RunnerMill,
					id:       id,
					dir:      mod.dir,
					node:     Node(id),
					pkg:      mod.path,
					config:   cfg,
					testMods: slices.Clone(mod.testObjs),
					noTests:  len(mod.testObjs) == 0,
				}
				units = append(units, u)
				byMod[mod] = u
			}
			for _, mod := range mb.order {
				u := byMod[mod]
				allDeps := mod.unplaced
				for _, d := range mod.deps {
					target := mb.resolveDep(mod.path, d)
					if target == nil {
						allDeps = true
						continue
					}
					if tu := byMod[target]; tu != nil && tu != u {
						b.edge(u.node, tu.node, model.EdgeProjectRef, "Mill moduleDeps "+target.path)
					}
				}
				if allDeps {
					for _, other := range mb.order {
						if ou := byMod[other]; ou != nil && ou != u {
							b.edge(u.node, ou.node, model.EdgeProjectRef, "Mill unplaced moduleDeps")
						}
					}
				}
			}
		}

		if m.t.Has(mb.rootFile) {
			b.a.Roles[mb.rootFile] = model.RoleManifest
		}
		for _, ef := range mb.extraFiles {
			b.role(ef, model.RoleConfig)
		}
		for _, why := range slices.Compact(mb.dynamic) {
			b.a.Unresolved = append(b.a.Unresolved, model.Unresolved{
				File:      mb.rootFile,
				Spec:      why,
				Class:     model.UnresolvedDynamic,
				ScopeTier: model.TierFull,
				ScopeDir:  mb.dir,
				Detail:    "Mill build structure cannot be determined statically: " + why,
			})
		}
	}
	return units
}

func (e *Eco) millModel(t tree.Tree) *millModel {
	e.mu.Lock()
	defer e.mu.Unlock()
	if m, ok := e.mlcache[t]; ok {
		return m
	}
	m := loadMill(t)
	if e.mlcache == nil {
		e.mlcache = map[tree.Tree]*millModel{}
	}
	e.mlcache[t] = m
	return m
}

func isMillGlobalConfig(rel string) bool {
	switch rel {
	case ".mill-version", ".config/mill-version", ".mill-jvm-opts", "mill", "millw", "mill.bat":
		return true
	}
	return false
}

func maybeMillClassifyPath(p string) bool {
	bname := path.Base(p)
	switch bname {
	case "build.sc", ".mill-version", "mill-version", ".mill-jvm-opts", "mill", "millw", "mill.bat":
		return true
	}
	return strings.HasSuffix(bname, ".mill") || strings.HasSuffix(bname, ".mill.scala")
}

func (e *Eco) classifyMill(p string, base, head tree.Tree) ([]model.Widening, bool) {
	if !maybeMillClassifyPath(p) || skipMillPath(p) {
		return nil, false
	}
	var models []*millModel
	for _, t := range []tree.Tree{head, base} {
		if t != nil {
			models = append(models, e.millModel(t))
		}
	}
	var mb *millBuild
	for _, m := range models {
		if found := m.rootAbove(path.Dir(p)); found != nil {
			mb = found
			break
		}
	}
	if mb == nil {
		return nil, false
	}
	rel := p
	if mb.dir != "." {
		rel = strings.TrimPrefix(p, mb.dir+"/")
	}
	bname := path.Base(p)
	if p == mb.rootFile || bname == "package.mill" || bname == "package.mill.scala" ||
		strings.HasSuffix(bname, ".mill") || strings.HasSuffix(bname, ".mill.scala") {
		if sameScalaTokens(base, head, p) {
			return nil, true
		}
		return []model.Widening{jvmBuildWiden(model.ReasonManifestChanged, p, mb.dir, "Mill build definition ("+bname+") changed")}, true
	}
	if isMillGlobalConfig(rel) {
		return []model.Widening{jvmBuildWiden(model.ReasonGlobalInput, p, mb.dir, "Mill version/wrapper ("+rel+") changed")}, true
	}
	return nil, false
}
