package bgraph

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/gitx"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/tree"
)

// memo keeps commit trees and their analysis results between Select calls (commit trees are immutable by OID). The working tree
// is not memoized: it changes between calls; its cost is reduced by the content-keyed scan cache.
type memo struct {
	mu       sync.Mutex
	trees    map[string]*gitx.CommitTree // commit OID → tree
	oids     map[tree.Tree]string        // tree → commit OID
	analyses map[memoKey]*eco.Analysis
	files    map[memoKey]string // memoKey → disk snapshot path for active in-memory LRU retention
	dirty    bool               // at least one snapshot was written since the last prune
	dir      string             // durable analysis snapshot directory; empty → memory only
}

type memoKey struct {
	t     tree.Tree
	eco   string
	rules string // contents of bgraph.toml used for analysis (the [[generated]] rules change the result)
}

const memoMaxTrees = 8

func (m *memo) commitTree(ctx context.Context, r *gitx.Repo, oid string) (*gitx.CommitTree, error) {
	m.mu.Lock()
	if t, ok := m.trees[oid]; ok {
		m.mu.Unlock()
		return t, nil
	}
	m.mu.Unlock()
	t, err := r.CommitTree(ctx, oid)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.trees == nil {
		m.trees = map[string]*gitx.CommitTree{}
	}
	if len(m.trees) >= memoMaxTrees {
		// Drop everything when full (simple, deterministic); along with the analyses of those trees.
		m.trees = map[string]*gitx.CommitTree{}
		m.oids = nil
		m.analyses = nil
		m.files = nil
	}
	m.trees[oid] = t
	if m.oids == nil {
		m.oids = map[tree.Tree]string{}
	}
	m.oids[t] = oid
	return t, nil
}

// memoEco wraps an ecosystem: the memoized Analyze of a commit tree is reused.
type memoEco struct {
	eco.Ecosystem
	m     *memo
	rules string
}

func (e memoEco) Analyze(ctx context.Context, t tree.Tree, sc eco.Scanner) (*eco.Analysis, error) {
	if _, ok := t.(*gitx.CommitTree); !ok {
		return e.Ecosystem.Analyze(ctx, t, sc)
	}
	k := memoKey{t, e.Name(), e.rules}
	e.m.mu.Lock()
	if a, ok := e.m.analyses[k]; ok {
		e.m.mu.Unlock()
		return a, nil
	}
	oid := e.m.oids[t]
	e.m.mu.Unlock()
	file := e.m.snapshotPath(e.Name(), e.Version(), oid, e.rules)
	a := loadAnalysis(file)
	wrote := false
	if a == nil {
		var err error
		a, err = e.Ecosystem.Analyze(ctx, t, sc)
		if err != nil {
			return nil, err
		}
		wrote = saveAnalysis(file, a)
	}
	e.m.mu.Lock()
	if e.m.analyses == nil {
		e.m.analyses = map[memoKey]*eco.Analysis{}
	}
	e.m.analyses[k] = a
	if file != "" && !isEmptyAnalysis(a) {
		if e.m.files == nil {
			e.m.files = map[memoKey]string{}
		}
		e.m.files[k] = file
	}
	if wrote {
		e.m.dirty = true
	}
	e.m.mu.Unlock()
	return a, nil
}

func (e memoEco) ClassifyChange(p string, base, head tree.Tree, a *eco.Analysis) ([]model.Widening, bool) {
	return e.Ecosystem.ClassifyChange(p, base, head, a)
}

func (e memoEco) NarrowChange(in eco.NarrowInput) eco.NarrowResult {
	n, ok := e.Ecosystem.(eco.Narrower)
	if !ok {
		return eco.NarrowResult{}
	}
	return n.NarrowChange(in)
}

// snapshotPath: the analysis snapshot file for (ecosystem, version, scanner version, link semantics of trees, commit, bgraph.toml).
func (m *memo) snapshotPath(ecoName, ver, oid, rules string) string {
	if m.dir == "" || oid == "" {
		return ""
	}
	h := sha256.Sum256([]byte(ecoName + "|" + ver + "|" + scancache.ScannerVersion + "|" + tree.LinkSemantics + "|" + oid + "|" + rules))
	return filepath.Join(m.dir, "analysis", ecoName+"-"+hex.EncodeToString(h[:16])+".gob")
}

// snapshotVersion changes when the eco.Analysis format changes.
const snapshotVersion = 1

type snapshot struct {
	Version  int
	Analysis eco.Analysis
}

// loadAnalysis loads a snapshot; any error → nil (re-analyze). A snapshot is only a speedup, never the sole source of truth:
// the key covers every input of the analysis (immutable commit, rules, analyzer and scanner versions).
func loadAnalysis(file string) *eco.Analysis {
	if file == "" {
		return nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var s snapshot
	if gob.NewDecoder(bytes.NewReader(b)).Decode(&s) != nil || s.Version != snapshotVersion {
		return nil
	}
	if s.Analysis.Roles == nil {
		s.Analysis.Roles = map[string]model.Role{}
	}
	now := time.Now()
	_ = os.Chtimes(file, now, now)
	return &s.Analysis
}

// isEmptyAnalysis reports whether an analysis carries no data; empty ecosystems return immediately on re-analysis,
// so skipping their .gob files prevents unrelated ecosystems from filling the snapshot cap.
func isEmptyAnalysis(a *eco.Analysis) bool {
	return a == nil ||
		len(a.Projects) == 0 &&
			len(a.Roles) == 0 &&
			len(a.Edges) == 0 &&
			len(a.Unresolved) == 0 &&
			len(a.Tests) == 0 &&
			len(a.Warnings) == 0
}

// maxSnapshots caps durable .gob files across all ecosystems (~20 full 11-ecosystem commits, or 220 single-ecosystem commits).
const maxSnapshots = 220

// saveAnalysis writes a non-empty analysis to a temp file then renames (retrying on Windows when antivirus holds the handle);
// errors are ignored. Returns true when a snapshot file was written. Pruning is deferred to memo.prune once per Select/analyzeRev.
func saveAnalysis(file string, a *eco.Analysis) bool {
	if file == "" || isEmptyAnalysis(a) {
		return false
	}
	dir := filepath.Dir(file)
	if os.MkdirAll(dir, 0o755) != nil {
		return false
	}
	var buf bytes.Buffer
	if gob.NewEncoder(&buf).Encode(snapshot{Version: snapshotVersion, Analysis: *a}) != nil {
		return false
	}
	tmp, err := os.CreateTemp(dir, "tmp-*.gob")
	if err != nil {
		return false
	}
	_, werr := tmp.Write(buf.Bytes())
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		os.Remove(tmp.Name())
		return false
	}
	for i := 0; i < 5; i++ {
		if err = os.Rename(tmp.Name(), file); err == nil {
			break
		}
		time.Sleep(time.Duration(20*(i+1)) * time.Millisecond)
	}
	if err != nil {
		os.Remove(tmp.Name())
		return false
	}
	return true
}

// cachedEcos returns the set of ecosystem names whose analysis of ct is already cached in memory or on disk.
func (m *memo) cachedEcos(ct *gitx.CommitTree, ecos []eco.Ecosystem, rulesKey string) map[string]bool {
	cached := make(map[string]bool, len(ecos))
	m.mu.Lock()
	oid := m.oids[ct]
	for _, e := range ecos {
		if _, ok := m.analyses[memoKey{ct, e.Name(), rulesKey}]; ok {
			cached[e.Name()] = true
		}
	}
	dir := m.dir
	m.mu.Unlock()
	if dir == "" || oid == "" || len(cached) == len(ecos) {
		return cached
	}
	for _, e := range ecos {
		if cached[e.Name()] {
			continue
		}
		file := m.snapshotPath(e.Name(), e.Version(), oid, rulesKey)
		if info, err := os.Stat(file); err == nil && !info.IsDir() {
			cached[e.Name()] = true
		}
	}
	return cached
}

// prune runs pruneSnapshots once after one or more new snapshots were written.
func (m *memo) prune() {
	m.mu.Lock()
	if !m.dirty || m.dir == "" {
		m.mu.Unlock()
		return
	}
	m.dirty = false
	dir := filepath.Join(m.dir, "analysis")
	active := make([]string, 0, len(m.files))
	for _, f := range m.files {
		active = append(active, f)
	}
	m.mu.Unlock()
	now := time.Now()
	for _, f := range active {
		_ = os.Chtimes(f, now, now)
	}
	pruneSnapshots(dir)
}

// pruneHook, when non-nil (tests only), is called whenever pruneSnapshots executes.
var pruneHook func(dir string)

// pruneSnapshots keeps the newest maxSnapshots files.
func pruneSnapshots(dir string) {
	if pruneHook != nil {
		pruneHook(dir)
	}
	pruneSnapshotsLimit(dir, maxSnapshots)
}

func pruneSnapshotsLimit(dir string, limit int) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type fi struct {
		name string
		t    time.Time
	}
	var fs []fi
	for _, e := range ents {
		if info, err := e.Info(); err == nil && !e.IsDir() && filepath.Ext(e.Name()) == ".gob" {
			fs = append(fs, fi{e.Name(), info.ModTime()})
		}
	}
	if len(fs) <= limit {
		return
	}
	sort.Slice(fs, func(i, j int) bool { return fs[i].t.After(fs[j].t) })
	for _, f := range fs[limit:] {
		os.Remove(filepath.Join(dir, f.name))
	}
}
