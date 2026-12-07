package zig

import (
	"path"
	"slices"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/tree"
)

func (e *Eco) ClassifyChange(f string, base, head tree.Tree, a *eco.Analysis) ([]model.Widening, bool) {
	dir := path.Dir(f)
	manifestFile := isManifest(f)
	if !manifestFile {
		// Orphan .zig file outside every Zig project when the repo has Zig projects (and not imported by any Zig project):
		// fail closed at full scope; stray .zig files in repos with NO Zig projects are left to general rules.
		if path.Ext(f) == ".zig" && a != nil && len(a.Projects) > 0 && a.Roles[f] == "" {
			if _, ok := eco.NearestProject(a.Projects, dir); !ok && nearest(e.projectsOf(base), dir) == nil {
				return []model.Widening{{
					Path: f, Tier: model.TierFull, Reason: model.ReasonUnreferenced,
					Detail: "Zig source is outside every Zig project",
				}}, true
			}
		}
		return nil, false
	}

	before, after := e.projectsOf(base), e.projectsOf(head)
	old, cur := before[dir], after[dir]
	if old == nil && cur == nil {
		return nil, false
	}

	reason, detail := model.ReasonManifestChanged, "Zig manifest changed"
	switch path.Base(f) {
	case "build.zig":
		detail = "build.zig changed"
		if old != nil && cur != nil && old.opaque == "" && cur.opaque == "" && old.bm != nil && cur.bm != nil {
			if old.bm.canonical == cur.bm.canonical {
				return nil, true
			}
		}
	case "build.zig.zon":
		detail = "build.zig.zon changed"
		if old != nil && cur != nil && old.opaque == "" && cur.opaque == "" && old.zm != nil && cur.zm != nil {
			if old.zm.canonical == cur.zm.canonical {
				return nil, true
			}
		}
	}
	for _, p := range []*project{cur, old} {
		if p != nil && p.opaque != "" {
			reason, detail = model.ReasonConfigIsCode, p.opaque
			break
		}
	}

	dirs := map[string]bool{}
	for _, p := range []*project{old, cur} {
		if p != nil {
			dirs[p.dir] = true
		}
	}
	// Adding or removing a nested manifest changes the enclosing project's ownership of the subtree.
	if old == nil || cur == nil {
		for _, side := range []map[string]*project{before, after} {
			if up := nearest(side, path.Dir(dir)); dir != "." && up != nil {
				dirs[up.dir] = true
			}
		}
	}

	// Propagate to in-repository consumers depending on any affected Zig project via local build.zig.zon paths. An opaque
	// project is a consumer like any other: what its build.zig reads outside its directory is in the graph (helper imports,
	// local dependencies), so a manifest change elsewhere does not widen it.
	for changed := true; changed; {
		changed = false
		for _, side := range []map[string]*project{before, after} {
			for d, p := range side {
				if dirs[d] {
					continue
				}
				for target := range dirs {
					if slices.Contains(p.deps, target) || matchesMissing(target, p.missing) {
						dirs[d], changed = true, true
						break
					}
				}
			}
		}
	}

	scopes := make([]string, 0, len(dirs))
	for d := range dirs {
		scopes = append(scopes, d)
	}
	slices.Sort(scopes)
	ws := make([]model.Widening, 0, len(scopes))
	for _, d := range scopes {
		ws = append(ws, model.Widening{
			Tier: model.TierModule, Reason: reason, Path: f, Scope: d, Eco: Name,
			Exact: true, Detail: detail, Seeds: []string{sharedNode(d)},
		})
	}
	return ws, true
}

func matchesMissing(dir string, missing []string) bool {
	for _, m := range missing {
		if eco.Within(dir, m) {
			return true
		}
	}
	return false
}
