package elixir

import (
	"path"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

// ClassifyChange claims Mix manifests, lockfiles, and Elixir configuration files.
// Source and test .ex/.exs files are left to the graph walk (and selector's unreferenced-file rule for orphans).
func (*Eco) ClassifyChange(f string, base, head tree.Tree, _ *eco.Analysis) ([]model.Widening, bool) {
	if skipPath(f) {
		return nil, false
	}
	baseName := path.Base(f)
	dir := path.Dir(f)

	// Fast filter: only inspect repos when the file name can possibly be a Mix manifest, lockfile, or Elixir config.
	switch {
	case baseName == "mix.exs", baseName == "mix.lock", isHarmlessConfig(baseName), path.Ext(baseName) == ".exs":
	default:
		return nil, false
	}

	rb, rh := loadRepo(base), loadRepo(head)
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

	case path.Ext(baseName) == ".exs":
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
		if !claimed {
			return nil, false
		}
		if canonicalEqual(base, head, f) {
			return nil, true
		}
		s.dependents()
		return s.widenings(model.ReasonTestConfig, f, "Mix configuration file changed"), true
	}

	return nil, false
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
