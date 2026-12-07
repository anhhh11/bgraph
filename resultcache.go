package bgraph

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/qxbao/bgraph/internal/audit"
	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/dart"
	"github.com/qxbao/bgraph/internal/eco/golang"
	"github.com/qxbao/bgraph/internal/eco/node"
	"github.com/qxbao/bgraph/internal/eco/python"
	"github.com/qxbao/bgraph/internal/eco/ruby"
	"github.com/qxbao/bgraph/internal/graph"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/resultcache"
	"github.com/qxbao/bgraph/internal/rules"
	"github.com/qxbao/bgraph/internal/selector"
	"github.com/qxbao/bgraph/internal/tree"
)

// PassedUnit identifies a verified passing test unit for Index.RecordPassedResults.
type PassedUnit struct {
	Unit       string
	DurationMs int64
}

func (ix *Index) resultStore() (*resultcache.Store, error) {
	if ix.stateDir == "" {
		return nil, errors.New("result cache requires a state directory")
	}
	ix.resCacheMu.Lock()
	defer ix.resCacheMu.Unlock()
	if ix.resCache != nil {
		return ix.resCache, nil
	}
	st, err := resultcache.Open(ix.stateDir)
	if err != nil {
		return nil, err
	}
	ix.resCache = st
	return st, nil
}

func (ix *Index) closeResultStore() {
	ix.resCacheMu.Lock()
	st := ix.resCache
	ix.resCache = nil
	ix.resCacheMu.Unlock()
	if st != nil {
		_ = st.Close()
	}
}

func resultEnvHash(rulesKey string) string {
	h := sha256.New()
	_, _ = h.Write([]byte("os=" + runtime.GOOS + "\x00arch=" + runtime.GOARCH + "\x00rules=" + rulesKey))
	return hex.EncodeToString(h.Sum(nil))
}

// computeUnitFingerprint computes the deterministic TASTING fingerprint and Verifying Trace (VT) for u on tree t.
// Returns non-empty why whenever any fail-closed invariant refuses caching (unresolved/dynamic/pattern/fixture edges,
// missing file OIDs, or union-graph unresolved coverage).
func computeUnitFingerprint(headGraph, unionGraph *graph.Graph, t tree.Tree, rulesKey string, u model.TestUnit, setup runnerSetup) (fp string, trace []resultcache.TraceEntry, why string) {
	if t == nil {
		return "", nil, "no head tree"
	}
	if u.Whole {
		return "", nil, "whole-project unit"
	}
	roots := u.Files
	if len(roots) == 0 && u.ID != "" {
		roots = []string{u.ID}
	}
	nodes, edges, unsafe := headGraph.ForwardClosure(roots)
	if unsafe != "" {
		return "", nil, unsafe
	}
	if unionGraph != nil {
		if len(unionGraph.BadPatterns()) > 0 {
			return "", nil, "union graph contains invalid glob patterns"
		}
		nodeSet := make(map[string]bool, len(nodes))
		for _, n := range nodes {
			nodeSet[n] = true
		}
		for _, ur := range unionGraph.Unresolved {
			if nodeSet[ur.File] {
				return "", nil, fmt.Sprintf("union graph has unresolved %s import in %s", ur.Class, ur.File)
			}
			if ur.ScopeTier == model.TierFull {
				return "", nil, fmt.Sprintf("union graph has repo-wide unresolved %s import in %s", ur.Class, ur.File)
			}
			if ur.ScopeTier != model.TierNone {
				for _, n := range nodes {
					if !strings.HasPrefix(n, "<") && eco.Within(n, ur.ScopeDir) {
						return "", nil, fmt.Sprintf("union graph unresolved %s import in %s covers closure scope %q", ur.Class, ur.File, ur.ScopeDir)
					}
				}
			}
		}
	}

	fileOIDs := make(map[string]string, len(nodes))
	fileDirs := make([]string, 0, 8)
	seenDir := map[string]bool{}
	addDir := func(d string) {
		if d == "" {
			d = "."
		}
		if !seenDir[d] {
			seenDir[d] = true
			fileDirs = append(fileDirs, d)
		}
	}
	addDir(u.Project)
	for _, n := range nodes {
		if strings.HasPrefix(n, "<") {
			continue
		}
		if !t.Has(n) {
			return "", nil, "closure file missing in head tree: " + n
		}
		oid := t.Key(n)
		if oid == "" {
			return "", nil, "closure file has no OID: " + n
		}
		fileOIDs[n] = oid
		addDir(pathDir(n))
	}

	lockAndConfigOIDs := map[string]string{}
	for _, p := range headGraph.RoleFiles(model.RoleLock, model.RoleManifest, model.RoleConfig) {
		if strings.HasPrefix(p, "<") || !t.Has(p) {
			continue
		}
		pdir := pathDir(p)
		covers := false
		for _, fd := range fileDirs {
			if eco.Within(fd, pdir) {
				covers = true
				break
			}
		}
		if !covers {
			continue
		}
		oid := t.Key(p)
		if oid == "" {
			return "", nil, "lock/config file has no OID: " + p
		}
		lockAndConfigOIDs[p] = oid
	}
	if t.Has(rules.FileName) {
		if oid := t.Key(rules.FileName); oid != "" {
			lockAndConfigOIDs[rules.FileName] = oid
		}
	}

	runnerStr := strings.Join([]string{u.Eco, u.Runner, u.Project, u.Package, u.Config, setup.key}, "\x1f")
	fp, trace, err := resultcache.ComputeFingerprint(resultcache.FingerprintInput{
		UnitID:            u.ID,
		Nodes:             nodes,
		Edges:             edges,
		FileOIDs:          fileOIDs,
		LockAndConfigOIDs: lockAndConfigOIDs,
		RunnerSetup:       runnerStr,
		EnvHash:           resultEnvHash(rulesKey),
	})
	if err != nil {
		return "", nil, err.Error()
	}
	return fp, trace, ""
}

// RecordPassedResults computes TASTING fingerprints and Verifying Traces (VT) at rev ("" = working tree) for each
// passed unit and persists verified entries in the state directory's SQLite result cache. Units that fail any
// fail-closed gate (unresolved/dynamic/pattern/fixture edges, whole-project units) are silently skipped.
func (ix *Index) RecordPassedResults(ctx context.Context, rev string, units []PassedUnit) (int, error) {
	if len(units) == 0 {
		return 0, nil
	}
	st, err := ix.resultStore()
	if err != nil {
		return 0, err
	}
	an, err := ix.analyzeRev(ctx, rev)
	if err != nil {
		return 0, err
	}
	return ix.recordUnitsOnAnalyzed(st, an, units, true)
}

func (ix *Index) recordUnitsOnAnalyzed(st *resultcache.Store, an *analyzed, units []PassedUnit, passed bool) (int, error) {
	headGraph := graph.Build(append(slices.Clone(an.Analyses), eco.LinkAnalysis(an.Tree))...)
	var allUnits []model.TestUnit
	for _, a := range an.Analyses {
		allUnits = append(allUnits, a.Tests...)
	}
	byID := map[string]model.TestUnit{}
	for _, u := range selector.DedupUnits(allUnits) {
		byID[u.ID] = u
	}
	now := time.Now().UTC()
	recorded := 0
	for _, pu := range units {
		u, ok := byID[pu.Unit]
		if !ok || u.Whole {
			continue
		}
		setup := ix.runnerSetupOf(an.Rules, u.Runner, u.Project)
		fp, trace, why := computeUnitFingerprint(headGraph, nil, an.Tree, an.RulesKey, u, setup)
		if why != "" {
			continue
		}
		if err := st.Put(resultcache.Entry{
			UnitID:      u.ID,
			Fingerprint: fp,
			Passed:      passed,
			DurationMs:  pu.DurationMs,
			RecordedAt:  now,
			Trace:       trace,
		}); err != nil {
			return recorded, err
		}
		recorded++
	}
	return recorded, nil
}

// RecordAuditResults ingests parsed test-runner results into the TASTING verifying-trace cache.
// Fail-closed rules:
//   - Any mapped failing unit is recorded as passed=false (poisoning any prior pass on that exact fingerprint as flaky).
//   - If ANY failure in results is unmapped, zero passing units are recorded (fail-closed).
//   - Only units with unambiguously mapped passing cases, zero failures, and clean TASTING closures are recorded as passed=true.
func (ix *Index) RecordAuditResults(ctx context.Context, ch Change, results []AuditResult) (int, error) {
	if len(results) == 0 {
		return 0, nil
	}
	st, err := ix.resultStore()
	if err != nil {
		return 0, err
	}
	rev := ""
	if !ch.Worktree && ch.Head != "" {
		rev = ch.Head
	}
	an, err := ix.analyzeRev(ctx, rev)
	if err != nil {
		return 0, err
	}

	var known, fileProjects []string
	fileUnits := map[string][]string{}
	byPkg := map[string][]model.TestUnit{}
	for _, a := range an.Analyses {
		for _, u := range a.Tests {
			switch u.Eco {
			case node.Name, python.Name, ruby.Name, dart.Name:
				if !slices.Contains(fileProjects, u.Project) {
					fileProjects = append(fileProjects, u.Project)
				}
			}
			for _, f := range u.Files {
				if !strings.HasPrefix(f, "<") {
					known = append(known, f)
					fileUnits[f] = addUniqueStr(fileUnits[f], u.ID)
					if !slices.Contains(fileProjects, u.Project) {
						fileProjects = append(fileProjects, u.Project)
					}
				}
			}
			if u.Eco == golang.Name && u.Package != "" {
				byPkg[u.Package] = append(byPkg[u.Package], u)
			}
		}
	}
	slices.Sort(known)
	known = slices.Compact(known)

	var altRoots []string
	if r, err := filepath.EvalSymlinks(ix.repo.Root); err == nil && r != ix.repo.Root {
		altRoots = append(altRoots, r)
	}
	vix := newVirtualAuditIndex(ix.repo.Root, altRoots, an)

	resolveCase := func(r AuditResult, m *audit.Mapper, resDir string, f audit.Failure) (unitID string, ok bool) {
		if f.Package != "" {
			if us := byPkg[f.Package]; len(us) == 1 {
				return us[0].ID, true
			}
			return "", false
		}
		if r.Format != audit.FormatTRX && len(known) > 0 {
			file, out := m.Map(f.Candidates)
			if out == audit.Mapped {
				if us := fileUnits[file]; len(us) == 1 {
					return us[0], true
				}
				return "", false
			}
			if out == audit.Ambiguous {
				return "", false
			}
		}
		matches, amb := vix.resolve(f, r.Format, resDir)
		if amb || len(matches) == 0 {
			return "", false
		}
		uid := matches[0].unit.ID
		for _, cand := range matches[1:] {
			if cand.unit.ID != uid {
				return "", false
			}
		}
		return uid, true
	}

	failedUnits := map[string]bool{}
	passedDur := map[string]int64{}
	unmappedFailure := false

	for _, r := range results {
		resDir := ""
		if r.Source != "" {
			if abs, err := filepath.Abs(filepath.Dir(r.Source)); err == nil {
				resDir = abs
			}
		}
		m := &audit.Mapper{Root: ix.repo.Root, AltRoots: altRoots, ResultsDir: resDir, Known: known, Projects: fileProjects}
		for _, f := range r.Failures {
			uid, ok := resolveCase(r, m, resDir, f)
			if !ok {
				unmappedFailure = true
				continue
			}
			failedUnits[uid] = true
		}
		for _, p := range r.Passed {
			f := audit.Failure{
				Test:       p.Test,
				Candidates: p.Candidates,
				Classname:  p.Classname,
				Suite:      p.Suite,
				Case:       p.Case,
				Storage:    p.Storage,
				Package:    p.Package,
			}
			uid, ok := resolveCase(r, m, resDir, f)
			if !ok {
				continue
			}
			passedDur[uid] += p.DurationMs
		}
	}

	// Poison any failed unit's fingerprint first (marks flaky if it previously passed on this exact fingerprint).
	if len(failedUnits) > 0 {
		failList := make([]PassedUnit, 0, len(failedUnits))
		for uid := range failedUnits {
			failList = append(failList, PassedUnit{Unit: uid})
		}
		slices.SortFunc(failList, func(a, b PassedUnit) int { return strings.Compare(a.Unit, b.Unit) })
		if _, err := ix.recordUnitsOnAnalyzed(st, an, failList, false); err != nil {
			return 0, err
		}
	}
	if unmappedFailure {
		return 0, nil
	}
	passList := make([]PassedUnit, 0, len(passedDur))
	for uid, dur := range passedDur {
		if failedUnits[uid] {
			continue
		}
		passList = append(passList, PassedUnit{Unit: uid, DurationMs: dur})
	}
	slices.SortFunc(passList, func(a, b PassedUnit) int { return strings.Compare(a.Unit, b.Unit) })
	return ix.recordUnitsOnAnalyzed(st, an, passList, true)
}

// applyResultCache elides precise selected units whose TASTING fingerprint and Verifying Trace (VT) hit a verified
// passing run in the state directory's SQLite store. Strictly opt-in (ch.ReusePassed) and strictly fail-closed.
func (ix *Index) applyResultCache(ch Change, in selector.Input, res selector.Result, rulesKey string, sel Selection) Selection {
	if !ch.ReusePassed || len(sel.Tests) == 0 {
		return sel
	}
	if sel.Scope == model.TierFull {
		return sel
	}
	for _, w := range sel.Widening {
		if w.Tier == model.TierFull || w.Reason == model.ReasonGlobalInput {
			return sel
		}
	}
	if ix.stateDir == "" || res.Graph == nil || len(res.HeadAnalyses) == 0 || in.HeadTree == nil {
		return sel
	}
	st, err := ix.resultStore()
	if err != nil {
		return sel
	}
	headGraph := graph.Build(res.HeadAnalyses...)
	always := dynamic.AlwaysRun(sel)
	ht := in.HeadTree
	oidAt := func(p string) string {
		if !ht.Has(p) {
			return ""
		}
		return ht.Key(p)
	}

	out := sel
	out.Tests = make([]model.SelectedTest, 0, len(sel.Tests))
	out.CachedPassed = slices.Clone(sel.CachedPassed)
	out.Notes = slices.Clone(sel.Notes)

	elided := 0
	for _, t := range sel.Tests {
		if t.Widened || t.Whole || t.ClassFilter || dynamic.AlwaysRunUnit(always, t.Unit) {
			out.Tests = append(out.Tests, t)
			continue
		}
		u := model.TestUnit{
			Eco:     res.UnitEco[t.Unit],
			ID:      t.Unit,
			Project: t.Project,
			Files:   t.Files,
			Runner:  t.Runner,
			Package: t.Package,
			Config:  t.Config,
		}
		setup := ix.runnerSetupOf(in.Rules, t.Runner, t.Project)
		fp, _, why := computeUnitFingerprint(headGraph, res.Graph, ht, rulesKey, u, setup)
		if why != "" {
			out.Tests = append(out.Tests, t)
			continue
		}
		entry, hit, _ := st.Lookup(t.Unit, fp, oidAt)
		if !hit {
			out.Tests = append(out.Tests, t)
			continue
		}
		out.CachedPassed = append(out.CachedPassed, model.CachedTest{
			Unit:        t.Unit,
			Fingerprint: fp,
			Recorded:    entry.RecordedAt,
			DurationMs:  entry.DurationMs,
			Reason:      fmt.Sprintf("verified passing verifying-trace cache hit (%d closure files)", len(entry.Trace)),
		})
		elided++
	}
	if elided == 0 {
		return sel
	}
	if len(out.Tests) == 0 && out.Scope != model.TierFull {
		out.Scope = model.TierNone
	}
	if out.IndexStats != nil {
		stats := make(map[string]int, len(out.IndexStats)+1)
		for k, v := range out.IndexStats {
			stats[k] = v
		}
		stats["cached_passed"] = len(out.CachedPassed)
		out.IndexStats = stats
	}
	out.Notes = append(out.Notes, fmt.Sprintf("result cache elided %d precise test unit(s) with verified passing traces", elided))
	return out
}
