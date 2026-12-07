package bgraph

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/dynamic/phpdyn"
)

// pytestPythonAny returns a Python executable with pytest (BGRAPH_TEST_PYTHON, python, or python3) or skips.
func pytestPythonAny(t *testing.T) string {
	t.Helper()
	var cands []string
	if env := os.Getenv("BGRAPH_TEST_PYTHON"); env != "" {
		cands = append(cands, env)
	}
	for _, name := range []string{"python", "python3"} {
		if p, err := exec.LookPath(name); err == nil {
			cands = append(cands, p)
		}
	}
	for _, py := range cands {
		if err := exec.Command(py, "-c", "import pytest").Run(); err == nil {
			return py
		}
	}
	t.Skip("no python with pytest (set BGRAPH_TEST_PYTHON)")
	return ""
}

// TestRecordPythonCancelResume exercises cancellation persistence, --resume skip/reuse,
// stale-dep invalidation, --out --resume, and [runner_args] mixEnv parity on live Python/pytest.
func TestRecordPythonCancelResume(t *testing.T) {
	py := pytestPythonAny(t)
	root := testRepo(t, map[string]string{
		"pyproject.toml":      "[project]\nname = \"x\"\nversion = \"1\"\n",
		"pkg/__init__.py":     "",
		"pkg/a.py":            "X = 1\n",
		"pkg/b.py":            "Y = 1\n",
		"tests/test_a.py":     "import pkg.a\ndef test_a():\n    assert pkg.a.X == 1\n",
		"tests/test_b.py":     "import pkg.b\ndef test_b():\n    assert pkg.b.Y == 1\n",
		"tests/test_c_sub.py": "import subprocess, sys, pkg.b\ndef test_c():\n    assert pkg.b.Y == 1\n    subprocess.run([sys.executable, '-c', 'pass'], check=True)\n",
	})
	state := t.TempDir()
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: state, Python: py, TrustNativeEnv: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	loadMap := func() map[string]dynamic.Record {
		t.Helper()
		recs, warn := dynamic.Load(dynamic.StorePath(state, "python"))
		if len(warn) > 0 {
			t.Fatal(warn)
		}
		m := map[string]dynamic.Record{}
		for _, r := range recs {
			m[r.Unit] = r
		}
		return m
	}

	// Cancel right after the first test file finishes: only that 1 record is persisted.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sum, err := ix.Record(ctx, RecordOptions{Eco: "python", Jobs: 1, Timeout: 2 * time.Minute,
		Progress: func(done, _ int, _ DynamicRecord, _ time.Duration, _ string) {
			if done == 1 {
				cancel()
			}
		}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled recording: err=%v sum=%+v", err, sum)
	}
	first := loadMap()
	if len(first) != 1 || sum.Recorded != 1 {
		t.Fatalf("after cancel: %d records (%v), summary %+v", len(first), first, sum)
	}

	// Resume: 1 reused, 2 run; original timestamp preserved.
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "python", Jobs: 2, Timeout: 2 * time.Minute, Resume: true})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Reused != 1 || sum.Units != 2 || len(loadMap()) != 3 {
		t.Fatalf("resume: sum=%+v records=%d", sum, len(loadMap()))
	}
	for u, r := range first {
		if got := loadMap()[u]; !got.Recorded.Equal(r.Recorded) {
			t.Errorf("%s was re-recorded (%v vs %v)", u, got.Recorded, r.Recorded)
		}
	}

	// Nothing changed: all 3 reused (including passing incomplete test_c_sub.py).
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "python", Jobs: 2, Timeout: 2 * time.Minute, Resume: true})
	if err != nil || sum.Units != 0 || sum.Reused != 3 {
		t.Fatalf("current store resume: err=%v sum=%+v", err, sum)
	}

	// Modify pkg/a.py: only test_a.py re-runs; test_b.py and test_c_sub.py are reused.
	if err := os.WriteFile(filepath.Join(root, "pkg", "a.py"), []byte("X = 1\n# edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "python", Jobs: 2, Timeout: 2 * time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Units != 1 || sum.Reused != 2 {
		t.Fatalf("after pkg/a.py edit: err=%v sum=%+v", err, sum)
	}

	// Runner arguments (mixEnv) + --resume: records match mixed environment on second run.
	ixArgs, err := Open(context.Background(), root, Options{
		MemoryOnly: true, StateDir: t.TempDir(), Python: py, TrustNativeEnv: true,
		RunnerArgs: map[string][]string{"pytest": {"-k", "test_"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ixArgs.Close()
	if sum, err = ixArgs.Record(context.Background(), RecordOptions{Eco: "python", Jobs: 2, Timeout: 2 * time.Minute, AllowDirty: true}); err != nil || sum.Units != 3 {
		t.Fatalf("runner_args initial record: err=%v sum=%+v", err, sum)
	}
	if sum, err = ixArgs.Record(context.Background(), RecordOptions{Eco: "python", Jobs: 2, Timeout: 2 * time.Minute, Resume: true, AllowDirty: true}); err != nil || sum.Units != 0 || sum.Reused != 3 {
		t.Fatalf("runner_args resume: err=%v sum=%+v", err, sum)
	}
}

// buildFakeRuntime compiles a tiny cross-platform Go stub binary that implements the probe and
// collector protocols of Node, Ruby, and PHP so cancel/resume tests run everywhere without requiring
// external toolchains. Mode is selected by BGRAPH_FAKE_MODE (node, ruby, php).
func buildFakeRuntime(t *testing.T) string {
	t.Helper()
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go compiler")
	}
	dir := t.TempDir()
	src := `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func logCall(unit string) {
	lf := os.Getenv("BGRAPH_FAKE_LOG")
	if lf == "" {
		return
	}
	f, err := os.OpenFile(lf, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	fmt.Fprintln(f, unit)
}

func depFor(root, rel string) string {
	switch {
	case strings.Contains(strings.ToLower(rel), "a"):
		if p := filepath.Join(root, "src", "a.mjs"); fileExists(p) { return p }
		if p := filepath.Join(root, "lib", "a.rb"); fileExists(p) { return p }
		if p := filepath.Join(root, "src", "A.php"); fileExists(p) { return p }
	default:
		if p := filepath.Join(root, "src", "b.mjs"); fileExists(p) { return p }
		if p := filepath.Join(root, "lib", "b.rb"); fileExists(p) { return p }
		if p := filepath.Join(root, "src", "B.php"); fileExists(p) { return p }
	}
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func main() {
	mode := os.Getenv("BGRAPH_FAKE_MODE")
	args := os.Args[1:]
	switch mode {
	case "node":
		if len(args) >= 2 && args[0] == "-e" {
			fmt.Println("node v22.0.0")
			fmt.Println("modules 127")
			fmt.Println("napi 9")
			fmt.Println("platform linux x64")
			return
		}
		// Extract preload config path from NODE_OPTIONS.
		no := os.Getenv("NODE_OPTIONS")
		idx := strings.Index(no, "--require=")
		if idx < 0 {
			os.Exit(2)
		}
		preload := strings.Trim(strings.Fields(no[idx+len("--require="):])[0], "\"")
		cfgBytes, err := os.ReadFile(filepath.Join(filepath.Dir(preload), "config.json"))
		if err != nil {
			os.Exit(3)
		}
		var cfg struct{ Root, Out string }
		_ = json.Unmarshal(cfgBytes, &cfg)
		rel := args[len(args)-1]
		abs := filepath.Join(cfg.Root, filepath.FromSlash(rel))
		dep := depFor(cfg.Root, rel)
		logCall(filepath.ToSlash(rel))
		pid := os.Getpid()
		var lines []string
		b1, _ := json.Marshal(map[string]any{"ev": "start", "pid": pid, "tid": 0})
		b2, _ := json.Marshal(map[string]any{"ev": "load", "path": abs})
		lines = append(lines, string(b1), string(b2))
		if dep != "" {
			b3, _ := json.Marshal(map[string]any{"ev": "load", "path": dep})
			lines = append(lines, string(b3))
		}
		_ = os.WriteFile(filepath.Join(cfg.Out, fmt.Sprintf("%d.jsonl", pid)), []byte(strings.Join(lines, "\n")+"\n"), 0o644)

	case "ruby":
		if len(args) >= 2 && args[0] == "-e" && strings.Contains(args[1], "RUBY_DESCRIPTION") {
			fmt.Print("ruby 3.3.0 (fake)")
			return
		}
		outDir := os.Getenv("BGRAPH_RB_OUT")
		root := os.Getenv("BGRAPH_RB_ROOT")
		rel := args[len(args)-1]
		abs := filepath.ToSlash(filepath.Join(root, filepath.FromSlash(rel)))
		dep := filepath.ToSlash(depFor(root, rel))
		logCall(filepath.ToSlash(rel))
		pid := os.Getpid()
		methods := map[string][][]int{abs: {{1, 3, 1}}}
		loaded := []string{abs}
		if dep != "" {
			methods[dep] = [][]int{{2, 4, 1}}
			loaded = append(loaded, dep)
		}
		rec := map[string]any{
			"collector": "ruby-cov-2",
			"pid":       pid,
			"ppid":      0,
			"methods":   methods,
			"loaded":    loaded,
		}
		b, _ := json.Marshal(rec)
		_ = os.WriteFile(filepath.Join(outDir, fmt.Sprintf("%d.json", pid)), b, 0o644)
		fmt.Println("1 runs, 1 assertions, 0 failures, 0 errors, 0 skips")

	case "php":
		if len(args) >= 2 && args[0] == "-r" {
			exe, _ := os.Executable()
			b, _ := json.Marshal(map[string]any{
				"version": "8.3.0", "os": "Linux", "machine": "x86_64",
				"extensions": []string{"xdebug=3.3.0"}, "ini": map[string]any{},
				"xdebug": "3.3.0", "scan_dir": "", "binary": exe,
			})
			fmt.Print(string(b))
			return
		}
		if len(args) >= 1 && strings.HasSuffix(filepath.Base(args[0]), "bgraph_php_list.php") {
			wd, _ := os.Getwd()
			files := []string{
				filepath.ToSlash(filepath.Join(wd, "tests", "ATest.php")),
				filepath.ToSlash(filepath.Join(wd, "tests", "BTest.php")),
			}
			b, _ := json.Marshal(map[string]any{"phpunit": "11.0.0", "files": files})
			fmt.Print(string(b))
			return
		}
		outDir := os.Getenv("BGRAPH_PHP_OUT")
		root := os.Getenv("BGRAPH_PHP_ROOT")
		rel := args[len(args)-1]
		abs := filepath.ToSlash(filepath.Join(root, filepath.FromSlash(rel)))
		dep := filepath.ToSlash(depFor(root, rel))
		logCall(filepath.ToSlash(rel))
		pid := os.Getpid()
		included := []string{abs}
		cov := map[string]string{abs: "2-3|"}
		if dep != "" {
			included = append(included, dep)
			cov[dep] = "2-3|"
		}
		var outside []map[string]any
		if os.Getenv("BGRAPH_FAKE_PHP_TAINT") == "1" {
			if strings.Contains(rel, "ATest") {
				outside = append(outside, map[string]any{"p": "/var/tmp/shared.cache", "w": true, "r": false})
			} else if strings.Contains(rel, "BTest") {
				outside = append(outside, map[string]any{"p": "/var/tmp/shared.cache", "w": false, "r": true})
			}
		}
		rec := map[string]any{
			"collector": "php-xdebug-1",
			"pid":       pid,
			"ppid":      0,
			"token":     fmt.Sprintf("tok-%d", pid),
			"included":  included,
			"coverage":  cov,
			"events":    map[string]any{},
			"outside":   outside,
		}
		b, _ := json.Marshal(rec)
		_ = os.WriteFile(filepath.Join(outDir, fmt.Sprintf("%d.json", pid)), b, 0o644)
		fmt.Println("OK (1 test, 1 assertion)")
	default:
		os.Exit(4)
	}
}
`
	srcFile := filepath.Join(dir, "main.go")
	if err := os.WriteFile(srcFile, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "fake-runtime")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command(goExe, "build", "-o", bin, srcFile)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build fake runtime: %v\n%s", err, out)
	}
	return bin
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

func TestRecordNodeCancelResume(t *testing.T) {
	fake := buildFakeRuntime(t)
	t.Setenv("BGRAPH_FAKE_MODE", "node")
	logFile := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("BGRAPH_FAKE_LOG", logFile)

	root := testRepo(t, map[string]string{
		"package.json":    `{"name":"x","private":true,"type":"module"}` + "\n",
		"src/a.mjs":       "export const A = 1;\n",
		"src/b.mjs":       "export const B = 1;\n",
		"test/a.test.mjs": "import '../src/a.mjs';\n",
		"test/b.test.mjs": "import '../src/b.mjs';\n",
	})
	state := t.TempDir()
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: state, Node: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	// Cancel after 1 unit finishes -> 1 persisted.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sum, err := ix.Record(ctx, RecordOptions{Eco: "node", Jobs: 1, Timeout: time.Minute,
		Progress: func(done, _ int, _ DynamicRecord, _ time.Duration, _ string) {
			if done == 1 {
				cancel()
			}
		}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: err=%v sum=%+v", err, sum)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "node"))
	if len(recs) != 1 || sum.Recorded != 1 {
		t.Fatalf("after cancel: %d records, sum=%+v", len(recs), sum)
	}
	firstUnit, firstTime := recs[0].Unit, recs[0].Recorded

	// Resume finishes the remaining unit without re-running firstUnit.
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "node", Jobs: 2, Timeout: time.Minute, Resume: true})
	if err != nil || sum.Reused != 1 || sum.Units != 1 {
		t.Fatalf("resume: err=%v sum=%+v", err, sum)
	}
	if calls := readLines(t, logFile); len(calls) != 1 || calls[0] == firstUnit {
		t.Fatalf("resume ran %v, expected only the unrecorded unit (first was %s)", calls, firstUnit)
	}
	recs, _ = dynamic.Load(dynamic.StorePath(state, "node"))
	for _, r := range recs {
		if r.Unit == firstUnit && !r.Recorded.Equal(firstTime) {
			t.Errorf("%s timestamp changed on resume", firstUnit)
		}
	}

	// Fully current: 0 invocations, 2 reused.
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "node", Jobs: 2, Timeout: time.Minute, Resume: true})
	if err != nil || sum.Units != 0 || sum.Reused != 2 || len(readLines(t, logFile)) != 0 {
		t.Fatalf("current resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Modify src/a.mjs: only test/a.test.mjs re-runs.
	if err := os.WriteFile(filepath.Join(root, "src", "a.mjs"), []byte("export const A = 2;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "node", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Units != 1 || sum.Reused != 1 || !slices.Equal(readLines(t, logFile), []string{"test/a.test.mjs"}) {
		t.Fatalf("stale dep resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Runner args (mixEnv) + --out --resume.
	outFile := filepath.Join(t.TempDir(), "node.jsonl")
	ixArgs, err := Open(context.Background(), root, Options{
		MemoryOnly: true, StateDir: t.TempDir(), Node: fake,
		RunnerArgs: map[string][]string{"node-test": {"--test-name-pattern=x"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ixArgs.Close()
	if sum, err = ixArgs.Record(context.Background(), RecordOptions{Eco: "node", Out: outFile, Jobs: 2, Timeout: time.Minute, AllowDirty: true}); err != nil || sum.Units != 2 {
		t.Fatalf("out initial: err=%v sum=%+v", err, sum)
	}
	_ = os.Remove(logFile)
	if sum, err = ixArgs.Record(context.Background(), RecordOptions{Eco: "node", Out: outFile, Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true}); err != nil || sum.Units != 0 || sum.Reused != 2 || len(readLines(t, logFile)) != 0 {
		t.Fatalf("out+runner_args resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}
}

func TestRecordRubyCancelResume(t *testing.T) {
	fake := buildFakeRuntime(t)
	t.Setenv("BGRAPH_FAKE_MODE", "ruby")
	t.Setenv("RUBYOPT", "")
	t.Setenv("BUNDLE_GEMFILE", "")
	logFile := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("BGRAPH_FAKE_LOG", logFile)

	root := testRepo(t, map[string]string{
		"Gemfile":        "source 'https://rubygems.org'\n",
		"Gemfile.lock":   "GEM\n  specs:\n",
		"lib/a.rb":       "class A\n  def x\n    1\n  end\nend\n",
		"lib/b.rb":       "class B\n  def y\n    2\n  end\nend\n",
		"test/a_test.rb": "require 'a'\n",
		"test/b_test.rb": "require 'b'\n",
	})
	state := t.TempDir()
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: state, Ruby: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	// Cancel after 1st test file finishes.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sum, err := ix.Record(ctx, RecordOptions{Eco: "ruby", Jobs: 1, Timeout: time.Minute,
		Progress: func(done, _ int, _ DynamicRecord, _ time.Duration, _ string) {
			if done == 1 {
				cancel()
			}
		}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: err=%v sum=%+v", err, sum)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "ruby"))
	if len(recs) != 1 || sum.Recorded != 1 {
		t.Fatalf("after cancel: %d records, sum=%+v", len(recs), sum)
	}

	// Resume completes remaining test file.
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "ruby", Jobs: 2, Timeout: time.Minute, Resume: true})
	if err != nil || sum.Reused != 1 || sum.Units != 1 || len(readLines(t, logFile)) != 1 {
		t.Fatalf("resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Nothing changed -> all 2 reused.
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "ruby", Jobs: 2, Timeout: time.Minute, Resume: true})
	if err != nil || sum.Units != 0 || sum.Reused != 2 || len(readLines(t, logFile)) != 0 {
		t.Fatalf("current resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Modify lib/b.rb -> only test/b_test.rb re-runs.
	if err := os.WriteFile(filepath.Join(root, "lib", "b.rb"), []byte("class B\n  def y\n    3\n  end\nend\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "ruby", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Units != 1 || sum.Reused != 1 || !slices.Equal(readLines(t, logFile), []string{"test/b_test.rb"}) {
		t.Fatalf("stale dep resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Runner args (mixEnv) + Resume.
	ixArgs, err := Open(context.Background(), root, Options{
		MemoryOnly: true, StateDir: t.TempDir(), Ruby: fake,
		RunnerArgs: map[string][]string{"minitest": {"-W0"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer ixArgs.Close()
	if sum, err = ixArgs.Record(context.Background(), RecordOptions{Eco: "ruby", Jobs: 2, Timeout: time.Minute, AllowDirty: true}); err != nil || sum.Units != 2 {
		t.Fatalf("runner_args initial: err=%v sum=%+v", err, sum)
	}
	_ = os.Remove(logFile)
	if sum, err = ixArgs.Record(context.Background(), RecordOptions{Eco: "ruby", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true}); err != nil || sum.Units != 0 || sum.Reused != 2 || len(readLines(t, logFile)) != 0 {
		t.Fatalf("runner_args resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}
}

func TestRecordPHPCancelResume(t *testing.T) {
	fake := buildFakeRuntime(t)
	t.Setenv("BGRAPH_FAKE_MODE", "php")
	logFile := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("BGRAPH_FAKE_LOG", logFile)

	root := testRepo(t, map[string]string{
		"composer.json": `{"name":"x/y","require-dev":{"phpunit/phpunit":"^11.0"}}` + "\n",
		"phpunit.xml": `<?xml version="1.0"?>
<phpunit><testsuites><testsuite name="all"><directory>tests</directory></testsuite></testsuites></phpunit>
`,
		"src/A.php":       "<?php\nfunction fa() { return 1; }\n",
		"src/B.php":       "<?php\nfunction fb() { return 2; }\n",
		"tests/ATest.php": "<?php\nrequire_once __DIR__.'/../src/A.php';\n",
		"tests/BTest.php": "<?php\nrequire_once __DIR__.'/../src/B.php';\n",
	})
	// Installed Composer vendor files (untracked on disk, fingerprinted by UnitFingerprint).
	for rel, body := range map[string]string{
		"vendor/bin/phpunit":             "#!/bin/sh\n",
		"vendor/autoload.php":            "<?php\n",
		"vendor/composer/installed.json": `{"packages":[{"name":"phpunit/phpunit","version":"11.0.0"}]}` + "\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: state, PHP: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	// Cancel after 1st PHP test file finishes: only the finished sub-unit record is stored (no partial list record).
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sum, err := ix.Record(ctx, RecordOptions{Eco: "php", Jobs: 1, Timeout: time.Minute, AllowDirty: true,
		Progress: func(done, _ int, _ DynamicRecord, _ time.Duration, _ string) {
			if done == 1 {
				cancel()
			}
		}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: err=%v sum=%+v", err, sum)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "php"))
	if len(recs) != 1 || !strings.Contains(recs[0].Unit, "#") {
		t.Fatalf("after cancel: expected 1 sub-unit record (no premature list record), got %+v", recs)
	}

	// Resume completes remaining file and writes the complete file-list record.
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "php", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Reused != 1 || sum.Units != 1 || len(readLines(t, logFile)) != 1 {
		t.Fatalf("resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}
	recs, _ = dynamic.Load(dynamic.StorePath(state, "php"))
	if len(recs) != 3 { // 2 file records + 1 list record
		t.Fatalf("expected 3 records (2 files + 1 list), got %d", len(recs))
	}

	// Nothing changed -> 0 file executions, 2 reused.
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "php", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Units != 0 || sum.Reused != 2 || len(readLines(t, logFile)) != 0 {
		t.Fatalf("current resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Modify src/A.php -> only tests/ATest.php re-runs.
	if err := os.WriteFile(filepath.Join(root, "src", "A.php"), []byte("<?php\nfunction fa() { return 99; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(logFile)
	sum, err = ix.Record(context.Background(), RecordOptions{Eco: "php", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Units != 1 || sum.Reused != 1 || !slices.Equal(readLines(t, logFile), []string{"tests/ATest.php"}) {
		t.Fatalf("stale dep resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}

	// Shared-state taint soundness across --resume (both orders):
	// 1. BTest (reader) recorded first as Complete; subsequent --resume runs ATest (writer) which triggers re-running
	//    reused BTest so SharedStateTaint marks BTest incomplete.
	// 2. Subsequent --resume refuses to reuse ATest because of SharedStateReason.
	t.Setenv("BGRAPH_FAKE_PHP_TAINT", "1")
	stateTaint := t.TempDir()
	ixTaint, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: stateTaint, PHP: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer ixTaint.Close()
	if _, err := ixTaint.Record(context.Background(), RecordOptions{Eco: "php", Units: "*#tests/BTest.php", Jobs: 1, Timeout: time.Minute, AllowDirty: true}); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(logFile)
	sum, err = ixTaint.Record(context.Background(), RecordOptions{Eco: "php", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Reused != 0 || sum.Units != 2 {
		t.Fatalf("resume with new shared-state writer must re-check reused reader: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}
	recs, _ = dynamic.Load(dynamic.StorePath(stateTaint, "php"))
	latestByUnit := map[string]dynamic.Record{}
	for _, r := range recs {
		latestByUnit[r.Unit] = r
	}
	var aTainted, bTainted bool
	for unit, r := range latestByUnit {
		if strings.HasSuffix(unit, "#tests/ATest.php") && strings.Contains(r.Incomplete, phpdyn.SharedStateReason) {
			aTainted = true
		}
		if strings.HasSuffix(unit, "#tests/BTest.php") && !r.Complete && strings.Contains(r.Incomplete, "reads shared state another test file wrote") {
			bTainted = true
		}
	}
	if !aTainted || !bTainted {
		t.Fatalf("expected both writer and reader tainted: aTainted=%v bTainted=%v recs=%+v", aTainted, bTainted, latestByUnit)
	}
	_ = os.Remove(logFile)
	sum, err = ixTaint.Record(context.Background(), RecordOptions{Eco: "php", Jobs: 2, Timeout: time.Minute, Resume: true, AllowDirty: true})
	if err != nil || sum.Units != 2 || sum.Reused != 0 {
		t.Fatalf("stored shared-state writer must not be reused on resume: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}
}

// Review fixes of Resume (Python, Node, Ruby and PHP share the rule): an ecosystem kept whole by Resume is in the summary, a
// record made with another caller Env is run again, and a file added since the record (which a new run could pick up) makes
// every record of an older tree run again.
func TestRecordResumeEnvAddedFilesAndSummary(t *testing.T) {
	fake := buildFakeRuntime(t)
	t.Setenv("BGRAPH_FAKE_MODE", "node")
	logFile := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("BGRAPH_FAKE_LOG", logFile)
	root := testRepo(t, map[string]string{
		"package.json":    `{"name":"x","private":true,"type":"module"}` + "\n",
		"src/a.mjs":       "export const A = 1;\n",
		"src/b.mjs":       "export const B = 1;\n",
		"test/a.test.mjs": "import '../src/a.mjs';\n",
		"test/b.test.mjs": "import '../src/b.mjs';\n",
	})
	state := t.TempDir()
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: state, Node: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	record := func(env ...string) RecordSummary {
		t.Helper()
		_ = os.Remove(logFile)
		sum, err := ix.Record(context.Background(), RecordOptions{Eco: "node", Jobs: 2, Timeout: time.Minute, Resume: true, Env: env})
		if err != nil {
			t.Fatalf("record: %v (%+v)", err, sum)
		}
		return sum
	}
	if sum := record(); sum.Units != 2 || sum.Reused != 0 {
		t.Fatalf("first: %+v", sum)
	}
	sum := record()
	if sum.Units != 0 || sum.Reused != 2 || !slices.Equal(sum.Ecos, []string{"node"}) || sum.Store != dynamic.StorePath(state, "node") {
		t.Fatalf("all reused: ecos/store must name node: %+v", sum)
	}
	if sum := record("X=1"); sum.Units != 2 || sum.Reused != 0 {
		t.Fatalf("other Env must run again: %+v", sum)
	}
	if sum := record("X=1"); sum.Units != 0 || sum.Reused != 2 {
		t.Fatalf("same Env must be reused: %+v", sum)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "node"))
	for _, r := range recs {
		if r.RunEnv == "" {
			t.Errorf("%s: no RunEnv for a recording with Env", r.Unit)
		}
	}

	// A file added and committed since the records (here a plain module; a conftest.py or __mocks__ file in real projects).
	if err := os.WriteFile(filepath.Join(root, "src", "c.mjs"), []byte("export const C = 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"add", "-A"}, {"commit", "-q", "-m", "add c"}} {
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if sum := record("X=1"); sum.Units != 2 || sum.Reused != 0 {
		t.Fatalf("records of a tree without src/c.mjs must run again: %+v", sum)
	}
	if sum := record("X=1"); sum.Units != 0 || sum.Reused != 2 {
		t.Fatalf("records of the new tree are reused: %+v", sum)
	}
}

// An interrupted PHP recording cannot check shared state: a finished test file that read a file outside the repository is
// stored incomplete (a writer may not have run), and Resume runs it again.
func TestRecordPHPInterruptedReaderIsUnchecked(t *testing.T) {
	fake := buildFakeRuntime(t)
	t.Setenv("BGRAPH_FAKE_MODE", "php")
	t.Setenv("BGRAPH_FAKE_PHP_TAINT", "1")
	logFile := filepath.Join(t.TempDir(), "calls.log")
	t.Setenv("BGRAPH_FAKE_LOG", logFile)
	root := testRepo(t, map[string]string{
		"composer.json": `{"name":"x/y","require-dev":{"phpunit/phpunit":"^11.0"}}` + "\n",
		"phpunit.xml": `<?xml version="1.0"?>
<phpunit><testsuites><testsuite name="all"><directory>tests</directory></testsuite></testsuites></phpunit>
`,
		".gitignore":      "/vendor/\n",
		"src/A.php":       "<?php\nfunction fa() { return 1; }\n",
		"src/B.php":       "<?php\nfunction fb() { return 2; }\n",
		"tests/ATest.php": "<?php\nrequire_once __DIR__.'/../src/A.php';\n",
		"tests/BTest.php": "<?php\nrequire_once __DIR__.'/../src/B.php';\n",
	})
	for rel, body := range map[string]string{
		"vendor/bin/phpunit":             "#!/bin/sh\n",
		"vendor/autoload.php":            "<?php\n",
		"vendor/composer/installed.json": `{"packages":[{"name":"phpunit/phpunit","version":"11.0.0"}]}` + "\n",
	} {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	state := t.TempDir()
	ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: state, PHP: fake})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// Only the reader runs, and the recording is cancelled as it finishes: ATest (the writer) never ran.
	_, err = ix.Record(ctx, RecordOptions{Eco: "php", Units: "*#tests/BTest.php", Jobs: 1, Timeout: time.Minute,
		Progress: func(done, _ int, _ DynamicRecord, _ time.Duration, _ string) { cancel() }})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "php"))
	if len(recs) != 1 || recs[0].Complete || !strings.Contains(recs[0].Incomplete, phpdyn.InterruptedReason) {
		t.Fatalf("interrupted reader must be stored unchecked: %+v", recs)
	}
	_ = os.Remove(logFile)
	sum, err := ix.Record(context.Background(), RecordOptions{Eco: "php", Jobs: 1, Timeout: time.Minute, Resume: true})
	if err != nil || sum.Reused != 0 || sum.Units != 2 {
		t.Fatalf("resume must run the unchecked reader again: err=%v sum=%+v calls=%v", err, sum, readLines(t, logFile))
	}
}
