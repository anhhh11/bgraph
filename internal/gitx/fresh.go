package gitx

import (
	"crypto/sha256"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/qxbao/bgraph/internal/tree"
)

// racyWindow guards against same-second / coarse-tick filesystem timestamp collisions
// (matching git's racy-git safety margin). Any watched entry whose mtime is within
// racyWindow of the snapshot start or validation time fails closed.
const racyWindow = 2 * time.Second

const (
	maxProbeRefEntries = 512
	maxProbeEntries    = 16384
	maxProbeScanDirs   = 1024
	maxIndexHashBytes  = 4 << 20
)

type statStamp struct {
	exists bool
	size   int64
	mtime  int64 // Unix nanoseconds
	ctime  int64 // Unix nanoseconds (Unix ctime; Windows CreationTime)
	fmode  uint32
	extra  platformStat
}

type watchedPath struct {
	path  string
	stamp statStamp
}

// FreshProbe records platform-native file metadata snapshots so repeated calls on an
// open Repo can verify fail-closed whether git refs and/or the working tree are unchanged.
// A nil FreshProbe is never fresh (always fails closed).
type FreshProbe struct {
	capturedAt   time.Time
	indexPath    string
	indexStamp   statStamp
	hasIndexHash bool
	indexHash    [32]byte      // content SHA-256 of .git/index when racy at capture (e.g. git diff stat-cache refresh)
	fast         []watchedPath // git metadata, directories, dirty/changed paths (checked sequentially first)
	bulk         []watchedPath // remaining tracked files (checked in parallel when large)
}

func isRacy(st statStamp, capturedAt, now time.Time) bool {
	if !st.exists {
		return false
	}
	if capturedAt.UnixNano()-st.mtime < int64(racyWindow) {
		return true
	}
	if now.UnixNano()-st.mtime < int64(racyWindow) {
		return true
	}
	return false
}

func checkWatched(w watchedPath, capturedAt, now time.Time) bool {
	if isRacy(w.stamp, capturedAt, now) {
		return false
	}
	cur, ok := lstatStamp(w.path)
	if !ok || cur != w.stamp {
		return false
	}
	if isRacy(cur, capturedAt, now) {
		return false
	}
	return true
}

func (p *FreshProbe) checkIndex(now time.Time) bool {
	if p.indexPath == "" {
		return true
	}
	cur, ok := lstatStamp(p.indexPath)
	if !ok || cur != p.indexStamp {
		return false
	}
	if !isRacy(p.indexStamp, p.capturedAt, now) && !isRacy(cur, p.capturedAt, now) {
		return true
	}
	if !p.hasIndexHash {
		return false
	}
	b, err := os.ReadFile(p.indexPath)
	if err != nil {
		return false
	}
	return sha256.Sum256(b) == p.indexHash
}

// Fresh reports whether every watched path still matches its captured stat metadata
// and lies outside the 2-second racy window. Any mismatch, stat error, or racy timestamp
// returns false (fail-closed).
func (p *FreshProbe) Fresh(now time.Time) bool {
	if p == nil {
		return false
	}
	if !p.checkIndex(now) {
		return false
	}
	for _, w := range p.fast {
		if !checkWatched(w, p.capturedAt, now) {
			return false
		}
	}
	if len(p.bulk) == 0 {
		return true
	}
	if len(p.bulk) <= 256 {
		for _, w := range p.bulk {
			if !checkWatched(w, p.capturedAt, now) {
				return false
			}
		}
		return true
	}
	workers := min(8, max(2, runtime.NumCPU()))
	chunk := (len(p.bulk) + workers - 1) / workers
	var stale atomic.Bool
	var wg sync.WaitGroup
	for start := 0; start < len(p.bulk); start += chunk {
		end := min(start+chunk, len(p.bulk))
		wg.Add(1)
		go func(slice []watchedPath) {
			defer wg.Done()
			for _, w := range slice {
				if stale.Load() {
					return
				}
				if !checkWatched(w, p.capturedAt, now) {
					stale.Store(true)
					return
				}
			}
		}(p.bulk[start:end])
	}
	wg.Wait()
	return !stale.Load()
}

type probeBuilder struct {
	seen  map[string]struct{}
	fast  []watchedPath
	bulk  []watchedPath
	limit int
	fail  bool
}

func newProbeBuilder(limit int) *probeBuilder {
	return &probeBuilder{seen: make(map[string]struct{}, 64), limit: limit}
}

func (b *probeBuilder) add(p string, fast bool) {
	if b.fail || p == "" {
		return
	}
	p = filepath.Clean(p)
	if _, dup := b.seen[p]; dup {
		return
	}
	if len(b.seen) >= b.limit {
		b.fail = true
		return
	}
	st, ok := lstatStamp(p)
	if !ok {
		b.fail = true
		return
	}
	b.seen[p] = struct{}{}
	w := watchedPath{path: p, stamp: st}
	if fast {
		b.fast = append(b.fast, w)
	} else {
		b.bulk = append(b.bulk, w)
	}
}

func (r *Repo) addRefsToBuilder(b *probeBuilder) {
	if r.gitDir == "" || r.commonDir == "" {
		b.fail = true
		return
	}
	// Fail closed on reftable ref storage backend.
	if _, err := os.Stat(filepath.Join(r.commonDir, "reftable")); err == nil {
		b.fail = true
		return
	}
	if r.gitDir != r.commonDir {
		if _, err := os.Stat(filepath.Join(r.gitDir, "reftable")); err == nil {
			b.fail = true
			return
		}
	}

	headPath := filepath.Join(r.gitDir, "HEAD")
	b.add(headPath, true)
	if data, err := os.ReadFile(headPath); err == nil {
		line := strings.TrimSpace(string(data))
		if strings.HasPrefix(line, "ref:") {
			ref := strings.TrimSpace(strings.TrimPrefix(line, "ref:"))
			if ref != "" && !strings.Contains(ref, "..") && !filepath.IsAbs(ref) {
				relRef := filepath.FromSlash(ref)
				b.add(filepath.Join(r.commonDir, relRef), true)
				b.add(filepath.Dir(filepath.Join(r.commonDir, relRef)), true)
				if r.gitDir != r.commonDir {
					b.add(filepath.Join(r.gitDir, relRef), true)
				}
			}
		}
	}

	b.add(filepath.Join(r.commonDir, "packed-refs"), true)
	b.add(filepath.Join(r.commonDir, "config"), true)
	b.add(filepath.Join(r.commonDir, "shallow"), true)
	if r.gitDir != r.commonDir {
		b.add(filepath.Join(r.gitDir, "packed-refs"), true)
		b.add(filepath.Join(r.gitDir, "config"), true)
		b.add(filepath.Join(r.gitDir, "shallow"), true)
	}
	for _, name := range []string{
		"MERGE_HEAD", "REBASE_HEAD", "CHERRY_PICK_HEAD",
		"REVERT_HEAD", "BISECT_LOG", "FETCH_HEAD", "ORIG_HEAD",
	} {
		b.add(filepath.Join(r.gitDir, name), true)
	}

	refCount := 0
	walkRefs := func(refsRoot string) {
		if _, err := os.Stat(refsRoot); err != nil {
			b.add(refsRoot, true)
			return
		}
		err := filepath.WalkDir(refsRoot, func(p string, _ fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			refCount++
			if refCount > maxProbeRefEntries {
				b.fail = true
				return fs.SkipAll
			}
			b.add(p, true)
			if b.fail {
				return fs.SkipAll
			}
			return nil
		})
		if err != nil {
			b.fail = true
		}
	}
	walkRefs(filepath.Join(r.commonDir, "refs"))
	if r.gitDir != r.commonDir {
		if _, err := os.Stat(filepath.Join(r.gitDir, "refs")); err == nil {
			walkRefs(filepath.Join(r.gitDir, "refs"))
		}
	}
}

// CaptureRefsProbe captures stat metadata for git refs and repository state.
// capturedAt must be recorded before the git command whose output is being cached.
// Returns nil when the repository cannot be safely probed (fail-closed).
func (r *Repo) CaptureRefsProbe(capturedAt time.Time) *FreshProbe {
	b := newProbeBuilder(maxProbeRefEntries + 64)
	r.addRefsToBuilder(b)
	if b.fail {
		return nil
	}
	return &FreshProbe{capturedAt: capturedAt, fast: b.fast}
}

// CaptureWorkTreeProbe captures stat metadata for git refs, index, directories, dirty/deleted paths,
// and tracked/untracked entries in wt. capturedAt must be recorded before calling Repo.Snapshot.
// Returns nil when the working tree cannot be safely probed (submodules, broken/external symlinks,
// oversized directory tree, or stat error).
func (r *Repo) CaptureWorkTreeProbe(wt *WorkTree, ch Change, capturedAt time.Time) *FreshProbe {
	if wt == nil || len(wt.subs) > 0 {
		return nil
	}
	for _, l := range tree.LinksOf(wt) {
		if l.Problem != "" {
			return nil
		}
	}
	if len(wt.dirs) > maxProbeScanDirs || len(wt.entries)+len(wt.dirs)+len(ch.Files)+64 > maxProbeEntries {
		return nil
	}
	b := newProbeBuilder(maxProbeEntries)
	r.addRefsToBuilder(b)
	if b.fail {
		return nil
	}

	// Git index (verified with content SHA-256 fallback when racy because `git diff` can refresh
	// index stat-cache timestamps during Snapshot), exclude files, and root config/ignore files.
	indexPath := filepath.Clean(filepath.Join(r.gitDir, "index"))
	indexStamp, ok := lstatStamp(indexPath)
	if !ok {
		return nil
	}
	var hasIndexHash bool
	var indexHash [32]byte
	if indexStamp.exists && isRacy(indexStamp, capturedAt, time.Now()) && indexStamp.size <= maxIndexHashBytes {
		data, err := os.ReadFile(indexPath)
		if err != nil {
			return nil
		}
		afterStamp, ok := lstatStamp(indexPath)
		if !ok || afterStamp != indexStamp {
			return nil
		}
		indexHash = sha256.Sum256(data)
		hasIndexHash = true
	}
	b.seen[indexPath] = struct{}{}
	b.add(filepath.Join(r.gitDir, "info", "exclude"), true)
	b.add(filepath.Join(r.commonDir, "info", "exclude"), true)
	b.add(filepath.Join(r.Root, "bgraph.toml"), true)
	b.add(filepath.Join(r.Root, ".gitignore"), true)

	// Watch every directory containing tree entries plus all nested empty/untracked subdirectories so
	// creating a new untracked file at any depth is detected. Exceeding maxProbeScanDirs fails closed.
	b.add(r.Root, true)
	for d := range wt.dirs {
		if d == "." {
			continue
		}
		b.add(joinRoot(r.Root, d), true)
	}
	scannedDirs := 0
	var scanSubdirs func(absDir, relDir string, recursive bool)
	scanSubdirs = func(absDir, relDir string, recursive bool) {
		if b.fail {
			return
		}
		scannedDirs++
		if scannedDirs > maxProbeScanDirs {
			b.fail = true
			return
		}
		fi, err := os.Lstat(absDir)
		if err != nil {
			b.fail = true
			return
		}
		if !fi.IsDir() {
			return
		}
		ents, err := os.ReadDir(absDir)
		if err != nil {
			b.fail = true
			return
		}
		for _, e := range ents {
			if e.Name() == ".git" || !e.IsDir() {
				continue
			}
			childRel := e.Name()
			if relDir != "." {
				childRel = path.Join(relDir, e.Name())
			}
			if !recursive && wt.dirs[childRel] {
				continue // tracked directory will be scanned by the wt.dirs loop
			}
			childAbs := filepath.Join(absDir, e.Name())
			b.add(childAbs, true)
			scanSubdirs(childAbs, childRel, true)
			if b.fail {
				return
			}
		}
	}
	scanSubdirs(r.Root, ".", false)
	for d := range wt.dirs {
		if d == "." || b.fail {
			continue
		}
		scanSubdirs(joinRoot(r.Root, d), d, false)
	}

	// Dirty and deleted paths from the diff are checked in the fast prefix.
	dirtySet := make(map[string]struct{}, len(ch.Files))
	for _, f := range ch.Files {
		dirtySet[f.Path] = struct{}{}
		b.add(joinRoot(r.Root, f.Path), true)
	}
	for p, e := range wt.ents {
		if e.dirty {
			dirtySet[p] = struct{}{}
			b.add(joinRoot(r.Root, p), true)
		}
	}

	// All remaining entries in the working tree (regular files and symlinks).
	for _, p := range wt.entries {
		if _, isDirty := dirtySet[p]; isDirty {
			continue
		}
		b.add(joinRoot(r.Root, p), false)
	}

	if b.fail {
		return nil
	}
	return &FreshProbe{
		capturedAt:   capturedAt,
		indexPath:    indexPath,
		indexStamp:   indexStamp,
		hasIndexHash: hasIndexHash,
		indexHash:    indexHash,
		fast:         b.fast,
		bulk:         b.bulk,
	}
}
