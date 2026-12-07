package elixir

import (
	"path"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/glob"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

// ClassifyChange claims Mix manifests, lockfiles, Elixir configuration files, Mix-compiled Erlang/Leex/Yecc
// sources under src/, and unreferenced templates or priv/** assets so umbrella and path consumers are never missed.
// Source and test .ex/.exs files are left to the graph walk (and selector's unreferenced-file rule for orphans).
func (*Eco) ClassifyChange(f string, base, head tree.Tree, a *eco.Analysis) ([]model.Widening, bool) {
	if skipPath(f) {
		return nil, false
	}
	baseName := path.Base(f)
	dir := path.Dir(f)
	ext := path.Ext(baseName)

	// Fast filter: only load repos when the file could be claimed by Elixir.
	maybeErl := ext == ".erl" || ext == ".hrl" || ext == ".xrl" || ext == ".yrl"
	maybeTmpl := isTemplateExt(f)
	maybePriv := hasPathSeg(dir, "priv")
	switch {
	case baseName == "mix.exs", baseName == "mix.lock", isHarmlessConfig(baseName), ext == ".exs", maybeErl, maybeTmpl, maybePriv:
	default:
		return nil, false
	}

	rb, rh := classifyRepo(base), classifyRepo(head)
	if rb == nil && rh == nil {
		return nil, false
	}
	sides := []*repo{rb, rh}

	switch {
	case baseName == "mix.exs":
		var old, cur *project
		if rb != nil {
			old = rb.projs[dir]
		}
		if rh != nil {
			cur = rh.projs[dir]
		}
		if old == nil && cur == nil {
			return nil, false // mix.exs under test/fixtures data dir: not a Mix project
		}
		if old != nil && cur != nil && old.opaque == "" && cur.opaque == "" && canonicalEqual(base, head, f) {
			return nil, true
		}
		s := newScopes(sides)
		s.addWithUmbrella(dir)
		reason := model.ReasonManifestChanged
		detail := "mix.exs changed"
		for _, p := range []*project{old, cur} {
			if p != nil && p.opaque != "" {
				reason = model.ReasonConfigIsCode
				detail = "mix.exs changed (" + p.opaque + ")"
				s.tree[dir] = true
			}
		}
		if old == nil || cur == nil {
			// A Mix project appeared or disappeared: notify the enclosing Mix project (if any).
			for _, r := range sides {
				if dir != "." {
					if up := r.nearest(path.Dir(dir)); up != nil {
						s.addWithUmbrella(up.dir)
					}
				}
			}
		}
		s.dependents()
		return s.widenings(reason, f, detail), true

	case baseName == "mix.lock":
		s := newScopes(sides)
		claimed := false
		for _, r := range sides {
			if r == nil {
				continue
			}
			for _, owner := range r.lockOwners[f] {
				claimed = true
				s.addWithUmbrella(owner)
				if p := r.projs[owner]; p != nil && p.opaque != "" {
					s.tree[owner] = true
				}
			}
		}
		if !claimed {
			return nil, false
		}
		s.dependents()
		return s.widenings(model.ReasonLockChanged, f, "mix.lock at level L0 (resolved versions not compared)"), true

	case isHarmlessConfig(baseName):
		for _, r := range sides {
			if r != nil && r.projs[dir] != nil {
				return nil, true
			}
		}
		return nil, false
	}

	if ext == ".exs" {
		// Claim Mix configuration scripts under a project's config/ directory or explicit config_path.
		s := newScopes(sides)
		claimed := false
		for _, r := range sides {
			if r == nil {
				continue
			}
			for _, owner := range r.cfgFiles[f] {
				claimed = true
				s.addWithUmbrella(owner)
				if p := r.projs[owner]; p != nil && p.opaque != "" {
					s.tree[owner] = true
				}
			}
			for _, cdir := range sortedKeys(r.cfgDirOwner) {
				if !eco.Within(dir, cdir) {
					continue
				}
				for _, owner := range r.cfgDirOwner[cdir] {
					claimed = true
					s.addWithUmbrella(owner)
					if p := r.projs[owner]; p != nil && p.opaque != "" {
						s.tree[owner] = true
					}
				}
			}
		}
		if claimed {
			if canonicalEqual(base, head, f) {
				return nil, true
			}
			s.dependents()
			return s.widenings(model.ReasonTestConfig, f, "Mix configuration file changed"), true
		}
	}

	switch {
	case maybeErl:
		// Mix compiles src/*.{erl,hrl,xrl,yrl} into BEAM modules shared with umbrella and path consumers.
		s := newScopes(sides)
		claimed := false
		for _, r := range sides {
			if r == nil {
				continue
			}
			p := r.nearest(dir)
			if p != nil && isErlangSrc(f, p) && r.inElixir(f, p.dir) {
				claimed = true
				s.addWithUmbrella(p.dir)
			}
		}
		if !claimed {
			return nil, false
		}
		s.dependents()
		return s.widenings(model.ReasonUnknownFile, f, "Mix Erlang/Leex/Yecc source changed (compiled into BEAM and shared with dependents)"), true

	case maybeTmpl || maybePriv:
		// Unreferenced templates (.eex/.heex/.leex/.sface) and priv/** assets can be read by the app or its
		// umbrella/path consumers (e.g. Application.app_dir(:core, "priv/...")). Files already wired in the graph
		// (@external_resource, EEx.*_file, embed_templates) stay selective and are not claimed here.
		if hasIncomingEdge(f, a) {
			return nil, false
		}
		s := newScopes(sides)
		claimed := false
		for _, r := range sides {
			if r == nil {
				continue
			}
			p := r.nearest(dir)
			if p == nil || !r.inElixir(f, p.dir) {
				continue
			}
			if (maybeTmpl && isTemplateExt(f)) || (maybePriv && inPrivDir(f, p)) {
				claimed = true
				s.addWithUmbrella(p.dir)
			}
		}
		if !claimed {
			return nil, false
		}
		s.dependents()
		return s.widenings(model.ReasonUnreferenced, f, "unreferenced Mix template or priv asset (may be loaded by this app or its dependents)"), true
	}

	return nil, false
}

func hasPathSeg(dir, seg string) bool {
	if dir == seg {
		return true
	}
	for _, s := range splitPath(dir) {
		if s == seg {
			return true
		}
	}
	return false
}

func splitPath(p string) []string {
	var out []string
	start := 0
	for i := 0; i < len(p); i++ {
		if p[i] == '/' {
			if i > start {
				out = append(out, p[start:i])
			}
			start = i + 1
		}
	}
	if start < len(p) {
		out = append(out, p[start:])
	}
	return out
}

func hasIncomingEdge(f string, a *eco.Analysis) bool {
	if a == nil {
		return false
	}
	for _, e := range a.Edges {
		if e.To == f {
			return true
		}
		if e.Kind == model.EdgePattern {
			if pat, err := glob.Compile(e.To); err == nil && pat.Match(f) {
				return true
			}
		}
	}
	return false
}

type scopes struct {
	sides []*repo
	exact map[string]bool
	tree  map[string]bool
}

func newScopes(sides []*repo) *scopes {
	return &scopes{sides: sides, exact: map[string]bool{}, tree: map[string]bool{}}
}

func (s *scopes) addWithUmbrella(dir string) {
	s.exact[dir] = true
	for _, r := range s.sides {
		if r == nil {
			continue
		}
		for _, child := range r.umbrellaOf[dir] {
			s.exact[child] = true
		}
	}
}

func (s *scopes) dependents() {
	for changed := true; changed; {
		changed = false
		cur := sortedKeys(s.exact)
		for _, r := range s.sides {
			if r == nil {
				continue
			}
			for _, d := range cur {
				for _, dep := range r.directDependents(d) {
					if !s.exact[dep] {
						s.addWithUmbrella(dep)
						changed = true
					}
				}
			}
		}
	}
}

func (s *scopes) widenings(reason, path, detail string) []model.Widening {
	var ws []model.Widening
	for _, d := range sortedKeys(s.tree) {
		ws = append(ws, model.Widening{
			Tier:   model.TierModule,
			Reason: reason,
			Path:   path,
			Scope:  d,
			Eco:    Name,
			Detail: detail,
		})
	}
	for _, d := range sortedKeys(s.exact) {
		if s.tree[d] {
			continue
		}
		ws = append(ws, model.Widening{
			Tier:   model.TierModule,
			Reason: reason,
			Path:   path,
			Scope:  d,
			Eco:    Name,
			Exact:  true,
			Detail: detail,
		})
	}
	return ws
}

// repoLoads counts Mix repository models built (tests check the ClassifyChange memo).
var repoLoads atomic.Int64

// classifyMemo keeps the Mix model of the last trees ClassifyChange saw: the selector classifies every changed file
// against the same base and head trees, and building the model walks the whole tree and lexes every mix.exs. Only trees
// held by pointer are memoized (a commit tree is immutable; a working tree is a new snapshot per selection), and the
// entry keeps its tree alive, so a pointer is never reused for another tree while it is cached.
var classifyMemo struct {
	sync.Mutex
	entries []memoEntry
}

type memoEntry struct {
	t tree.Tree
	r *repo
}

const classifyMemoSize = 4

func classifyRepo(t tree.Tree) *repo {
	if t == nil {
		return nil
	}
	if reflect.ValueOf(t).Kind() != reflect.Pointer {
		return loadRepo(t)
	}
	classifyMemo.Lock()
	for _, e := range classifyMemo.entries {
		if e.t == t {
			classifyMemo.Unlock()
			return e.r
		}
	}
	classifyMemo.Unlock()
	r := loadRepo(t)
	classifyMemo.Lock()
	defer classifyMemo.Unlock()
	classifyMemo.entries = append(classifyMemo.entries, memoEntry{t, r})
	if n := len(classifyMemo.entries); n > classifyMemoSize {
		classifyMemo.entries = slices.Delete(classifyMemo.entries, 0, n-classifyMemoSize)
	}
	return r
}
