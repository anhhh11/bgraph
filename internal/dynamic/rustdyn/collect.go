package rustdyn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/qxbao/bgraph/internal/eco/rust"
)

// Unit is one narrowable Cargo test target (lib, bin or integration test).
type Unit struct {
	ID      string // "<pkgdir>::lib", "<pkgdir>::bin:<name>", "<pkgdir>::test:<name>"
	Dir     string // repo-relative package directory ("." for repo root)
	Package string // Cargo package name (empty: address by --manifest-path)
	Kind    string // rust.KindLib, rust.KindBin, rust.KindTest
	Name    string // target name for bin/test (empty for lib)
}

// RunOptions configures Collect.
type RunOptions struct {
	Cargo     string // cargo executable path
	Probe     Probe  // toolchain probe (must include LLVMProfdata and LLVMCov)
	Root      string // repository root (absolute)
	TmpDir    string // where target dir and profraw dirs are written (a fresh subdir is used)
	Timeout   time.Duration
	Jobs      int
	Env       []string // extra KEY=VALUE for cargo and test processes
	BuildArgs []string // extra arguments for `cargo test --no-run` (e.g. --features ...)
	TestArgs  []string // extra arguments for the libtest binary (e.g. --nocapture)
	// Keep reports whether a test function (sub-unit ID "<unit>#<name>") should be recorded (nil: every one).
	Keep func(unit, sub string) bool
	// Progress is called after each test function (serialized).
	Progress func(done, total int, o Outcome)
}

// Target is what building and listing one Cargo target produced.
type Target struct {
	Unit       Unit
	Err        string   // build or --list failure: no test of this target is recorded
	Names      []string // listed test function names (`--list --format=terse`), sorted
	Files      []string // compiled repository files + Cargo manifests/lockfiles/configs (abs, forward slashes)
	TargetRoot string   // target's root .rs file (abs, forward slashes; canary)
	Dirs       []string // repo directories holding compiled .rs files (abs, forward slashes)
	Outside    []string // path dependencies outside the repository
	Incomplete []string // target-level incomplete reasons (e.g. missing .d dep-info for compiled repo artifacts)
	bin        string
	Elapsed    time.Duration
}

// Outcome is what one isolated run of a Rust test function produced.
type Outcome struct {
	Unit       string // sub-unit ID: "<unit>#<name>"
	Name       string
	Target     *Target
	Ran        bool
	Ignored    bool
	NoTests    bool
	Exit       int // -1: did not exit normally
	TimedOut   bool
	Err        string
	Profraws   int                // .profraw files written during the run
	Lines      map[string]LineSet // abs path (forward slashes) → LineSet
	Unmapped   []string           // covered repo files that map to no file on disk
	Incomplete []string
	Elapsed    time.Duration
	Tail       string
}

// DefaultJobs is the default parallelism of the Rust recording.
func DefaultJobs() int { return max(1, runtime.NumCPU()/2) }

func (o RunOptions) abs(rel string) string { return filepath.Join(o.Root, filepath.FromSlash(rel)) }

func slash(p string) string { return filepath.ToSlash(filepath.Clean(p)) }

// within reports whether absolute path p (forward slashes) lies in directory dir (forward slashes), ignoring case on Windows/macOS.
func within(p, dir string) bool {
	if dir == "" {
		return false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		p, dir = strings.ToLower(p), strings.ToLower(dir)
	}
	dir = strings.TrimSuffix(dir, "/")
	return p == dir || strings.HasPrefix(p, dir+"/")
}

func sameAbsPath(a, b string) bool {
	a, b = slash(a), slash(b)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func targetFlags(u Unit) []string {
	switch u.Kind {
	case rust.KindLib:
		return []string{"--lib"}
	case rust.KindBin:
		return []string{"--bin", u.Name}
	case rust.KindTest:
		return []string{"--test", u.Name}
	}
	return nil
}

func artifactMatchesTarget(a CargoArtifact, u Unit, wantManifest, realManifest string) bool {
	if !a.ProfileTest || a.Executable == "" {
		return false
	}
	if a.ManifestPath != "" && !sameAbsPath(a.ManifestPath, wantManifest) && (realManifest == "" || !sameAbsPath(a.ManifestPath, realManifest)) {
		return false
	}
	switch u.Kind {
	case rust.KindLib:
		for _, k := range a.TargetKinds {
			switch k {
			case "lib", "rlib", "dylib", "cdylib", "staticlib", "proc-macro":
				return true
			}
		}
		return false
	case rust.KindBin:
		return slices.Contains(a.TargetKinds, "bin") && a.TargetName == u.Name
	case rust.KindTest:
		return slices.Contains(a.TargetKinds, "test") && a.TargetName == u.Name
	}
	return false
}

// inferDepBase guesses the workspace root directory that relative `.d` paths are relative to by matching the artifact's
// absolute src_path against relative entries in deps (for example src_path="/repo/crates/a/src/lib.rs" and dep="crates/a/src/lib.rs"
// yields "/repo").
func inferDepBase(srcPath string, deps []string) string {
	if srcPath == "" {
		return ""
	}
	src := slash(srcPath)
	for _, d := range deps {
		d = slash(d)
		if filepath.IsAbs(d) || strings.HasPrefix(d, "/") {
			continue
		}
		suf := "/" + strings.TrimPrefix(d, "./")
		if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
			if len(src) > len(suf) && strings.EqualFold(src[len(src)-len(suf):], suf) {
				return src[:len(src)-len(suf)]
			}
		} else if strings.HasSuffix(src, suf) {
			return src[:len(src)-len(suf)]
		}
	}
	return ""
}

// resolveDepPath turns a path from a `.d` file into an existing absolute forward-slash path using the inferred workspace root,
// the crate manifest directory, and the repository root.
func resolveDepPath(dep, depBase, manifestDir, root string) string {
	if dep == "" {
		return ""
	}
	if filepath.IsAbs(dep) {
		return slash(dep)
	}
	rel := filepath.FromSlash(strings.ReplaceAll(dep, "\\", "/"))
	for _, base := range []string{depBase, root, manifestDir} {
		if base == "" {
			continue
		}
		cand := filepath.Join(filepath.FromSlash(base), rel)
		if st, err := os.Stat(cand); err == nil && !st.IsDir() {
			return slash(cand)
		}
	}
	if depBase != "" {
		return slash(filepath.Join(filepath.FromSlash(depBase), rel))
	}
	return slash(filepath.Join(root, rel))
}

func isPathPackageID(id string) bool {
	return strings.HasPrefix(id, "path+") || strings.Contains(id, "(path+")
}

func buildTarget(ctx context.Context, opt RunOptions, targetDir, discardProfile string, tg *Target) {
	t0 := time.Now()
	defer func() { tg.Elapsed = time.Since(t0) }()

	u := tg.Unit
	tf := targetFlags(u)
	if len(tf) == 0 {
		tg.Err = "unsupported target kind " + u.Kind
		return
	}
	args := []string{"test", "--no-run", "--message-format=json-render-diagnostics", "--target-dir", targetDir}
	if u.Package != "" {
		args = append(args, "-p", u.Package)
	} else {
		args = append(args, "--manifest-path", "Cargo.toml")
	}
	args = append(args, tf...)
	args = append(args, opt.BuildArgs...)

	pkgAbs := opt.abs(u.Dir)
	cmd := exec.CommandContext(ctx, opt.Cargo, args...)
	cmd.Dir = pkgAbs
	// Redirect LLVM_PROFILE_FILE into a temporary scratch dir so instrumented build scripts and proc-macros run during
	// `cargo test --no-run` never drop default_*.profraw files into the repository working tree.
	buildEnv, why := coverageEnv(rustEnv(opt.Env), pkgAbs, opt.BuildArgs, opt.Probe.Host)
	if why != "" {
		tg.Err = why
		return
	}
	cmd.Env = append(buildEnv, "LLVM_PROFILE_FILE="+discardProfile)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		tg.Err = fmt.Sprintf("cargo test --no-run: %v %s", err, firstN(strings.TrimSpace(errb.String()+" "+out.String()), 600))
		return
	}
	arts, err := ParseCargoArtifacts(out.Bytes())
	if err != nil {
		tg.Err = "cargo test --no-run: " + err.Error()
		return
	}

	root := slash(opt.Root)
	realRoot := ""
	if ev, err := filepath.EvalSymlinks(opt.Root); err == nil && slash(ev) != root {
		realRoot = slash(ev)
	}
	inRepo := func(a string) bool {
		a = slash(a)
		return within(a, root) || (realRoot != "" && within(a, realRoot))
	}
	wantManifest := slash(filepath.Join(pkgAbs, "Cargo.toml"))
	realManifest := ""
	if ev, err := filepath.EvalSymlinks(filepath.Join(pkgAbs, "Cargo.toml")); err == nil {
		realManifest = slash(ev)
	}

	files := map[string]bool{}
	dirs := map[string]bool{}
	addFile := func(p string) {
		p = slash(p)
		if !inRepo(p) {
			return
		}
		files[p] = true
		if strings.HasSuffix(p, ".rs") && !strings.Contains("/"+p+"/", "/vendor/") && !strings.Contains("/"+p+"/", "/target/") {
			dirs[slash(filepath.Dir(filepath.FromSlash(p)))] = true
		}
	}
	addAncestors := func(startDir string) {
		d := slash(startDir)
		for inRepo(d) {
			for _, name := range []string{"Cargo.toml", "Cargo.lock", ".cargo/config", ".cargo/config.toml"} {
				cand := filepath.Join(filepath.FromSlash(d), filepath.FromSlash(name))
				if st, err := os.Stat(cand); err == nil && !st.IsDir() {
					files[slash(cand)] = true
				}
			}
			parent := slash(filepath.Dir(filepath.FromSlash(d)))
			if parent == d {
				break
			}
			d = parent
		}
	}

	var matched *CargoArtifact
	for i := range arts {
		a := &arts[i]
		if artifactMatchesTarget(*a, u, wantManifest, realManifest) {
			matched = a
		}
		if a.ManifestPath != "" && !inRepo(a.ManifestPath) {
			if isPathPackageID(a.PackageID) {
				tg.Outside = append(tg.Outside, "builds path dependency outside the repository: "+slash(a.ManifestPath))
			}
			continue
		}
		if a.ManifestPath != "" {
			addFile(a.ManifestPath)
			addAncestors(filepath.Dir(a.ManifestPath))
		}
		if a.TargetSrc != "" {
			addFile(a.TargetSrc)
		}
		artPaths := slices.Clone(a.Filenames)
		if a.Executable != "" && !slices.Contains(artPaths, a.Executable) {
			artPaths = append(artPaths, a.Executable)
		}
		manifestDir := ""
		if a.ManifestPath != "" {
			manifestDir = slash(filepath.Dir(a.ManifestPath))
		}
		foundDep := false
		for _, ap := range artPaths {
			for _, cand := range depInfoCandidates(ap) {
				b, err := os.ReadFile(cand)
				if err != nil {
					continue
				}
				foundDep = true
				deps := ParseDepInfo(b)
				base := inferDepBase(a.TargetSrc, deps)
				for _, d := range deps {
					abs := resolveDepPath(d, base, manifestDir, opt.Root)
					if inRepo(abs) {
						addFile(abs)
					}
				}
				break // one dep-info file per artifact output
			}
		}
		if len(artPaths) > 0 && !foundDep && !slices.Contains(a.TargetKinds, "custom-build") {
			tg.Incomplete = append(tg.Incomplete, fmt.Sprintf("missing dep-info (.d) for compiled artifact %s (%s)", a.TargetName, slash(a.ManifestPath)))
		}
	}
	if matched == nil {
		tg.Err = "cargo test --no-run produced no test executable for target " + u.ID
		return
	}
	if _, err := os.Stat(matched.Executable); err != nil {
		tg.Err = "cargo test --no-run test executable missing: " + err.Error()
		return
	}
	tg.bin = matched.Executable
	if matched.TargetSrc != "" {
		tg.TargetRoot = slash(matched.TargetSrc)
	}
	addAncestors(pkgAbs)
	for f := range files {
		tg.Files = append(tg.Files, f)
	}
	for d := range dirs {
		tg.Dirs = append(tg.Dirs, d)
	}
	sort.Strings(tg.Files)
	sort.Strings(tg.Dirs)
	tg.Outside = dedupe(tg.Outside)
	tg.Incomplete = dedupe(tg.Incomplete)

	// List tests in the compiled binary (with LLVM_PROFILE_FILE pointed to the temporary scratch dir so the instrumented
	// binary's atexit profile dump never writes default_*.profraw into pkgAbs).
	lctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	lcmd := exec.CommandContext(lctx, tg.bin, "--list", "--format=terse")
	lcmd.Dir = pkgAbs
	lcmd.Env = testProcessEnv(opt.Env, pkgAbs, u.Package, discardProfile)
	var lout, lerr bytes.Buffer
	lcmd.Stdout, lcmd.Stderr = &lout, &lerr
	setProcessGroup(lcmd)
	lcmd.Cancel = func() error { return killTree(lcmd) }
	lcmd.WaitDelay = 10 * time.Second
	if err := lcmd.Run(); err != nil {
		tg.Err = fmt.Sprintf("--list: %v %s", err, firstN(strings.TrimSpace(lerr.String()+" "+lout.String()), 300))
		return
	}
	names, err := ParseTestList(lout.String())
	if err != nil {
		tg.Err = "--list: " + err.Error()
		return
	}
	tg.Names = names
}

func testProcessEnv(extra []string, manifestDir, pkgName, profPattern string) []string {
	env := rustEnv(extra)
	set := func(k, v string) {
		if v == "" {
			return
		}
		out := env[:0]
		for _, kv := range env {
			n, _, _ := strings.Cut(kv, "=")
			if n == k || runtime.GOOS == "windows" && strings.EqualFold(n, k) {
				continue
			}
			out = append(out, kv)
		}
		env = append(out, k+"="+v)
	}
	set("CARGO_MANIFEST_DIR", manifestDir)
	set("CARGO_PKG_NAME", pkgName)
	set("LLVM_PROFILE_FILE", profPattern)
	return env
}

// Collect builds every target's instrumented test binary, lists its test functions, then runs each kept test function alone in
// a fresh process tree with `LLVM_PROFILE_FILE`, merging `.profraw` files via `llvm-profdata` and exporting line coverage via
// `llvm-cov`. When ctx is cancelled while test functions run, the error is ctx's and the outcomes are those that finished before.
func Collect(ctx context.Context, opt RunOptions, units []Unit) ([]*Target, []Outcome, error) {
	if why := CheckFlags(opt.BuildArgs, opt.Env); why != "" {
		return nil, nil, errors.New(why)
	}
	if why := Check(opt.Probe); why != "" {
		return nil, nil, errors.New(why)
	}
	dir, err := os.MkdirTemp(opt.TmpDir, "bgraph-rustrecord-")
	if err != nil {
		return nil, nil, err
	}
	defer os.RemoveAll(dir)

	jobs := max(1, opt.Jobs)
	if opt.Timeout <= 0 {
		opt.Timeout = 10 * time.Minute
	}
	targetDir := filepath.Join(dir, "target")
	scratchDir := filepath.Join(dir, "scratch")
	if err := os.MkdirAll(scratchDir, 0o755); err != nil {
		return nil, nil, err
	}
	discardProfile := filepath.Join(scratchDir, "discard-%p-%m.profraw")
	targets := make([]*Target, len(units))
	for i, u := range units {
		targets[i] = &Target{Unit: u}
	}
	// Cargo locks targetDir internally; sharing targetDir across targets avoids rebuilding workspace & crates.io dependencies.
	parallel(ctx, jobs, len(units), func(i int) { buildTarget(ctx, opt, targetDir, discardProfile, targets[i]) })
	if err := ctx.Err(); err != nil {
		return targets, nil, err
	}

	type job struct {
		tg   *Target
		name string
	}
	var jobsList []job
	for _, tg := range targets {
		if tg.Err != "" {
			continue
		}
		for _, n := range tg.Names {
			if opt.Keep != nil && !opt.Keep(tg.Unit.ID, SubID(tg.Unit.ID, n)) {
				continue
			}
			jobsList = append(jobsList, job{tg, n})
		}
	}
	outs := make([]Outcome, len(jobsList))
	finished := make([]bool, len(jobsList))
	var mu sync.Mutex
	done := 0
	parallel(ctx, jobs, len(jobsList), func(i int) {
		j := jobsList[i]
		pd := filepath.Join(dir, fmt.Sprintf("prof-%d", i))
		o := runTest(ctx, opt, pd, j.tg, j.name)
		os.RemoveAll(pd)
		mu.Lock()
		defer mu.Unlock()
		outs[i] = o
		// A run that ends after ctx is done may have been killed by the cancellation: its outcome says nothing about the test.
		finished[i] = ctx.Err() == nil
		done++
		if opt.Progress != nil && finished[i] { // a run cut short by cancellation is not reported (it is not stored)
			opt.Progress(done, len(jobsList), o)
		}
	})
	if err := ctx.Err(); err != nil {
		var kept []Outcome
		for i, o := range outs {
			if finished[i] {
				kept = append(kept, o)
			}
		}
		return targets, kept, err
	}
	return targets, outs, nil
}

func parallel(ctx context.Context, jobs, n int, f func(int)) {
	idx := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				f(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		if ctx.Err() != nil {
			break
		}
		idx <- i
	}
	close(idx)
	wg.Wait()
}

func runTest(ctx context.Context, opt RunOptions, profDir string, tg *Target, name string) (o Outcome) {
	o = Outcome{Unit: SubID(tg.Unit.ID, name), Name: name, Target: tg, Exit: -1}
	t0 := time.Now()
	defer func() { o.Elapsed = time.Since(t0) }()
	if err := os.MkdirAll(profDir, 0o755); err != nil {
		o.Err = err.Error()
		return o
	}
	rctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	runArgs := append([]string{"--exact", "--test-threads=1"}, opt.TestArgs...)
	runArgs = append(runArgs, name)
	pkgAbs := opt.abs(tg.Unit.Dir)
	profPattern := filepath.Join(profDir, "bgraph-%p-%m.profraw")
	cmd := exec.CommandContext(rctx, tg.bin, runArgs...)
	cmd.Dir = pkgAbs
	cmd.Env = testProcessEnv(opt.Env, pkgAbs, tg.Unit.Package, profPattern)
	var tb tailBuffer
	var fullOut bytes.Buffer
	mw := &multiLimitedWriter{tail: &tb, buf: &fullOut, max: 256 * 1024}
	cmd.Stdout, cmd.Stderr = mw, mw
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 10 * time.Second
	err := cmd.Run()
	o.Tail = tb.String()
	// Include o.Tail so tests printing >256 KiB (e.g. under --nocapture) do not lose libtest's trailing verdict line.
	v := ParseTestOutput(fullOut.String()+"\n"+o.Tail, name)
	o.Ran, o.Ignored, o.NoTests = v.Ran, v.Ignored, v.NoTests
	if rctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		o.TimedOut = true
		return o
	}
	var ee *exec.ExitError
	switch {
	case err == nil:
		o.Exit = 0
	case errors.As(err, &ee) && ee.Exited():
		o.Exit = ee.ExitCode()
	default:
		o.Err = err.Error()
		return o
	}

	ents, err := os.ReadDir(profDir)
	if err != nil {
		o.Err = "profile directory: " + err.Error()
		return o
	}
	var profraws []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".profraw") {
			profraws = append(profraws, filepath.Join(profDir, e.Name()))
		}
	}
	sort.Strings(profraws)
	o.Profraws = len(profraws)
	if o.Profraws == 0 {
		return o
	}

	profdata := filepath.Join(profDir, "merged.profdata")
	mctx, mcancel := context.WithTimeout(ctx, 5*time.Minute)
	defer mcancel()
	margs := append([]string{"merge", "-sparse"}, profraws...)
	margs = append(margs, "-o", profdata)
	mc := exec.CommandContext(mctx, opt.Probe.LLVMProfdata, margs...)
	mc.Env = rustEnv(opt.Env)
	if mout, merr := mc.CombinedOutput(); merr != nil {
		o.Incomplete = append(o.Incomplete, "llvm-profdata merge: "+firstN(strings.TrimSpace(merr.Error()+" "+string(mout)), 300))
		return o
	}

	cctx, ccancel := context.WithTimeout(ctx, 5*time.Minute)
	defer ccancel()
	cc := exec.CommandContext(cctx, opt.Probe.LLVMCov, "export", "--format=text", "--summary-only=false",
		"--instr-profile="+profdata, tg.bin)
	cc.Env = rustEnv(opt.Env)
	var cout, cerr bytes.Buffer
	cc.Stdout, cc.Stderr = &cout, &cerr
	if err := cc.Run(); err != nil {
		o.Incomplete = append(o.Incomplete, "llvm-cov export: "+firstN(strings.TrimSpace(err.Error()+" "+cerr.String()), 300))
		return o
	}

	cov, err := ParseLLVMCovJSON(cout.Bytes())
	if err != nil {
		o.Incomplete = append(o.Incomplete, "llvm-cov export: "+err.Error())
		return o
	}
	root := slash(opt.Root)
	realRoot := ""
	if ev, err := filepath.EvalSymlinks(opt.Root); err == nil && slash(ev) != root {
		realRoot = slash(ev)
	}
	inRepo := func(a string) bool {
		a = slash(a)
		return within(a, root) || (realRoot != "" && within(a, realRoot))
	}
	o.Lines = map[string]LineSet{}
	unmapped := map[string]bool{}
	for fn, ls := range cov {
		abs := slash(fn)
		if !filepath.IsAbs(fn) {
			abs = slash(filepath.Join(opt.Root, filepath.FromSlash(fn)))
		}
		if !inRepo(abs) {
			continue
		}
		if st, err := os.Stat(filepath.FromSlash(abs)); err != nil || st.IsDir() {
			unmapped[fn] = true
			continue
		}
		if cur, ok := o.Lines[abs]; ok {
			o.Lines[abs] = cur.Union(ls)
		} else {
			o.Lines[abs] = ls
		}
	}
	for n := range unmapped {
		o.Unmapped = append(o.Unmapped, n)
	}
	sort.Strings(o.Unmapped)
	return o
}

type multiLimitedWriter struct {
	tail *tailBuffer
	buf  *bytes.Buffer
	max  int
}

func (w *multiLimitedWriter) Write(p []byte) (int, error) {
	_, _ = w.tail.Write(p)
	if rem := w.max - w.buf.Len(); rem > 0 {
		if len(p) > rem {
			w.buf.Write(p[:rem])
		} else {
			w.buf.Write(p)
		}
	}
	return len(p), nil
}

// tailBuffer keeps the last 8 KiB written.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > 16384 {
		t.b = append([]byte(nil), t.b[len(t.b)-8192:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	b := t.b
	if len(b) > 8192 {
		b = b[len(b)-8192:]
	}
	return string(bytes.ToValidUTF8(b, []byte("?")))
}
