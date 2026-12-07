package dartdyn

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Unit is one Dart or Flutter test file to record.
type Unit struct {
	ID         string         // repo-relative test file path (e.g. "test/foo_test.dart")
	Project    string         // package directory (repo-relative, "." at root)
	Runner     string         // RunnerDart ("dart") or RunnerFlutter ("flutter")
	Files      []string       // test file(s) of the unit
	StaticDeps []string       // statically imported repo .dart files (kept in Deps fail-closed if omitted by coverage)
	PkgConfig  *PackageConfig // parsed .dart_tool/package_config.json for URI mapping
}

// RunOptions configures Collect.
type RunOptions struct {
	Dart     string        // resolved dart executable
	Flutter  string        // resolved flutter executable (only needed when Flutter units are recorded)
	Root     string        // repository root on disk
	TmpDir   string        // parent directory for temporary coverage files (empty → os.TempDir)
	Timeout  time.Duration // per-unit timeout (<= 0 → 10 minutes)
	Jobs     int           // parallel test processes (<= 0 → DefaultJobs)
	Env      []string      // extra KEY=VALUE environment entries
	Args     []string      // extra runner arguments ([runner_args])
	Progress func(done, total int, o Outcome)
}

// Outcome is the raw result of recording one Unit.
type Outcome struct {
	Unit           string
	Exit           int
	TimedOut       bool
	Err            string
	Elapsed        time.Duration
	Tail           string
	Coverage       map[string]map[int]int // raw source URI/path → line → hit count
	CoverageFormat string                 // "vm-json" (dart) or "lcov" (flutter)
	CoverageErr    string                 // non-empty if reading/parsing coverage failed
	Reporter       ReporterSummary
}

// DefaultJobs returns the default recording concurrency (half the CPUs, at least 1).
func DefaultJobs() int { return max(1, runtime.NumCPU()/2) }

// Argv returns the executable, arguments, and project-relative test file path for recording unit u.
func Argv(u Unit, opt RunOptions, covTarget string) (exe string, args []string, relFile string, err error) {
	relFile = relToProject(u.Project, u.ID)
	if relFile == "" {
		return "", nil, "", fmt.Errorf("test file %s lies outside project %s", u.ID, u.Project)
	}
	before, after, err := splitAndValidateArgs(opt.Args)
	if err != nil {
		return "", nil, "", err
	}
	switch u.Runner {
	case RunnerFlutter:
		if opt.Flutter == "" {
			return "", nil, "", errors.New("flutter executable not configured")
		}
		args = []string{"test", "--coverage", "--coverage-path=" + covTarget, "--coverage-package=.*", "--reporter", "json"}
		args = append(args, before...)
		args = append(args, relFile)
		args = append(args, after...)
		return opt.Flutter, args, relFile, nil
	case RunnerDart, "":
		if opt.Dart == "" {
			return "", nil, "", errors.New("dart executable not configured")
		}
		args = []string{"test", "--coverage=" + covTarget, "--reporter", "json"}
		args = append(args, before...)
		args = append(args, relFile)
		args = append(args, after...)
		return opt.Dart, args, relFile, nil
	default:
		return "", nil, "", fmt.Errorf("unsupported dart runner %q", u.Runner)
	}
}

// splitAndValidateArgs splits runner args around the first "--" separator (so the test file operand is always placed before
// "--") and rejects flags before "--" that would conflict with the collector's own coverage or JSON reporter flags.
func splitAndValidateArgs(args []string) (before, after []string, err error) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i:], nil
		}
		name, _, _ := strings.Cut(a, "=")
		switch name {
		case "--coverage", "--coverage-path", "--coverage-package", "--merge-coverage", "--branch-coverage",
			"-r", "--reporter":
			return nil, nil, fmt.Errorf("runner argument %q conflicts with the Dart coverage collector", a)
		}
	}
	return args, nil, nil
}

func relToProject(project, id string) string {
	p := path.Clean(project)
	f := path.Clean(id)
	if p == "" || p == "." {
		if strings.HasPrefix(f, "../") || f == ".." || f == "." {
			return ""
		}
		return f
	}
	if !strings.HasPrefix(f, p+"/") {
		return ""
	}
	return strings.TrimPrefix(f, p+"/")
}

// Collect runs each Dart/Flutter test unit in its own isolated process tree with coverage enabled and returns outcomes in unit order.
// When ctx is done while units run, the error is ctx's and the outcomes are those of the runs that finished before cancellation.
func Collect(ctx context.Context, opt RunOptions, units []Unit) ([]Outcome, error) {
	if len(units) == 0 {
		return nil, nil
	}
	if opt.TmpDir != "" {
		if err := os.MkdirAll(opt.TmpDir, 0o755); err != nil {
			return nil, err
		}
	}
	dir, err := os.MkdirTemp(opt.TmpDir, "bgraph-dartrecord-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)

	jobs := opt.Jobs
	if jobs <= 0 {
		jobs = DefaultJobs()
	}
	if opt.Timeout <= 0 {
		opt.Timeout = 10 * time.Minute
	}

	out := make([]Outcome, len(units))
	finished := make([]bool, len(units))
	var mu sync.Mutex
	done := 0

	// `dart test` resolves the package and precompiles the test runner into .dart_tool on first use; parallel first runs
	// race on those files. Do it once per Dart package before the parallel phase; a failure is every unit's error.
	prepErr := map[string]string{}
	for _, u := range units {
		if u.Runner == RunnerFlutter {
			continue
		}
		if _, ok := prepErr[u.Project]; ok {
			continue
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		prepErr[u.Project] = prepareDart(ctx, opt, u.Project)
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// `flutter test` runs of one package share its build/ and .dart_tool directories and the tool's own lock: run them one
	// at a time (packages still run in parallel).
	flutterLocks := map[string]*sync.Mutex{}
	for _, u := range units {
		if u.Runner == RunnerFlutter && flutterLocks[u.Project] == nil {
			flutterLocks[u.Project] = &sync.Mutex{}
		}
	}
	run := func(i int, udir string) Outcome {
		u := units[i]
		if u.Runner == RunnerFlutter {
			l := flutterLocks[u.Project]
			l.Lock()
			defer l.Unlock()
			if ctx.Err() != nil {
				return Outcome{Unit: u.ID, CoverageFormat: "lcov", Err: ctx.Err().Error()}
			}
		} else if e := prepErr[u.Project]; e != "" {
			return Outcome{Unit: u.ID, CoverageFormat: "vm-json", Err: e}
		}
		return runUnit(ctx, opt, udir, u)
	}

	idx := make(chan int)
	var wg sync.WaitGroup
	for range min(jobs, len(units)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range idx {
				if ctx.Err() != nil {
					continue
				}
				udir := filepath.Join(dir, strconv.Itoa(i))
				o := run(i, udir)
				_ = os.RemoveAll(udir)
				mu.Lock()
				out[i] = o
				// A run that ends after ctx is done may have been killed by the cancellation: do not store it as finished.
				finished[i] = ctx.Err() == nil
				done++
				// Report only finished runs: a unit cut short by the cancellation is not stored, so it is not reported as failed.
				if opt.Progress != nil && finished[i] {
					opt.Progress(done, len(units), o)
				}
				mu.Unlock()
			}
		}()
	}
	for i := range units {
		if ctx.Err() != nil {
			break
		}
		select {
		case idx <- i:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
	}
	close(idx)
	wg.Wait()
	if err := ctx.Err(); err != nil {
		var kept []Outcome
		for i, o := range out {
			if finished[i] {
				kept = append(kept, o)
			}
		}
		return kept, err
	}
	return out, nil
}

// projectDir is the directory of package project on disk.
func projectDir(root, project string) string {
	if project != "" && project != "." {
		return filepath.Join(root, filepath.FromSlash(project))
	}
	return root
}

// prepareDart resolves Dart package project and precompiles its test runner (`dart run test --version`, what the first
// `dart test` does implicitly), returning "" or the error the package's units get.
func prepareDart(ctx context.Context, opt RunOptions, project string) string {
	if opt.Dart == "" {
		return "" // Argv reports the missing executable per unit
	}
	pctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	cmd := exec.CommandContext(pctx, opt.Dart, "run", "test", "--version")
	cmd.Dir = projectDir(opt.Root, project)
	cmd.Env = mergeEnv(os.Environ(), opt.Env)
	var outb tailBuffer
	cmd.Stdout, cmd.Stderr = &outb, &outb
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err().Error()
		}
		msg := strings.TrimSpace(outb.String())
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		return fmt.Sprintf("prepare package %s (dart run test --version): %v: %s", project, err, msg)
	}
	return ""
}

func runUnit(ctx context.Context, opt RunOptions, udir string, u Unit) (o Outcome) {
	t0 := time.Now()
	defer func() { o.Elapsed = time.Since(t0) }()
	o.Unit = u.ID
	if u.Runner == RunnerFlutter {
		o.CoverageFormat = "lcov"
	} else {
		o.CoverageFormat = "vm-json"
	}
	if err := os.MkdirAll(udir, 0o755); err != nil {
		o.Err = err.Error()
		return o
	}
	covTarget := filepath.Join(udir, "cov")
	if u.Runner == RunnerFlutter {
		covTarget = filepath.Join(udir, "lcov.info")
	}
	exe, args, _, err := Argv(u, opt, covTarget)
	if err != nil {
		o.Err = err.Error()
		return o
	}
	projDir := projectDir(opt.Root, u.Project)

	rctx, cancel := context.WithTimeout(ctx, opt.Timeout)
	defer cancel()
	cmd := exec.CommandContext(rctx, exe, args...)
	cmd.Dir = projDir
	cmd.Env = mergeEnv(os.Environ(), opt.Env)
	var stdout bytes.Buffer
	var stderr tailBuffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	setProcessGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 10 * time.Second

	err = cmd.Run()
	o.Tail = formatTail(stderr.String(), stdout.Bytes())
	if rctx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
		o.TimedOut = true
		return o
	}
	if ctx.Err() != nil {
		o.Err = ctx.Err().Error()
		return o
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			o.Exit = ee.ExitCode()
		} else {
			o.Exit = -1
			o.Err = err.Error()
			return o
		}
	}
	o.Reporter = ParseReporterJSON(stdout.Bytes())

	if u.Runner == RunnerFlutter {
		b, rerr := os.ReadFile(covTarget)
		if rerr != nil {
			o.CoverageErr = fmt.Sprintf("missing coverage report %s: %v", filepath.Base(covTarget), rerr)
			return o
		}
		cov, perr := ParseLCOV(b, projDir)
		if perr != nil {
			o.CoverageErr = perr.Error()
			return o
		}
		o.Coverage = cov
		return o
	}

	// Dart VM JSON coverage: read every *.json file written under covTarget.
	var files []string
	_ = filepath.WalkDir(covTarget, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil || d.IsDir() {
			return nil
		}
		if strings.HasSuffix(d.Name(), ".json") {
			files = append(files, p)
		}
		return nil
	})
	if len(files) == 0 {
		o.CoverageErr = "no VM coverage JSON written"
		return o
	}
	cov := map[string]map[int]int{}
	for _, f := range files {
		b, rerr := os.ReadFile(f)
		if rerr != nil {
			o.CoverageErr = rerr.Error()
			return o
		}
		var perr error
		cov, perr = ParseVMCoverage(b, cov)
		if perr != nil {
			o.CoverageErr = perr.Error()
			return o
		}
	}
	o.Coverage = cov
	return o
}

func mergeEnv(base, extra []string) []string {
	if len(extra) == 0 {
		return base
	}
	out := make([]string, 0, len(base)+len(extra))
	seen := map[string]int{}
	put := func(kv string) {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			return
		}
		key := k
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(k)
		}
		if idx, exists := seen[key]; exists {
			out[idx] = kv
			return
		}
		seen[key] = len(out)
		out = append(out, kv)
	}
	for _, kv := range base {
		put(kv)
	}
	for _, kv := range extra {
		put(kv)
	}
	return out
}

func formatTail(stderr string, stdout []byte) string {
	s := strings.TrimSpace(stderr)
	if s != "" {
		return s
	}
	const maxTail = 4096
	if len(stdout) > maxTail {
		stdout = stdout[len(stdout)-maxTail:]
	}
	return strings.TrimSpace(string(stdout))
}

// tailBuffer keeps the last 4 KiB written.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	const limit = 4096
	b.mu.Lock()
	defer b.mu.Unlock()
	b.buf = append(b.buf, p...)
	if len(b.buf) > limit {
		b.buf = append(b.buf[:0], b.buf[len(b.buf)-limit:]...)
	}
	return len(p), nil
}

func (b *tailBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}
