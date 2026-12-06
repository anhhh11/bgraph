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
	hasTests bool     // nested `object test extends ...` was seen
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
	q := "/" + p + "/"
	for _, seg := range []string{"/out/", "/target/", "/.bsp/", "/.bloop/", "/.metals/"} {
		if strings.Contains(q, seg) {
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
		if skipMillPath(p) || underAllSrc(p, hasAny) {
			continue
		}
		if isMillRootScript(t, p) {
			roots = append(roots, p)
		}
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
		if skipMillPath(p) {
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
		} else if rel == ".mill-version" || rel == ".config/mill-version" || rel == "mill" || rel == "millw" || rel == "mill.bat" {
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
	parseMillObjects(mb, toks, 0, len(toks), "")
	sort.Slice(mb.order, func(i, j int) bool { return mb.order[i].path < mb.order[j].path })
	for _, mod := range mb.order {
		for _, d := range mod.deps {
			if mb.mods[d] == nil {
				mod.unplaced = true
				mb.dynamic = append(mb.dynamic, "unresolved Mill moduleDeps "+d)
			}
		}
	}
	mb.dynamic = slices.Compact(mb.dynamic)
}

func parseMillObjects(mb *millBuild, toks []jvmscan.Token, start, end int, prefix string) {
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
		// Find opening `{` of this object header.
		braceOpen := -1
		var header []jvmscan.Token
		pDepth := 0
		for j := i + 2; j < end; j++ {
			if isSbtPunct(toks[j], "(") || isSbtPunct(toks[j], "[") {
				pDepth++
			} else if isSbtPunct(toks[j], ")") || isSbtPunct(toks[j], "]") {
				if pDepth > 0 {
					pDepth--
				}
			} else if pDepth == 0 && isSbtPunct(toks[j], "{") {
				braceOpen = j
				header = toks[i+2 : j]
				break
			} else if pDepth == 0 && (isSbtIdent(toks[j], "object") || isSbtIdent(toks[j], "trait") || isSbtIdent(toks[j], "class") || isSbtIdent(toks[j], "def")) {
				break
			}
		}
		if braceOpen < 0 {
			continue
		}
		braceClose := matchBrace(toks, braceOpen, end)
		if braceClose < 0 {
			mb.dynamic = append(mb.dynamic, "unclosed object "+objName)
			return
		}
		isTestObj := objName == "test" || objName == "it" || headerMentionsTests(header)
		if isTestObj && prefix != "" {
			if parent := mb.mods[prefix]; parent != nil {
				parent.hasTests = true
			}
		} else {
			modPath := objName
			if prefix != "" {
				modPath = prefix + "." + objName
			}
			if headerMentionsModule(header) {
				modDir := path.Join(mb.dir, strings.ReplaceAll(modPath, ".", "/"))
				mod := &millMod{path: modPath, dir: modDir}
				deps, unplaced := parseMillModuleDeps(toks[braceOpen+1 : braceClose])
				mod.deps = deps
				mod.unplaced = unplaced
				mb.mods[modPath] = mod
				mb.order = append(mb.order, mod)
			}
			parseMillObjects(mb, toks, braceOpen+1, braceClose, modPath)
		}
		i = braceClose
	}
}

func headerMentionsModule(header []jvmscan.Token) bool {
	for _, t := range header {
		if t.Kind == jvmscan.TokIdent && (strings.HasSuffix(t.Text, "Module") || t.Text == "Module") && !strings.Contains(t.Text, "Test") {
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
		if depth != 0 || !isSbtIdent(t, "moduleDeps") {
			continue
		}
		// Scan `def moduleDeps = Seq(core, common.util)` (or `super.moduleDeps ++ Seq(...)`)
		j := i + 1
		if j < len(body) && isSbtPunct(body[j], "=") {
			j++
		} else {
			continue
		}
		for j < len(body) {
			if isSbtIdent(body[j], "def") || isSbtIdent(body[j], "val") || isSbtIdent(body[j], "object") {
				break
			}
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
				j = endP + 1
				continue
			}
			if isSbtIdent(body[j], "super") || isSbtPunct(body[j], ".") || isSbtIdent(body[j], "moduleDeps") ||
				(body[j].Kind == jvmscan.TokPunct && body[j].Text == "+") {
				j++
				continue
			}
			break
		}
	}
	return deps, unplaced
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
					kind:   RunnerMill,
					id:     id,
					dir:    mod.dir,
					node:   Node(id),
					pkg:    mod.path,
					config: cfg,
				}
				units = append(units, u)
				byMod[mod] = u
			}
			for _, mod := range mb.order {
				u := byMod[mod]
				allDeps := mod.unplaced
				for _, d := range mod.deps {
					target := mb.mods[d]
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

func (e *Eco) classifyMill(p string, base, head tree.Tree) ([]model.Widening, bool) {
	if skipMillPath(p) {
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
	if rel == ".mill-version" || rel == ".config/mill-version" || rel == "mill" || rel == "millw" || rel == "mill.bat" {
		return []model.Widening{jvmBuildWiden(model.ReasonGlobalInput, p, mb.dir, "Mill version/wrapper ("+rel+") changed")}, true
	}
	return nil, false
}
