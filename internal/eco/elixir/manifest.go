package elixir

import (
	"path"
	"slices"
	"strings"

	exscan "github.com/qxbao/bgraph/internal/scan/elixir"
	"github.com/qxbao/bgraph/internal/tree"
)

type mixDep struct {
	name       string
	inUmbrella bool
	path       string
	external   bool
}

type project struct {
	dir             string
	manifestPath    string
	app             string
	appsPath        string   // non-empty for umbrella roots (e.g. "apps")
	umbrellaRoot    string   // non-empty for umbrella child apps
	testPaths       []string // relative to dir; default ["test"]
	testPattern     string   // default "*_test.exs"
	elixircPaths    []string // extra elixirc dirs parsed if literal
	configPath      string   // repo-relative config file path (default joinDir(dir, "config/config.exs"))
	lockfilePath    string   // repo-relative lockfile path (default joinDir(dir, "mix.lock"))
	deps            []mixDep
	hasExternalDeps bool
	opaque          string // non-empty when mix.exs cannot be statically interpreted
}

type repo struct {
	projs       map[string]*project            // project dir → project
	umbrellaOf  map[string][]string            // umbrella root dir → sorted child app dirs
	appInUmb    map[string]map[string][]string // umbrella root → app name → child dirs
	lockOwners  map[string][]string            // repo-relative lockfile path → project dirs
	cfgFiles    map[string][]string            // exact repo-relative config_path file → project dirs
	cfgDirOwner map[string][]string            // repo-relative dedicated config dir → project dirs
}

// skipPath reports build artifacts, caches, and dependency directories that are never repository code.
func skipPath(p string) bool {
	for _, seg := range strings.Split(p, "/") {
		switch seg {
		case "_build", "deps", ".elixir_ls", ".git", "node_modules", ".mix", ".hex":
			return true
		}
	}
	return false
}

// underDataDir reports whether p sits inside a test or fixture directory where a mix.exs is test data, not a project.
func underDataDir(p string) bool {
	dir := path.Dir(p)
	if dir == "." || dir == "" {
		return false
	}
	for _, seg := range strings.Split(dir, "/") {
		switch seg {
		case "test", "tests", "fixtures", "fixture", "tmp", "priv":
			return true
		}
	}
	return false
}

func loadRepo(t tree.Tree) *repo {
	if t == nil {
		return nil
	}
	var manifests []string
	for _, f := range t.Files() {
		if skipPath(f) {
			continue
		}
		if path.Base(f) == "mix.exs" && !underDataDir(f) {
			manifests = append(manifests, f)
		}
	}
	if len(manifests) == 0 {
		return nil
	}
	slices.Sort(manifests)
	r := &repo{
		projs:       map[string]*project{},
		umbrellaOf:  map[string][]string{},
		appInUmb:    map[string]map[string][]string{},
		lockOwners:  map[string][]string{},
		cfgFiles:    map[string][]string{},
		cfgDirOwner: map[string][]string{},
	}
	for _, mf := range manifests {
		dir := path.Dir(mf)
		src, err := t.Read(mf)
		p := parseMixExs(dir, mf, src, err)
		r.projs[dir] = p
	}
	// Wire umbrella roots to child apps.
	dirs := sortedKeys(r.projs)
	for _, d := range dirs {
		p := r.projs[d]
		if p.appsPath == "" {
			continue
		}
		appsBase := joinDir(d, p.appsPath)
		for _, cd := range dirs {
			if cd == d {
				continue
			}
			// Direct child of appsBase (e.g. apps/core under . with apps_path: "apps").
			if path.Dir(cd) == appsBase {
				child := r.projs[cd]
				child.umbrellaRoot = d
				r.umbrellaOf[d] = append(r.umbrellaOf[d], cd)
				if child.app != "" {
					if r.appInUmb[d] == nil {
						r.appInUmb[d] = map[string][]string{}
					}
					r.appInUmb[d][child.app] = append(r.appInUmb[d][child.app], cd)
				}
			}
		}
	}
	// Index lockfile and config directory ownership.
	for _, d := range dirs {
		p := r.projs[d]
		if p.lockfilePath != "" {
			r.lockOwners[p.lockfilePath] = append(r.lockOwners[p.lockfilePath], d)
		}
		if p.configPath != "" {
			if !slices.Contains(r.cfgFiles[p.configPath], d) {
				r.cfgFiles[p.configPath] = append(r.cfgFiles[p.configPath], d)
			}
			cdir := path.Dir(p.configPath)
			if cdir != "." && cdir != d && !slices.Contains(r.cfgDirOwner[cdir], d) {
				r.cfgDirOwner[cdir] = append(r.cfgDirOwner[cdir], d)
			}
		}
		// Always register each project's own config/ directory.
		ownCfg := joinDir(d, "config")
		if !slices.Contains(r.cfgDirOwner[ownCfg], d) {
			r.cfgDirOwner[ownCfg] = append(r.cfgDirOwner[ownCfg], d)
		}
		ownLock := joinDir(d, "mix.lock")
		if !slices.Contains(r.lockOwners[ownLock], d) {
			r.lockOwners[ownLock] = append(r.lockOwners[ownLock], d)
		}
	}
	return r
}

func (r *repo) nearest(dir string) *project {
	if r == nil {
		return nil
	}
	for d := path.Clean(dir); ; d = path.Dir(d) {
		if p, ok := r.projs[d]; ok {
			return p
		}
		if d == "." || d == "" || d == "/" {
			return nil
		}
	}
}

// visibleProjects returns the sorted list of project directories whose modules are visible to p
// (p itself plus transitive in_umbrella and path dependencies, plus umbrella children for an umbrella root).
func (r *repo) visibleProjects(p *project) []string {
	seen := map[string]bool{p.dir: true}
	queue := []string{p.dir}
	for len(queue) > 0 {
		curDir := queue[0]
		queue = queue[1:]
		cur := r.projs[curDir]
		if cur == nil {
			continue
		}
		if cur.appsPath != "" {
			for _, child := range r.umbrellaOf[curDir] {
				if !seen[child] {
					seen[child] = true
					queue = append(queue, child)
				}
			}
		}
		for _, dep := range cur.deps {
			if dep.inUmbrella && cur.umbrellaRoot != "" {
				for _, sib := range r.appInUmb[cur.umbrellaRoot][dep.name] {
					if !seen[sib] {
						seen[sib] = true
						queue = append(queue, sib)
					}
				}
			}
			if dep.path != "" {
				target := path.Clean(joinDir(curDir, dep.path))
				if !outside(target) && r.projs[target] != nil && !seen[target] {
					seen[target] = true
					queue = append(queue, target)
				}
			}
		}
	}
	return sortedKeys(seen)
}

// directDependents returns all project dirs that directly depend on targetDir via in_umbrella or path dep.
func (r *repo) directDependents(targetDir string) []string {
	if r == nil {
		return nil
	}
	target := r.projs[targetDir]
	var out []string
	for _, d := range sortedKeys(r.projs) {
		if d == targetDir {
			continue
		}
		p := r.projs[d]
		matched := false
		for _, dep := range p.deps {
			if dep.inUmbrella && target != nil && target.app != "" && dep.name == target.app &&
				p.umbrellaRoot != "" && p.umbrellaRoot == target.umbrellaRoot {
				matched = true
				break
			}
			if dep.path != "" {
				resolved := path.Clean(joinDir(d, dep.path))
				if resolved == targetDir {
					matched = true
					break
				}
			}
		}
		if matched {
			out = append(out, d)
		}
	}
	return out
}

func parseMixExs(dir, mf string, src []byte, readErr error) *project {
	p := &project{
		dir:          dir,
		manifestPath: mf,
		testPaths:    []string{"test"},
		testPattern:  "*_test.exs",
		configPath:   joinDir(dir, "config/config.exs"),
		lockfilePath: joinDir(dir, "mix.lock"),
	}
	if readErr != nil {
		p.opaque = "cannot read mix.exs: " + readErr.Error()
		return p
	}
	lx := exscan.Lex(src)
	if lx.Uncertain {
		p.opaque = "unreadable mix.exs: " + lx.UncertainReason
		return p
	}
	toks := lx.Tokens
	depsFn := "deps"
	// Track the enclosing def/defp name using block nesting so dep tuples and elixirc_paths are scoped cleanly.
	curFn := ""
	fnDepth := -1
	blockDepth := 0

	for i := 0; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == exscan.Word {
			switch tk.Text {
			case "def", "defp":
				if i+1 < len(toks) && toks[i+1].Kind == exscan.Word {
					fnName := toks[i+1].Text
					if isOneLineDo(toks, i+2) {
						// One-line `defp elixirc_paths(:test), do: ["lib", "test/support"]` or `defp deps, do: [...]`.
						if fnName == "elixirc_paths" {
							for _, d := range extractLineStringLists(toks, i+2) {
								if d != "lib" && !slices.Contains(p.elixircPaths, d) {
									p.elixircPaths = append(p.elixircPaths, d)
								}
							}
						} else if fnName == depsFn || fnName == "deps" || strings.HasSuffix(fnName, "_deps") {
							parseLineDeps(toks, i+2, p)
						}
					} else if curFn == "" {
						curFn = fnName
						fnDepth = blockDepth
					}
				}
			case "fn":
				blockDepth++
			case "do":
				if i+1 >= len(toks) || toks[i+1].Text != ":" {
					blockDepth++
				}
			case "end":
				if blockDepth > 0 {
					blockDepth--
				}
				if curFn != "" && blockDepth <= fnDepth {
					curFn = ""
					fnDepth = -1
				}
			}
		}

		// Keyword pairs: `key: value` inside `def project` (or top-level keyword list).
		if (curFn == "" || curFn == "project") && tk.Kind == exscan.Word && i+2 < len(toks) && toks[i+1].Kind == exscan.Punct && toks[i+1].Text == ":" {
			key := tk.Text
			valIdx := skipNewlines(toks, i+2)
			if valIdx >= len(toks) {
				continue
			}
			switch key {
			case "app":
				if p.app == "" && toks[valIdx].Kind == exscan.Atom && toks[valIdx].Decoded != "" {
					p.app = toks[valIdx].Decoded
				}
			case "apps_path":
				if toks[valIdx].Kind == exscan.String && !strings.Contains(toks[valIdx].Text, "#{") && toks[valIdx].Decoded != "" {
					p.appsPath = path.Clean(toks[valIdx].Decoded)
				} else if p.opaque == "" {
					p.opaque = "computed apps_path in mix.exs"
				}
			case "test_paths":
				list, ok := parseStringList(toks, valIdx)
				if ok && len(list) > 0 {
					p.testPaths = list
				} else if p.opaque == "" {
					p.opaque = "computed test_paths in mix.exs"
				}
			case "test_pattern":
				if toks[valIdx].Kind == exscan.String && !strings.Contains(toks[valIdx].Text, "#{") && toks[valIdx].Decoded != "" {
					p.testPattern = toks[valIdx].Decoded
				} else if p.opaque == "" {
					p.opaque = "computed test_pattern in mix.exs"
				}
			case "config_path":
				if toks[valIdx].Kind == exscan.String && !strings.Contains(toks[valIdx].Text, "#{") && toks[valIdx].Decoded != "" {
					if cp := path.Clean(joinDir(dir, toks[valIdx].Decoded)); !outside(cp) {
						p.configPath = cp
					}
				}
			case "lockfile":
				if toks[valIdx].Kind == exscan.String && !strings.Contains(toks[valIdx].Text, "#{") && toks[valIdx].Decoded != "" {
					if lp := path.Clean(joinDir(dir, toks[valIdx].Decoded)); !outside(lp) {
						p.lockfilePath = lp
					}
				}
			case "elixirc_paths":
				if list, ok := parseStringList(toks, valIdx); ok {
					for _, d := range list {
						if d != "lib" && !slices.Contains(p.elixircPaths, d) {
							p.elixircPaths = append(p.elixircPaths, d)
						}
					}
				}
			case "deps":
				if toks[valIdx].Kind == exscan.Word {
					depsFn = toks[valIdx].Text
				} else if toks[valIdx].Kind == exscan.Punct && toks[valIdx].Text == "[" {
					// Inline `deps: [{...}, ...]` inside project/0.
					end := parseInlineDeps(toks, valIdx, p)
					i = end
					continue
				}
			}
		}

		// Dependency tuples inside deps/0 (or custom depsFn or *_deps helpers).
		inDeps := curFn == depsFn || curFn == "deps" || strings.HasSuffix(curFn, "_deps")
		if inDeps && tk.Kind == exscan.Punct && tk.Text == "{" {
			if dep, endIdx, dynPath, ok := parseDepTuple(toks, i); ok {
				p.deps = append(p.deps, dep)
				if dep.external {
					p.hasExternalDeps = true
				}
				if dynPath && p.opaque == "" {
					p.opaque = "computed path dependency in mix.exs"
				}
				i = endIdx
			}
		}

		// Multi-line `defp elixirc_paths(:test) do ["lib", "test/support"] end`.
		if curFn == "elixirc_paths" && tk.Kind == exscan.Punct && tk.Text == "[" {
			if list, ok := parseStringList(toks, i); ok {
				for _, d := range list {
					if d != "lib" && !slices.Contains(p.elixircPaths, d) {
						p.elixircPaths = append(p.elixircPaths, d)
					}
				}
			}
		}
	}
	return p
}

func isOneLineDo(toks []exscan.Token, from int) bool {
	for i := from; i < len(toks); i++ {
		if toks[i].Kind == exscan.Newline {
			return false
		}
		if toks[i].Kind == exscan.Word && toks[i].Text == "do" {
			return i+1 < len(toks) && toks[i+1].Kind == exscan.Punct && toks[i+1].Text == ":"
		}
	}
	return false
}

func extractLineStringLists(toks []exscan.Token, from int) []string {
	var out []string
	for i := from; i < len(toks); i++ {
		if toks[i].Kind == exscan.Newline {
			break
		}
		if toks[i].Kind == exscan.Punct && toks[i].Text == "[" {
			if list, ok := parseStringList(toks, i); ok {
				out = append(out, list...)
			}
		}
	}
	return out
}

func parseLineDeps(toks []exscan.Token, from int, p *project) {
	for i := from; i < len(toks); i++ {
		if toks[i].Kind == exscan.Newline {
			break
		}
		if toks[i].Kind == exscan.Punct && toks[i].Text == "[" {
			i = parseInlineDeps(toks, i, p)
		}
	}
}

func parseInlineDeps(toks []exscan.Token, openBracket int, p *project) int {
	depth := 1
	for i := openBracket + 1; i < len(toks); i++ {
		tk := toks[i]
		if tk.Kind == exscan.Punct {
			switch tk.Text {
			case "[":
				depth++
			case "]":
				depth--
				if depth == 0 {
					return i
				}
			case "{":
				if depth == 1 {
					if dep, endIdx, dynPath, ok := parseDepTuple(toks, i); ok {
						p.deps = append(p.deps, dep)
						if dep.external {
							p.hasExternalDeps = true
						}
						if dynPath && p.opaque == "" {
							p.opaque = "computed path dependency in mix.exs"
						}
						i = endIdx
					}
				}
			}
		}
	}
	return openBracket
}

func skipNewlines(toks []exscan.Token, i int) int {
	for i < len(toks) && toks[i].Kind == exscan.Newline {
		i++
	}
	return i
}

func parseStringList(toks []exscan.Token, i int) ([]string, bool) {
	if i >= len(toks) || toks[i].Kind != exscan.Punct || toks[i].Text != "[" {
		return nil, false
	}
	var out []string
	j := i + 1
	for j < len(toks) {
		if toks[j].Kind == exscan.Newline || (toks[j].Kind == exscan.Punct && toks[j].Text == ",") {
			j++
			continue
		}
		if toks[j].Kind == exscan.Punct && toks[j].Text == "]" {
			return out, true
		}
		if toks[j].Kind == exscan.String && !strings.Contains(toks[j].Text, "#{") && toks[j].Decoded != "" {
			out = append(out, path.Clean(toks[j].Decoded))
			j++
			continue
		}
		return nil, false
	}
	return nil, false
}

// parseDepTuple parses `{:dep, "~> 1.0"}`, `{:core, in_umbrella: true}`, `{:local, path: "../local", ...}`.
func parseDepTuple(toks []exscan.Token, openIdx int) (dep mixDep, closeIdx int, dynPath bool, ok bool) {
	j := skipNewlines(toks, openIdx+1)
	if j >= len(toks) || toks[j].Kind != exscan.Atom || toks[j].Decoded == "" {
		return mixDep{}, openIdx, false, false
	}
	name := toks[j].Decoded
	j = skipNewlines(toks, j+1)
	if j >= len(toks) || toks[j].Kind != exscan.Punct || toks[j].Text != "," {
		return mixDep{}, openIdx, false, false
	}
	// Find matching closing `}` at depth 1.
	depth := 1
	end := -1
	for k := j + 1; k < len(toks); k++ {
		if toks[k].Kind == exscan.Punct {
			switch toks[k].Text {
			case "{":
				depth++
			case "}":
				depth--
				if depth == 0 {
					end = k
				}
			}
		}
		if end >= 0 {
			break
		}
	}
	if end < 0 {
		return mixDep{}, openIdx, false, false
	}
	// Inspect top-level items inside the tuple (excluding nested maps/tuples/lists other than keyword opts).
	dep = mixDep{name: name}
	hasLocalOrDepMarker := false
	inner := toks[j+1 : end]
	if len(inner) > 0 {
		first := skipNewlines(inner, 0)
		if first < len(inner) && inner[first].Kind == exscan.String {
			// `{:pkg, "~> 1.0", ...}` — version requirement implies a Mix dep tuple.
			hasLocalOrDepMarker = true
		}
	}
	for k := 0; k < len(inner); k++ {
		if inner[k].Kind == exscan.Word && k+2 < len(inner) && inner[k+1].Kind == exscan.Punct && inner[k+1].Text == ":" {
			key := inner[k].Text
			v := skipNewlines(inner, k+2)
			if v >= len(inner) {
				continue
			}
			switch key {
			case "in_umbrella":
				hasLocalOrDepMarker = true
				if inner[v].Kind == exscan.Word && inner[v].Text == "true" {
					dep.inUmbrella = true
				}
			case "path":
				hasLocalOrDepMarker = true
				if inner[v].Kind == exscan.String && !strings.Contains(inner[v].Text, "#{") && inner[v].Decoded != "" {
					dep.path = inner[v].Decoded
				} else {
					dynPath = true
				}
			case "git", "github", "hex", "organization", "only", "runtime", "override", "optional", "env":
				hasLocalOrDepMarker = true
			}
		}
	}
	if !hasLocalOrDepMarker {
		return mixDep{}, openIdx, false, false
	}
	if !dep.inUmbrella && dep.path == "" {
		dep.external = true
	}
	return dep, end, dynPath, true
}

// canonicalFingerprint returns a normalized token fingerprint of Elixir source ignoring comments and blank lines.
// Returns ("", false) if the file cannot be lexed cleanly (fail-closed).
func canonicalFingerprint(src []byte) (string, bool) {
	lx := exscan.Lex(src)
	if lx.Uncertain {
		return "", false
	}
	var sb strings.Builder
	prevNL := true // trim leading newlines
	for _, tk := range lx.Tokens {
		if tk.Kind == exscan.Newline {
			if !prevNL {
				sb.WriteByte('\n')
				prevNL = true
			}
			continue
		}
		prevNL = false
		sb.WriteByte(byte('0' + tk.Kind))
		sb.WriteByte(':')
		sb.WriteString(tk.Text)
		sb.WriteByte('\x00')
	}
	return strings.TrimRight(sb.String(), "\n"), true
}

func canonicalEqual(base, head tree.Tree, f string) bool {
	if base == nil || head == nil || !base.Has(f) || !head.Has(f) {
		return false
	}
	bb, err1 := base.Read(f)
	hb, err2 := head.Read(f)
	if err1 != nil || err2 != nil {
		return false
	}
	fb, ok1 := canonicalFingerprint(bb)
	fh, ok2 := canonicalFingerprint(hb)
	return ok1 && ok2 && fb == fh
}

func outside(p string) bool {
	return p == ".." || strings.HasPrefix(p, "../") || strings.HasPrefix(p, "/")
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// matchTestPattern matches a file basename against a Mix test_pattern (default "*_test.exs").
func matchTestPattern(pattern, base string) bool {
	ok, err := path.Match(pattern, base)
	return err == nil && ok
}
