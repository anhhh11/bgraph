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
	"strings"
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

// commitTree returns the memoized tree of commit oid. keep lists commit OIDs the caller is still using (the head of a
// selection while its base is fetched): when the memo is full they survive the eviction, so a tree handed out earlier keeps
// its OID (and with it its disk snapshots) and its analyses.
func (m *memo) commitTree(ctx context.Context, r *gitx.Repo, oid string, keep ...string) (*gitx.CommitTree, error) {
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
	if t0, ok := m.trees[oid]; ok { // fetched concurrently
		return t0, nil
	}
	if m.trees == nil {
		m.trees = map[string]*gitx.CommitTree{}
	}
	if len(m.trees) >= memoMaxTrees {
		m.evictExcept(keep)
	}
	m.trees[oid] = t
	if m.oids == nil {
		m.oids = map[tree.Tree]string{}
	}
	m.oids[t] = oid
	return t, nil
}

// evictExcept drops every tree (with its analyses) except the commits in keep (simple, deterministic). Call with m.mu held.
func (m *memo) evictExcept(keep []string) {
	kept := map[tree.Tree]bool{}
	trees := map[string]*gitx.CommitTree{}
	for _, k := range keep {
		if t, ok := m.trees[k]; ok {
			trees[k] = t
			kept[t] = true
		}
	}
	var oids map[tree.Tree]string
	var analyses map[memoKey]*eco.Analysis
	var files map[memoKey]string
	if len(kept) > 0 {
		oids = map[tree.Tree]string{}
		for t, o := range m.oids {
			if kept[t] {
				oids[t] = o
			}
		}
		analyses = map[memoKey]*eco.Analysis{}
		for k, a := range m.analyses {
			if kept[k.t] {
				analyses[k] = a
			}
		}
		files = map[memoKey]string{}
		for k, f := range m.files {
			if kept[k.t] {
				files[k] = f
			}
		}
	}
	m.trees, m.oids, m.analyses, m.files = trees, oids, analyses, files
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
	a := loadCached(file)
	wrote := false
	if a == nil {
		var err error
		a, err = e.Ecosystem.Analyze(ctx, t, sc)
		if err != nil {
			return nil, err
		}
		if isEmptyAnalysis(a) {
			wrote = saveEmptyMarker(file)
		} else {
			wrote = saveAnalysis(file, a)
		}
	}
	e.m.remember(k, a, file, wrote)
	return a, nil
}

// remember stores the analysis of k in memory; file is its snapshot (kept fresh by prune while the tree is memoized).
func (m *memo) remember(k memoKey, a *eco.Analysis, file string, wrote bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.analyses == nil {
		m.analyses = map[memoKey]*eco.Analysis{}
	}
	m.analyses[k] = a
	if file != "" && !isEmptyAnalysis(a) {
		if m.files == nil {
			m.files = map[memoKey]string{}
		}
		m.files[k] = file
	}
	if wrote {
		m.dirty = true
	}
}

func (e memoEco) ClassifyChange(p string, base, head tree.Tree, a *eco.Analysis) ([]model.Widening, bool) {
	return e.Ecosystem.ClassifyChange(p, base, head, a)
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

// emptyMarkerExt: an empty analysis is stored as a zero-byte <snapshot>.empty marker instead of a .gob, so a later process
// knows the ecosystem is cached for that commit (the prefetch can be skipped) without empty ecosystems filling the .gob cap.
const emptyMarkerExt = ".empty"

func emptyMarkerPath(file string) string {
	return strings.TrimSuffix(file, ".gob") + emptyMarkerExt
}

// loadCached loads a snapshot, or an empty analysis when the empty marker exists; nil → not cached (re-analyze).
func loadCached(file string) *eco.Analysis {
	if a := loadAnalysis(file); a != nil {
		return a
	}
	if file == "" {
		return nil
	}
	marker := emptyMarkerPath(file)
	if info, err := os.Stat(marker); err != nil || info.IsDir() {
		return nil
	}
	now := time.Now()
	_ = os.Chtimes(marker, now, now)
	return &eco.Analysis{Roles: map[string]model.Role{}}
}

// saveEmptyMarker records that the analysis behind file is empty; returns true when the marker was created.
func saveEmptyMarker(file string) bool {
	if file == "" {
		return false
	}
	marker := emptyMarkerPath(file)
	if os.MkdirAll(filepath.Dir(marker), 0o755) != nil {
		return false
	}
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return false
	}
	return f.Close() == nil
}

// isEmptyAnalysis reports whether an analysis carries no data; empty ecosystems return immediately on re-analysis,
// so they get a zero-byte marker instead of a .gob file, which keeps unrelated ecosystems from filling the snapshot cap.
func isEmptyAnalysis(a *eco.Analysis) bool {
	return a == nil ||
		len(a.Projects) == 0 &&
			len(a.Roles) == 0 &&
			len(a.Edges) == 0 &&
			len(a.Unresolved) == 0 &&
			len(a.Tests) == 0 &&
			len(a.Warnings) == 0
}

// maxSnapshots caps durable .gob files across all ecosystems (~20 full 11-ecosystem commits, or 220 single-ecosystem commits);
// maxSnapshotBytes caps their total size, so large monorepos keep fewer commits rather than an unbounded cache.
// maxEmptyMarkers caps the zero-byte empty-analysis markers. Pruning removes the least recently used first.
const (
	maxSnapshots     = 220
	maxSnapshotBytes = 512 << 20
	maxEmptyMarkers  = 2048
)

// staleTempAge: a tmp-*.gob older than this is left over from an interrupted write (a live write lasts milliseconds).
const staleTempAge = time.Hour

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

// cachedEcos returns the set of ecosystem names whose analysis of ct is already cached in memory or on disk. A disk
// snapshot counts only once it has been loaded (it is kept in memory for the Analyze that follows): a truncated or
// outdated file, or one pruned meanwhile by another process, must not make the caller skip the prefetch.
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
		if a := loadCached(file); a != nil {
			m.remember(memoKey{ct, e.Name(), rulesKey}, a, file, false)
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

// pruneSnapshots keeps the newest snapshots within maxSnapshots files and maxSnapshotBytes, the newest maxEmptyMarkers
// markers, and removes temp files left by interrupted writes.
func pruneSnapshots(dir string) {
	if pruneHook != nil {
		pruneHook(dir)
	}
	pruneSnapshotsBounded(dir, maxSnapshots, maxSnapshotBytes, maxEmptyMarkers)
}

func pruneSnapshotsLimit(dir string, limit int) {
	pruneSnapshotsBounded(dir, limit, maxSnapshotBytes, maxEmptyMarkers)
}

// pruneSnapshotsBounded keeps the most recently used .gob snapshots while there are at most limit of them and their total
// size stays within maxBytes (the newest one is always kept), keeps the newest markerLimit empty markers, and removes
// tmp-*.gob files older than staleTempAge (younger ones may be another process's write in progress; they never count).
func pruneSnapshotsBounded(dir string, limit int, maxBytes int64, markerLimit int) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	type fi struct {
		name string
		t    time.Time
		size int64
	}
	var snaps, markers []fi
	now := time.Now()
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		name := e.Name()
		switch {
		case strings.HasPrefix(name, "tmp-"):
			if filepath.Ext(name) == ".gob" && now.Sub(info.ModTime()) > staleTempAge {
				os.Remove(filepath.Join(dir, name))
			}
		case filepath.Ext(name) == ".gob":
			snaps = append(snaps, fi{name, info.ModTime(), info.Size()})
		case filepath.Ext(name) == emptyMarkerExt:
			markers = append(markers, fi{name, info.ModTime(), 0})
		}
	}
	newestFirst := func(fs []fi) {
		sort.Slice(fs, func(i, j int) bool { return fs[i].t.After(fs[j].t) })
	}
	newestFirst(snaps)
	var total int64
	for i, f := range snaps {
		total += f.size
		if i > 0 && (i >= limit || total > maxBytes) {
			os.Remove(filepath.Join(dir, f.name))
		}
	}
	if len(markers) > markerLimit {
		newestFirst(markers)
		for _, f := range markers[markerLimit:] {
			os.Remove(filepath.Join(dir, f.name))
		}
	}
}
