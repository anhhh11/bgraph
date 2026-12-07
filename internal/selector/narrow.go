package selector

import (
	"strings"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/graph"
	"github.com/qxbao/bgraph/internal/model"
)

// narrowWalk consults any ecosystem implementing eco.Narrower for modified regular source files that passed every
// fail-closed precondition. Returned skipEdges replace only the owning library's direct implicit edge for a narrowed
// file while keeping all other incoming edges (fixture_data, pattern, symlink, ...) active.
func narrowWalk(
	in Input,
	work []Changed,
	info map[string]*ChangeInfo,
	seeds []graph.Seed,
	baseRes, headRes []*eco.Analysis,
	g *graph.Graph,
	units []model.TestUnit,
	unitFiles map[string]bool,
) (map[graph.EdgeKey]bool, []graph.Seed) {
	hasNarrower := false
	for _, e := range in.Ecos {
		if _, ok := e.(eco.Narrower); ok {
			hasNarrower = true
			break
		}
	}
	if !hasNarrower || len(work) == 0 || in.BaseTree == nil || in.HeadTree == nil {
		return nil, nil
	}

	changedSeed := make(map[string]bool, len(seeds))
	nonChangedSeed := map[string]bool{}
	for _, sd := range seeds {
		if strings.HasPrefix(sd.Reason, "changed") {
			changedSeed[sd.Path] = true
		} else {
			nonChangedSeed[sd.Path] = true
		}
	}

	var skipEdges map[graph.EdgeKey]bool
	var extraSeeds []graph.Seed

	for _, c := range work {
		p := c.Path
		if c.Status != 'M' || c.OldMode != c.NewMode {
			continue
		}
		if c.NewMode != "" && c.NewMode != "100644" && c.NewMode != "100755" {
			continue
		}
		if !changedSeed[p] || nonChangedSeed[p] {
			continue
		}
		ci := info[p]
		if ci == nil || ci.Linked || ci.Global || ci.Rule || ci.Excluded || len(ci.Claimed) > 0 {
			continue
		}

		// Require exactly one ecosystem to claim p as RoleSource on both base and head, with no other ecosystem claiming p.
		ownerIdx := -1
		ambiguous := false
		for i, e := range in.Ecos {
			r := ci.Roles[e.Name()]
			if r[0] == "" && r[1] == "" {
				continue
			}
			if r[0] == model.RoleSource && r[1] == model.RoleSource && ownerIdx < 0 {
				ownerIdx = i
			} else {
				ambiguous = true
				break
			}
		}
		if ownerIdx < 0 || ambiguous {
			continue
		}
		narrower, ok := in.Ecos[ownerIdx].(eco.Narrower)
		if !ok {
			continue
		}

		nr := narrower.NarrowChange(eco.NarrowInput{
			Path:       p,
			BaseTree:   in.BaseTree,
			HeadTree:   in.HeadTree,
			Base:       baseRes[ownerIdx],
			Head:       headRes[ownerIdx],
			Scanner:    in.Scanner,
			Incoming:   g.Incoming,
			Unresolved: g.Unresolved,
		})
		if !nr.Narrowed || nr.SkipEdge.From == "" || nr.SkipEdge.To != p || nr.SkipEdge.Kind == "" {
			continue
		}

		cand := make([]graph.Seed, 0, len(nr.Seeds))
		for _, ns := range nr.Seeds {
			cand = append(cand, graph.Seed{Path: ns.Path, Reason: ns.Reason})
		}

		// Compile-safety guard: when the owning package has no test unit of its own (OwnUnit absent from units),
		// never narrow down to zero test units if the un-narrowed library node would reach at least one test unit
		// (ensuring any compile/type error inside the modified function body is still caught by a test build).
		if nr.OwnUnit == "" || !unitFiles[nr.OwnUnit] {
			if !reachesAnyUnit(g.Walk(cand), units) && reachesAnyUnit(g.Walk([]graph.Seed{{Path: nr.SkipEdge.From, Reason: "changed"}}), units) {
				continue
			}
		}

		if skipEdges == nil {
			skipEdges = map[graph.EdgeKey]bool{}
		}
		skipEdges[graph.EdgeKey{From: nr.SkipEdge.From, To: nr.SkipEdge.To, Kind: nr.SkipEdge.Kind}] = true
		extraSeeds = append(extraSeeds, cand...)
	}
	return skipEdges, extraSeeds
}

func reachesAnyUnit(reach graph.Reach, units []model.TestUnit) bool {
	if len(reach) == 0 {
		return false
	}
	for _, u := range units {
		if _, ok := ReachedFile(u, reach); ok {
			return true
		}
	}
	return false
}
