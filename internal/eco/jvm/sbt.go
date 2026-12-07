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

// sbtProj is one project/subproject of an sbt build.
type sbtProj struct {
	id         string   // sbt project ID ("root", "core", ":" for unnamed single-project root)
	valName    string   // Scala val/lazy val identifier bound in build.sbt / project/*.scala
	dir        string   // repo-relative project directory ("." for root)
	script     string   // local <dir>/build.sbt when present
	dependsOn  []string // raw target identifiers or project IDs (`local:` prefix for LocalProject("id"))
	aggregates []string // raw aggregated identifiers or project IDs
	unplaced   bool     // dependsOn had a non-literal / unresolvable argument -> depends on every project of the build
}

// sbtBuild is one sbt build rooted at dir.
type sbtBuild struct {
	dir        string // repo-relative root directory of the build ("." for repo root)
	rootFile   string // <dir>/build.sbt or <dir>/project/build.properties
	metaFiles  []string
	sbtFiles   []string
	projects   map[string]*sbtProj // keyed by project ID
	byVal      map[string]*sbtProj // keyed by Scala val identifier
	order      []*sbtProj
	dynamic    []string
	dynamicSrc string
}

type sbtModel struct {
	t      tree.Tree
	builds []*sbtBuild
	byDir  map[string]*sbtBuild
}

func (sb *sbtBuild) scope() string {
	dirs := []string{sb.dir}
	for _, pr := range sb.order {
		dirs = append(dirs, pr.dir)
	}
	return commonDir(dirs)
}

func skipSbtPath(p string) bool {
	if skipFile(p) {
		return true
	}
	for _, seg := range []string{"target", ".bsp", ".bloop", ".metals", "out"} {
		if hasPathSeg(p, seg) {
			return true
		}
	}
	return false
}

// inMetaProjectDir reports whether dir is or lies inside a `<build>/project` meta-build directory.
func inMetaProjectDir(dir string, hasMarker func(string) bool) bool {
	segs := strings.Split(dir, "/")
	for i, s := range segs {
		if s != "project" {
			continue
		}
		parent := "."
		if i > 0 {
			parent = strings.Join(segs[:i], "/")
		}
		if hasMarker(parent) {
			return true
		}
	}
	return false
}

func loadSbt(t tree.Tree) *sbtModel {
	m := &sbtModel{t: t, byDir: map[string]*sbtBuild{}}
	if t == nil {
		return m
	}

	var buildSbts []string
	buildPropsRoots := map[string]bool{}
	hasAnyBuildFile := func(p string) bool { return t.Has(p) }

	for _, p := range t.Files() {
		base := path.Base(p)
		isBuildSbt := base == "build.sbt"
		isBuildProps := base == "build.properties" && path.Base(path.Dir(p)) == "project"
		if !isBuildSbt && !isBuildProps {
			continue
		}
		if skipSbtPath(p) || underAllSrc(p, hasAnyBuildFile) {
			continue
		}
		if isBuildSbt {
			buildSbts = append(buildSbts, p)
		} else {
			rootDir := path.Dir(path.Dir(p))
			buildPropsRoots[rootDir] = true
		}
	}
	if len(buildSbts) == 0 && len(buildPropsRoots) == 0 {
		return m
	}

	rawCandidate := map[string]bool{}
	for _, p := range buildSbts {
		rawCandidate[path.Dir(p)] = true
	}
	for d := range buildPropsRoots {
		rawCandidate[d] = true
	}
	hasMarker := func(d string) bool { return rawCandidate[d] }

	// Filter out <root>/project/build.sbt (meta-build scripts) from candidate roots.
	var candDirs []string
	for d := range rawCandidate {
		if inMetaProjectDir(d, hasMarker) {
			continue
		}
		candDirs = append(candDirs, d)
	}
	sort.Strings(candDirs)

	// Top-level sbt roots: a candidate directory with no ancestor candidate directory, OR a directory with its own
	// project/build.properties (an independent nested sbt build).
	var rootDirs []string
	for _, d := range candDirs {
		hasAncestor := false
		for _, r := range rootDirs {
			if d != r && eco.Within(d, r) {
				hasAncestor = true
				break
			}
		}
		if !hasAncestor || buildPropsRoots[d] {
			rootDirs = append(rootDirs, d)
		}
	}

	if len(rootDirs) == 0 {
		return m
	}

	nearestRoot := func(dir string) string {
		best := ""
		for _, r := range rootDirs {
			if eco.Within(dir, r) && (best == "" || len(r) > len(best)) {
				best = r
			}
		}
		return best
	}

	for _, rd := range rootDirs {
		rf := path.Join(rd, "build.sbt")
		if !t.Has(rf) {
			rf = path.Join(rd, "project/build.properties")
		}
		sb := &sbtBuild{
			dir:        rd,
			rootFile:   rf,
			projects:   map[string]*sbtProj{},
			byVal:      map[string]*sbtProj{},
			dynamicSrc: rf,
		}
		m.byDir[rd] = sb
		m.builds = append(m.builds, sb)
	}

	// Collect meta-build files (<root>/project/**) and root/subproject *.sbt files.
	for _, p := range t.Files() {
		if !strings.HasSuffix(p, ".sbt") && !hasPathSeg(p, "project") {
			continue
		}
		if skipSbtPath(p) {
			continue
		}
		rd := nearestRoot(path.Dir(p))
		if rd == "" {
			continue
		}
		sb := m.byDir[rd]
		rel := p
		if rd != "." {
			rel = strings.TrimPrefix(p, rd+"/")
		}
		if strings.HasPrefix(rel, "project/") {
			sb.metaFiles = append(sb.metaFiles, p)
			continue
		}
		if strings.HasSuffix(p, ".sbt") && !underAllSrc(p, hasAnyBuildFile) {
			sb.sbtFiles = append(sb.sbtFiles, p)
		}
	}

	for _, sb := range m.builds {
		m.parseBuild(sb)
	}
	return m
}

func underAllSrc(p string, has func(string) bool) bool {
	for d := path.Dir(path.Dir(p)); ; d = path.Dir(d) {
		for _, n := range []string{"build.gradle", "build.gradle.kts", "settings.gradle", "settings.gradle.kts", "pom.xml", "build.sbt", "build.mill", "build.mill.scala", "build.sc"} {
			if has(path.Join(d, n)) {
				rel := p
				if d != "." {
					rel = strings.TrimPrefix(p, d+"/")
				}
				if rel == "src" || strings.HasPrefix(rel, "src/") {
					return true
				}
			}
		}
		if d == "." || d == "/" || d == "" {
			return false
		}
	}
}

func (m *sbtModel) parseBuild(sb *sbtBuild) {
	// Parse root *.sbt files and <root>/project/*.scala files that may declare subprojects.
	var parseFiles []string
	for _, f := range sb.sbtFiles {
		if path.Dir(f) == sb.dir {
			parseFiles = append(parseFiles, f)
		}
	}
	for _, f := range sb.metaFiles {
		rel := f
		if sb.dir != "." {
			rel = strings.TrimPrefix(f, sb.dir+"/")
		}
		if path.Dir(rel) == "project" && strings.HasSuffix(rel, ".scala") {
			parseFiles = append(parseFiles, f)
		}
	}
	sort.Strings(parseFiles)

	var topDeps, topAggs []string
	topUnplaced := false

	for _, f := range parseFiles {
		raw, err := m.t.Read(f)
		if err != nil {
			sb.dynamic = append(sb.dynamic, f+" is unreadable")
			sb.dynamicSrc = f
			continue
		}
		toks, _, ok := jvmscan.LexScala(raw)
		if !ok {
			sb.dynamic = append(sb.dynamic, f+" cannot be tokenized")
			sb.dynamicSrc = f
			continue
		}
		parseSbtTokens(sb, f, toks, &topDeps, &topAggs, &topUnplaced)
	}

	// Subdirectory build.sbt files: attach to an existing subproject at that directory; if none declared it, flag dynamic!
	byDir := map[string]*sbtProj{}
	for _, pr := range sb.order {
		byDir[pr.dir] = pr
	}
	for _, f := range sb.sbtFiles {
		d := path.Dir(f)
		if d == sb.dir {
			continue
		}
		pr, exists := byDir[d]
		if !exists {
			sb.dynamic = append(sb.dynamic, "undeclared subproject script "+f)
			// Still create a fallback subproject unit at d so its files are owned.
			id := path.Base(d)
			if _, clash := sb.projects[id]; clash {
				id = strings.ReplaceAll(strings.TrimPrefix(d, sb.dir+"/"), "/", "-")
			}
			pr = &sbtProj{id: id, valName: id, dir: d, script: f, unplaced: true}
			sb.projects[id] = pr
			byDir[d] = pr
			sb.order = append(sb.order, pr)
		} else if pr.script == "" {
			pr.script = f
		}
		// Inspect subproject build.sbt for .dependsOn / ThisBuild cross-project references.
		if raw, err := m.t.Read(f); err == nil {
			if toks, _, ok := jvmscan.LexScala(raw); ok {
				parseSubprojectSbtTokens(sb, pr, f, toks)
			} else {
				sb.dynamic = append(sb.dynamic, f+" cannot be tokenized")
			}
		}
	}

	ensureRoot := func() {
		if byDir[sb.dir] != nil {
			return
		}
		rootProj := &sbtProj{
			id:         ":",
			valName:    "root",
			dir:        sb.dir,
			script:     path.Join(sb.dir, "build.sbt"),
			dependsOn:  topDeps,
			aggregates: topAggs,
			unplaced:   topUnplaced,
		}
		if !m.t.Has(rootProj.script) {
			rootProj.script = ""
		}
		sb.projects[":"] = rootProj
		byDir[sb.dir] = rootProj
		sb.order = append([]*sbtProj{rootProj}, sb.order...)
	}

	// Ensure a root project exists when no subprojects were declared, when top-level dependsOn/aggregate was used,
	// when a subproject references LocalRootProject, when the build is opaque/dynamic, or when the root directory has src/.
	refsRoot := slices.ContainsFunc(sb.order, func(p *sbtProj) bool {
		return slices.Contains(p.dependsOn, "root:") || slices.Contains(p.aggregates, "root:")
	})
	if byDir[sb.dir] == nil {
		if len(sb.order) == 0 || len(topDeps) > 0 || len(topAggs) > 0 || topUnplaced || refsRoot || len(sb.dynamic) > 0 || m.dirHasSrc(sb.dir) {
			ensureRoot()
		}
	} else if rp := byDir[sb.dir]; rp != nil {
		rp.dependsOn = append(rp.dependsOn, topDeps...)
		rp.aggregates = append(rp.aggregates, topAggs...)
		rp.unplaced = rp.unplaced || topUnplaced
		if rp.script == "" && m.t.Has(path.Join(sb.dir, "build.sbt")) {
			rp.script = path.Join(sb.dir, "build.sbt")
		}
	}

	// Validate dependsOn and aggregate targets once so sb.dynamic is immutable during analyze().
	for _, pr := range sb.order {
		for _, ag := range pr.aggregates {
			if m.resolveRef(sb, ag) == nil {
				sb.dynamic = append(sb.dynamic, "unknown aggregated project "+ag)
			}
		}
		for _, dep := range pr.dependsOn {
			if m.resolveRef(sb, dep) == nil {
				pr.unplaced = true
				sb.dynamic = append(sb.dynamic, "unresolved dependsOn target "+dep)
			}
		}
	}
	if len(sb.dynamic) > 0 {
		ensureRoot()
	}

	sort.Slice(sb.order, func(i, j int) bool {
		if sb.order[i].dir != sb.order[j].dir {
			return sb.order[i].dir < sb.order[j].dir
		}
		return sb.order[i].id < sb.order[j].id
	})
	sb.dynamic = slices.Compact(sb.dynamic)
}

func (m *sbtModel) dirHasSrc(dir string) bool {
	prefix := "src/"
	if dir != "." {
		prefix = dir + "/src/"
	}
	for _, f := range m.t.Files() {
		if strings.HasPrefix(f, prefix) && !skipSbtPath(f) {
			return true
		}
	}
	return false
}

// nonNLSbt strips TokNL tokens when expressions span lines inside parens/chains while keeping raw tokens indexable.
func compactSbtTokens(toks []jvmscan.Token) []jvmscan.Token {
	out := make([]jvmscan.Token, 0, len(toks))
	for _, t := range toks {
		if t.Kind != jvmscan.TokNL {
			out = append(out, t)
		}
	}
	return out
}

func isSbtIdent(t jvmscan.Token, s string) bool {
	return t.Kind == jvmscan.TokIdent && !t.Quoted && t.Text == s
}

func isSbtPunct(t jvmscan.Token, s string) bool {
	return t.Kind == jvmscan.TokPunct && t.Text == s
}

func parseSbtTokens(sb *sbtBuild, file string, rawToks []jvmscan.Token, topDeps, topAggs *[]string, topUnplaced *bool) {
	toks := compactSbtTokens(rawToks)
	isProjectScala := strings.HasSuffix(file, ".scala")
	maxDeclDepth := 0
	if isProjectScala {
		maxDeclDepth = 1 // allow `object Build { lazy val core = ... }` in project/*.scala
	}

	depth := 0
	parenDepth := 0
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.Kind == jvmscan.TokPunct {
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
		if t.Kind != jvmscan.TokIdent {
			continue
		}

		// Detect unsupported cross/matrix project factories anywhere.
		if !t.Quoted && (t.Text == "crossProject" || t.Text == "projectMatrix") {
			sb.dynamic = append(sb.dynamic, t.Text+" in "+file)
			sb.dynamicSrc = file
			continue
		}

		// Detect `val <name> [: Project] = <rhs>` / `lazy val <name> = <rhs>` at top/object level.
		if !t.Quoted && t.Text == "val" && parenDepth == 0 && depth <= maxDeclDepth {
			if i+1 >= len(toks) || toks[i+1].Kind != jvmscan.TokIdent {
				continue
			}
			valName := toks[i+1].Text
			j := i + 2
			hasProjectType := false
			// Optional `: Project` type ascription before `=`
			if j < len(toks) && isSbtPunct(toks[j], ":") {
				j++
				for j < len(toks) && !isSbtPunct(toks[j], "=") {
					if isSbtIdent(toks[j], "Project") {
						hasProjectType = true
					}
					j++
				}
			}
			if j >= len(toks) || !isSbtPunct(toks[j], "=") {
				continue
			}
			rhsStart := j + 1
			rhsEnd := scanSbtRHS(toks, rhsStart)
			rhs := toks[rhsStart:rhsEnd]
			if pr, isProj, dynWhy := parseSbtProjectRHS(sb.dir, valName, rhs); dynWhy != "" {
				sb.dynamic = append(sb.dynamic, dynWhy+" ("+file+")")
				sb.dynamicSrc = file
				i = rhsEnd - 1
				continue
			} else if isProj {
				sb.projects[pr.id] = pr
				sb.byVal[valName] = pr
				sb.order = append(sb.order, pr)
				i = rhsEnd - 1
				continue
			} else if hasProjectType || rhsLooksLikeProjectExpr(rhs) {
				sb.dynamic = append(sb.dynamic, "opaque project definition on val "+valName+" ("+file+")")
				sb.dynamicSrc = file
				i = rhsEnd - 1
				continue
			}
		}

		// Detect `Project(...)` or `project in ...` / `project.in(...)` constructed outside a top-level val
		// (e.g. inside a helper `def` or `.map(...)` factory).
		if !t.Quoted && t.Text == "Project" && i+1 < len(toks) && isSbtPunct(toks[i+1], "(") {
			sb.dynamic = append(sb.dynamic, "dynamic Project(...) call in "+file)
			sb.dynamicSrc = file
			continue
		}
		if isSbtProjectMacroRef(toks, i) {
			sb.dynamic = append(sb.dynamic, "dynamic project factory in "+file)
			sb.dynamicSrc = file
			continue
		}

		// Top-level bare `dependsOn(...)` or `aggregate(...)` in build.sbt (applies to implicit root project).
		if !isProjectScala && depth == 0 && parenDepth == 0 && !t.Quoted && (t.Text == "dependsOn" || t.Text == "aggregate") {
			if i > 0 && isSbtPunct(toks[i-1], ".") {
				continue
			}
			if i+1 < len(toks) && isSbtPunct(toks[i+1], "(") {
				refs, next, okArgs := parseSbtDepArgs(toks, i+1)
				if t.Text == "dependsOn" {
					*topDeps = append(*topDeps, refs...)
					if !okArgs {
						*topUnplaced = true
					}
				} else {
					*topAggs = append(*topAggs, refs...)
					if !okArgs {
						sb.dynamic = append(sb.dynamic, "non-literal aggregate(...) in "+file)
					}
				}
				i = next - 1
			}
		}
	}
}

func isSbtProjectMacroRef(toks []jvmscan.Token, i int) bool {
	if !isSbtIdent(toks[i], "project") {
		return false
	}
	if i > 0 && (isSbtPunct(toks[i-1], ".") || isSbtIdent(toks[i-1], "import")) {
		return false
	}
	if i+1 < len(toks) && isSbtIdent(toks[i+1], "in") {
		return true
	}
	if i+2 < len(toks) && isSbtPunct(toks[i+1], ".") && toks[i+2].Kind == jvmscan.TokIdent && !toks[i+2].Quoted {
		switch toks[i+2].Text {
		case "in", "withId", "dependsOn", "aggregate", "enablePlugins", "disablePlugins", "configs", "settings":
			return true
		}
	}
	return false
}

func rhsLooksLikeProjectExpr(rhs []jvmscan.Token) bool {
	for i := 0; i < len(rhs); i++ {
		if isSbtProjectMacroRef(rhs, i) {
			return true
		}
		if isSbtPunct(rhs[i], ".") && i+2 < len(rhs) && rhs[i+1].Kind == jvmscan.TokIdent && !rhs[i+1].Quoted && isSbtPunct(rhs[i+2], "(") {
			switch rhs[i+1].Text {
			case "dependsOn", "aggregate", "enablePlugins", "disablePlugins", "withId":
				return true
			}
		}
	}
	return false
}

func parseSubprojectSbtTokens(sb *sbtBuild, pr *sbtProj, file string, rawToks []jvmscan.Token) {
	toks := compactSbtTokens(rawToks)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if isSbtIdent(t, "crossProject") || isSbtIdent(t, "projectMatrix") ||
			(isSbtIdent(t, "Project") && i+1 < len(toks) && isSbtPunct(toks[i+1], "(")) ||
			isSbtProjectMacroRef(toks, i) {
			sb.dynamic = append(sb.dynamic, "subproject script "+file+" declares projects")
			sb.dynamicSrc = file
		}
		if isSbtIdent(t, "dependsOn") && i+1 < len(toks) && isSbtPunct(toks[i+1], "(") {
			refs, next, okArgs := parseSbtDepArgs(toks, i+1)
			pr.dependsOn = append(pr.dependsOn, refs...)
			if !okArgs {
				pr.unplaced = true
			}
			i = next - 1
		}
	}
}

// scanSbtRHS scans the token range of a `val x = <rhs>` expression, stopping before the next top-level declaration
// or setting assignment (`foo := ...`, `ThisBuild / ...`).
func scanSbtRHS(toks []jvmscan.Token, start int) int {
	pDepth, bDepth := 0, 0
	for i := start; i < len(toks); i++ {
		t := toks[i]
		if t.Kind == jvmscan.TokPunct {
			switch t.Text {
			case "(", "[":
				pDepth++
			case ")", "]":
				if pDepth == 0 {
					return i
				}
				pDepth--
			case "{":
				bDepth++
			case "}":
				if bDepth == 0 {
					return i
				}
				bDepth--
			case ";":
				if pDepth == 0 && bDepth == 0 {
					return i
				}
			}
			continue
		}
		if pDepth == 0 && bDepth == 0 && i > start && t.Kind == jvmscan.TokIdent && !t.Quoted {
			switch t.Text {
			case "lazy", "val", "def", "object", "class", "trait", "import", "package", "ThisBuild":
				return i
			}
			// A bare `<settingKey> :=` or `<scope> / <key> :=` starts a new sbt setting statement.
			if i+2 < len(toks) && isSbtPunct(toks[i+1], ":") && isSbtPunct(toks[i+2], "=") {
				return i
			}
			if i+1 < len(toks) && isSbtPunct(toks[i+1], "/") &&
				!(i > start && (isSbtPunct(toks[i-1], ".") || isSbtPunct(toks[i-1], "/") || isSbtIdent(toks[i-1], "in"))) {
				return i
			}
		}
	}
	return len(toks)
}

func parseSbtProjectRHS(buildDir, valName string, rhs []jvmscan.Token) (pr *sbtProj, isProj bool, dynWhy string) {
	if len(rhs) == 0 {
		return nil, false, ""
	}
	// Unwrap outer parentheses around `(project in file("..."))` or `(project.in(file("..."))).dependsOn(...)`.
	core := rhs
	id := valName
	relDir := valName
	foundHead := false
	hadOuterParen := false
	for len(core) > 0 && isSbtPunct(core[0], "(") {
		endParen := matchParen(core, 0)
		if endParen <= 0 {
			break
		}
		hadOuterParen = true
		core = append(slices.Clone(core[1:endParen]), core[endParen+1:]...)
	}
	if len(core) == 0 {
		return nil, false, ""
	}

	if isSbtIdent(core[0], "crossProject") || isSbtIdent(core[0], "projectMatrix") {
		return nil, false, core[0].Text + " on val " + valName
	}

	// Head form 1: `project` / `project.in(file("..."))` / `project in file("...")` (also after outer-paren unwrapping)
	if isSbtIdent(core[0], "project") {
		// Make sure it is not `project + x` unless valid sbt modifier syntax follows.
		if len(core) == 1 || isSbtPunct(core[1], ".") || isSbtIdent(core[1], "in") {
			foundHead = true
			core = core[1:]
		} else if hadOuterParen {
			return nil, false, "unsupported project expression for " + valName
		}
	}

	// Head form 2: `Project("id", file("dir"))` or `Project(id = "id", base = file("dir"))`
	if !foundHead && isSbtIdent(core[0], "Project") && len(core) > 1 && isSbtPunct(core[1], "(") {
		endParen := matchParen(core, 1)
		if endParen < 0 {
			return nil, false, "unclosed Project(...) for " + valName
		}
		pid, pdir, okP := parseProjectConstructorArgs(core[2:endParen])
		if !okP {
			return nil, false, "non-literal Project(...) arguments for " + valName
		}
		foundHead = true
		id = pid
		relDir = pdir
		core = core[endParen+1:]
	}

	if !foundHead {
		return nil, false, ""
	}

	pr = &sbtProj{id: id, valName: valName}
	// Walk chained modifiers: `.in(file("..."))`, `in file("...")`, `.withId("...")`, `.dependsOn(...)`, `.aggregate(...)`
	for i := 0; i < len(core); i++ {
		t := core[i]
		if isSbtPunct(t, ".") {
			continue
		}
		if t.Kind != jvmscan.TokIdent || t.Quoted {
			continue
		}
		switch t.Text {
		case "in":
			if i+1 < len(core) && isSbtPunct(core[i+1], "(") {
				endP := matchParen(core, i+1)
				if endP < 0 {
					return nil, false, "unclosed .in(...) on " + valName
				}
				d, okD := parseSbtFileExpr(core[i+2 : endP])
				if !okD {
					return nil, false, "non-literal .in(...) directory on " + valName
				}
				relDir = d
				i = endP
			} else {
				d, next, okD := consumeSbtFileExpr(core, i+1)
				if !okD {
					return nil, false, "non-literal `in` directory on " + valName
				}
				relDir = d
				i = next - 1
			}
		case "withId":
			if i+1 < len(core) && isSbtPunct(core[i+1], "(") {
				endP := matchParen(core, i+1)
				if endP == i+3 && core[i+2].Kind == jvmscan.TokStr && !core[i+2].Dyn {
					pr.id = core[i+2].Text
					i = endP
					continue
				}
				return nil, false, "non-literal .withId(...) on " + valName
			}
		case "dependsOn":
			if i+1 < len(core) && isSbtPunct(core[i+1], "(") {
				refs, next, okArgs := parseSbtDepArgs(core, i+1)
				pr.dependsOn = append(pr.dependsOn, refs...)
				if !okArgs {
					pr.unplaced = true
				}
				i = next - 1
			} else if i+1 < len(core) && core[i+1].Kind == jvmscan.TokIdent {
				pr.dependsOn = append(pr.dependsOn, core[i+1].Text)
				i++
			}
		case "aggregate":
			if i+1 < len(core) && isSbtPunct(core[i+1], "(") {
				refs, next, okArgs := parseSbtDepArgs(core, i+1)
				pr.aggregates = append(pr.aggregates, refs...)
				if !okArgs {
					return nil, false, "non-literal .aggregate(...) on " + valName
				}
				i = next - 1
			} else if i+1 < len(core) && core[i+1].Kind == jvmscan.TokIdent {
				pr.aggregates = append(pr.aggregates, core[i+1].Text)
				i++
			}
		default:
			// Skip argument list of other chained calls like `.settings(...)`, `.enablePlugins(...)`, `.configs(...)`.
			if i+1 < len(core) && isSbtPunct(core[i+1], "(") {
				if endP := matchParen(core, i+1); endP > i {
					i = endP
				}
			}
		}
	}

	cleaned := cleanRel(relDir)
	if cleaned == "." {
		pr.dir = buildDir
	} else {
		pr.dir = path.Join(buildDir, cleaned)
	}
	if pr.dir == ".." || strings.HasPrefix(pr.dir, "../") {
		return nil, false, "subproject directory escapes repository for " + valName
	}
	return pr, true, ""
}

func parseProjectConstructorArgs(args []jvmscan.Token) (id, dir string, ok bool) {
	// Split top-level comma-separated arguments inside `Project(...)`.
	var parts [][]jvmscan.Token
	start := 0
	depth := 0
	for i, t := range args {
		if isSbtPunct(t, "(") || isSbtPunct(t, "[") || isSbtPunct(t, "{") {
			depth++
		} else if isSbtPunct(t, ")") || isSbtPunct(t, "]") || isSbtPunct(t, "}") {
			depth--
		} else if depth == 0 && isSbtPunct(t, ",") {
			parts = append(parts, args[start:i])
			start = i + 1
		}
	}
	if start < len(args) {
		parts = append(parts, args[start:])
	}
	if len(parts) < 2 {
		return "", "", false
	}
	stripNamed := func(p []jvmscan.Token) (name string, val []jvmscan.Token) {
		if len(p) >= 2 && p[0].Kind == jvmscan.TokIdent && !p[0].Quoted && isSbtPunct(p[1], "=") {
			return p[0].Text, p[2:]
		}
		return "", p
	}
	n0, v0 := stripNamed(parts[0])
	n1, v1 := stripNamed(parts[1])
	var idToks, dirToks []jvmscan.Token
	switch {
	case n0 == "base" || n1 == "id":
		dirToks, idToks = v0, v1
	default:
		idToks, dirToks = v0, v1
	}
	if len(idToks) != 1 || idToks[0].Kind != jvmscan.TokStr || idToks[0].Dyn || idToks[0].Text == "" {
		return "", "", false
	}
	d, okD := parseSbtFileExpr(dirToks)
	if !okD {
		return "", "", false
	}
	return idToks[0].Text, d, true
}

func parseSbtFileExpr(toks []jvmscan.Token) (string, bool) {
	d, next, ok := consumeSbtFileExpr(toks, 0)
	return d, ok && next == len(toks)
}

func consumeSbtFileExpr(toks []jvmscan.Token, i int) (string, int, bool) {
	var dir string
	var next int
	if i < len(toks) && isSbtPunct(toks[i], "(") {
		endOuter := matchParen(toks, i)
		if endOuter < 0 {
			return "", len(toks), false
		}
		d, ok := parseSbtFileExpr(toks[i+1 : endOuter])
		if !ok {
			return "", endOuter + 1, false
		}
		dir = d
		next = endOuter + 1
	} else {
		if i < len(toks) && isSbtIdent(toks[i], "new") {
			i++
		}
		// Allow `java.io.File("...")` or `file("...")` or `File("...")`
		for i+2 < len(toks) && toks[i].Kind == jvmscan.TokIdent && isSbtPunct(toks[i+1], ".") {
			i += 2
		}
		if i+1 >= len(toks) || toks[i].Kind != jvmscan.TokIdent || !isSbtPunct(toks[i+1], "(") {
			return "", i, false
		}
		if toks[i].Text != "file" && toks[i].Text != "File" {
			return "", i, false
		}
		endP := matchParen(toks, i+1)
		if endP < 0 {
			return "", i, false
		}
		inner := toks[i+2 : endP]
		if len(inner) != 1 || inner[0].Kind != jvmscan.TokStr || inner[0].Dyn {
			return "", endP + 1, false
		}
		dir = inner[0].Text
		next = endP + 1
	}

	// Support sbt RichFile `/` path chaining: `file("modules") / "api" / "v1"`.
	for next < len(toks) && isSbtPunct(toks[next], "/") {
		segIdx := next + 1
		if segIdx >= len(toks) {
			return "", segIdx, false
		}
		var seg string
		if isSbtPunct(toks[segIdx], "(") {
			endSeg := matchParen(toks, segIdx)
			if endSeg != segIdx+2 || toks[segIdx+1].Kind != jvmscan.TokStr || toks[segIdx+1].Dyn || toks[segIdx+1].Text == "" {
				return "", next + 1, false
			}
			seg = toks[segIdx+1].Text
			next = endSeg + 1
		} else if toks[segIdx].Kind == jvmscan.TokStr && !toks[segIdx].Dyn && toks[segIdx].Text != "" {
			seg = toks[segIdx].Text
			next = segIdx + 1
		} else {
			return "", segIdx + 1, false
		}
		if dir == "." || dir == "" {
			dir = seg
		} else {
			dir = path.Join(dir, seg)
		}
	}
	return dir, next, true
}

// parseSbtDepArgs parses `(core, api % "test->test", LocalProject("util"), LocalRootProject)` starting at `(`.
func parseSbtDepArgs(toks []jvmscan.Token, openIdx int) (refs []string, next int, ok bool) {
	endP := matchParen(toks, openIdx)
	if endP < 0 {
		return nil, len(toks), false
	}
	inner := toks[openIdx+1 : endP]
	if len(inner) == 0 {
		return nil, endP + 1, true
	}
	allOK := true
	start := 0
	depth := 0
	var items [][]jvmscan.Token
	for i, t := range inner {
		if isSbtPunct(t, "(") || isSbtPunct(t, "[") || isSbtPunct(t, "{") {
			depth++
		} else if isSbtPunct(t, ")") || isSbtPunct(t, "]") || isSbtPunct(t, "}") {
			depth--
		} else if depth == 0 && isSbtPunct(t, ",") {
			items = append(items, inner[start:i])
			start = i + 1
		}
	}
	if start < len(inner) {
		items = append(items, inner[start:])
	}
	for _, item := range items {
		if len(item) == 0 {
			continue
		}
		// Strip `% ...` configuration scope (`core % Test`, `core % "test->test;compile->compile"`).
		for k, tok := range item {
			if isSbtPunct(tok, "%") {
				item = item[:k]
				break
			}
		}
		switch {
		case len(item) == 1 && isSbtIdent(item[0], "LocalRootProject"):
			refs = append(refs, "root:")
		case len(item) == 1 && item[0].Kind == jvmscan.TokIdent:
			refs = append(refs, item[0].Text)
		case len(item) == 4 && isSbtIdent(item[0], "LocalProject") && isSbtPunct(item[1], "(") &&
			item[2].Kind == jvmscan.TokStr && !item[2].Dyn && isSbtPunct(item[3], ")"):
			refs = append(refs, "local:"+item[2].Text)
		default:
			allOK = false
		}
	}
	return refs, endP + 1, allOK
}

func matchParen(toks []jvmscan.Token, openIdx int) int {
	if openIdx >= len(toks) || !isSbtPunct(toks[openIdx], "(") {
		return -1
	}
	depth := 1
	for i := openIdx + 1; i < len(toks); i++ {
		if isSbtPunct(toks[i], "(") {
			depth++
		} else if isSbtPunct(toks[i], ")") {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func (m *sbtModel) resolveRef(sb *sbtBuild, ref string) *sbtProj {
	switch {
	case ref == "root:":
		for _, pr := range sb.order {
			if pr.dir == sb.dir {
				return pr
			}
		}
		return nil
	case strings.HasPrefix(ref, "local:"):
		id := strings.TrimPrefix(ref, "local:")
		return sb.projects[id]
	default:
		if pr, ok := sb.byVal[ref]; ok {
			return pr
		}
		return sb.projects[ref]
	}
}

func (m *sbtModel) analyze(b *builder) []*unit {
	var units []*unit
	for _, sb := range m.builds {
		b.sbtRoots[sb.dir] = true
		// The launch configuration names the build root: sbt runs there even when the build has no root build.sbt (only
		// project/build.properties), never in the project/ meta-build.
		cfg := LaunchConfig(path.Join(sb.dir, "build.sbt"), "")
		byProj := map[*sbtProj]*unit{}
		isOpaque := len(sb.dynamic) > 0

		for _, pr := range sb.order {
			pp := ":" + pr.id
			if pr.id == ":" {
				pp = ":"
			}
			id := UnitID(RunnerSbt, sb.dir, pp)
			pkg := pr.id
			if pkg == ":" {
				pkg = ""
			}
			u := &unit{
				kind:   RunnerSbt,
				id:     id,
				dir:    pr.dir,
				node:   Node(id),
				pkg:    pkg,
				config: cfg,
				whole:  isOpaque && pr.dir == sb.dir,
			}
			if pr.dir != sb.dir {
				// sbt runs non-forked tests from the build root and forked tests from baseDirectory (subproject or root): resolve against both.
				u.workDirs = []string{sb.dir}
			}
			if pr.script != "" {
				u.own = append(u.own, pr.script)
			}
			if pr.dir == sb.dir {
				u.own = append(u.own, sb.rootFile)
			}
			units = append(units, u)
			byProj[pr] = u
		}

		// Mark meta-build files (<root>/project/**) and root *.sbt files with RoleConfig / RoleManifest.
		for _, f := range sb.metaFiles {
			b.role(f, model.RoleConfig)
		}
		for _, f := range sb.sbtFiles {
			b.role(f, model.RoleManifest)
		}
		if m.t.Has(sb.rootFile) {
			b.a.Roles[sb.rootFile] = model.RoleManifest
		}

		// Wire .dependsOn(...) edges (or connect to all projects of the build if unplaced/unknown).
		for _, pr := range sb.order {
			u := byProj[pr]
			allDeps := pr.unplaced
			for _, dep := range pr.dependsOn {
				target := m.resolveRef(sb, dep)
				if target == nil {
					allDeps = true
					continue
				}
				if tu := byProj[target]; tu != nil && tu != u {
					b.edge(u.node, tu.node, model.EdgeProjectRef, "sbt dependsOn "+target.id)
				}
			}
			if allDeps {
				for _, other := range sb.order {
					if ou := byProj[other]; ou != nil && ou != u {
						b.edge(u.node, ou.node, model.EdgeProjectRef, "sbt unplaced dependsOn")
					}
				}
			}
		}

		// Emit fail-closed UnresolvedDynamic when the sbt build has opaque/dynamic project definitions.
		for _, why := range sb.dynamic {
			b.a.Unresolved = append(b.a.Unresolved, model.Unresolved{
				File:      sb.dynamicSrc,
				Spec:      why,
				Class:     model.UnresolvedDynamic,
				ScopeTier: model.TierFull,
				ScopeDir:  sb.scope(),
				Detail:    "sbt build structure cannot be determined statically: " + why,
			})
		}
	}
	return units
}

func (m *sbtModel) rootAbove(dir string) *sbtBuild {
	var best *sbtBuild
	for _, sb := range m.builds {
		if eco.Within(dir, sb.dir) && (best == nil || len(sb.dir) > len(best.dir)) {
			best = sb
		}
	}
	return best
}

func (e *Eco) sbtModel(t tree.Tree) *sbtModel {
	e.mu.Lock()
	defer e.mu.Unlock()
	if m, ok := e.scache[t]; ok {
		return m
	}
	m := loadSbt(t)
	if e.scache == nil {
		e.scache = map[tree.Tree]*sbtModel{}
	}
	e.scache[t] = m
	return m
}

func jvmBuildWiden(reason, p, root, detail string) model.Widening {
	if root == "" {
		root = "."
	}
	return model.Widening{Tier: model.TierModule, Reason: reason, Path: p, Scope: root, Eco: Name, Detail: detail}
}

func sameScalaTokens(base, head tree.Tree, p string) bool {
	if base == nil || head == nil || !base.Has(p) || !head.Has(p) {
		return false
	}
	bSrc, err1 := base.Read(p)
	hSrc, err2 := head.Read(p)
	if err1 != nil || err2 != nil {
		return false
	}
	bt, _, ok1 := jvmscan.LexScala(bSrc)
	ht, _, ok2 := jvmscan.LexScala(hSrc)
	if !ok1 || !ok2 {
		return false
	}
	bt, ht = compactSbtTokens(bt), compactSbtTokens(ht)
	if len(bt) != len(ht) {
		return false
	}
	for i := range bt {
		if bt[i].Kind != ht[i].Kind || bt[i].Text != ht[i].Text || bt[i].Dyn != ht[i].Dyn || bt[i].Quoted != ht[i].Quoted {
			return false
		}
	}
	return true
}

func maybeSbtClassifyPath(p string) bool {
	bname := path.Base(p)
	return bname == ".sbtopts" || bname == ".jvmopts" ||
		strings.HasSuffix(bname, ".sbt") || hasPathSeg(p, "project")
}

func (e *Eco) classifySbt(p string, base, head tree.Tree) ([]model.Widening, bool) {
	if !maybeSbtClassifyPath(p) || skipSbtPath(p) {
		return nil, false
	}
	var models []*sbtModel
	for _, t := range []tree.Tree{head, base} {
		if t != nil {
			models = append(models, e.sbtModel(t))
		}
	}
	findBuild := func(dir string) *sbtBuild {
		for _, m := range models {
			if sb := m.rootAbove(dir); sb != nil {
				return sb
			}
		}
		return nil
	}

	bname := path.Base(p)
	// .sbtopts / .jvmopts at an sbt build root
	if bname == ".sbtopts" || bname == ".jvmopts" {
		if sb := findBuild(path.Dir(p)); sb != nil && path.Dir(p) == sb.dir {
			return []model.Widening{jvmBuildWiden(model.ReasonGlobalInput, p, sb.scope(), "sbt launcher options ("+bname+") changed")}, true
		}
	}

	sb := findBuild(path.Dir(p))
	if sb == nil {
		return nil, false
	}
	rel := p
	if sb.dir != "." {
		rel = strings.TrimPrefix(p, sb.dir+"/")
	}

	// <build>/project/** meta-build files (project/plugins.sbt, project/build.properties, project/*.scala, ...)
	if strings.HasPrefix(rel, "project/") {
		reason := model.ReasonManifestChanged
		what := "sbt project/ meta-build"
		switch {
		case rel == "project/build.properties":
			reason = model.ReasonGlobalInput
			what = "sbt project/build.properties"
		case strings.HasSuffix(rel, ".sbt"):
			if sameScalaTokens(base, head, p) {
				return nil, true
			}
			what = "sbt plugin/meta-build definition (" + path.Base(rel) + ")"
		case strings.HasSuffix(rel, ".scala"):
			if sameScalaTokens(base, head, p) {
				return nil, true
			}
			what = "sbt project/*.scala build logic (" + path.Base(rel) + ")"
		}
		return []model.Widening{jvmBuildWiden(reason, p, sb.scope(), what+" changed: configures every project of the sbt build")}, true
	}

	if strings.HasSuffix(bname, ".sbt") && !underAllSrc(p, func(q string) bool {
		return (head != nil && head.Has(q)) || (base != nil && base.Has(q))
	}) {
		if sameScalaTokens(base, head, p) {
			return nil, true // comment or whitespace-only edit
		}
		if path.Dir(p) == sb.dir {
			return []model.Widening{jvmBuildWiden(model.ReasonManifestChanged, p, sb.scope(), "root sbt definition ("+bname+") changed")}, true
		}
		if sbtTouchesGlobalScope(base, p) || sbtTouchesGlobalScope(head, p) {
			return []model.Widening{jvmBuildWiden(model.ReasonManifestChanged, p, sb.scope(), "sbt subproject script ("+bname+") configures ThisBuild/Global")}, true
		}
		// Subproject local build.sbt: if neither side had dynamic constructs, its owning subproject + dependents cover it via the graph.
		for _, m := range models {
			if b2 := m.byDir[sb.dir]; b2 != nil && len(b2.dynamic) > 0 {
				return []model.Widening{jvmBuildWiden(model.ReasonManifestChanged, p, b2.scope(), "sbt subproject script changed in dynamic build")}, true
			}
		}
		return nil, true
	}

	return nil, false
}

func sbtTouchesGlobalScope(t tree.Tree, p string) bool {
	if t == nil || !t.Has(p) {
		return false
	}
	raw, err := t.Read(p)
	if err != nil {
		return true
	}
	toks, _, ok := jvmscan.LexScala(raw)
	if !ok {
		return true
	}
	for _, tok := range toks {
		if tok.Kind == jvmscan.TokIdent && !tok.Quoted {
			switch tok.Text {
			case "ThisBuild", "Global", "inThisBuild":
				return true
			}
		}
	}
	return false
}
