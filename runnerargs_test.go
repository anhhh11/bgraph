package bgraph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/dynamic"
	"github.com/qxbao/bgraph/internal/rules"
)

func TestRelevantArgs(t *testing.T) {
	cases := []struct {
		run  string
		args []string
		want []string
	}{
		{"go", []string{"-count=1", "-v", "-timeout", "5m", "-tags=dev", "-p", "4"}, []string{"-tags=dev"}},
		{"go", []string{"-race", "-count", "1"}, []string{"-race"}},
		{"pytest", []string{"-q", "-n", "4", "-m", "not slow", "-rA"}, []string{"-m", "not slow"}},
		{"maven", []string{"-B", "-Dmaven.repo.local=/tmp/m2", "-Pintegration"}, []string{"-Pintegration"}},
		{"cargo", []string{"-q", "-j", "4", "--color=always", "--release", "--features", "serde"}, []string{"--release", "--features", "serde"}},
		{"swift", []string{"--configuration", "release"}, []string{"--configuration", "release"}}, // a runner without a neutral table: everything counts
	}
	for _, c := range cases {
		if got := relevantArgs(c.run, c.args); !slices.Equal(got, c.want) {
			t.Errorf("%s %q: %q, want %q", c.run, c.args, got, c.want)
		}
	}
	if runnerKey("go", []string{"-count=1", "-v"}, nil) != "" {
		t.Error("neutral flags alone must give no key")
	}
	if runnerKey("go", []string{"-tags=dev"}, nil) == runnerKey("go", []string{"-tags=dev"}, []string{"CGO_ENABLED=0"}) {
		t.Error("the environment must be part of the key")
	}
}

func TestSplitGoArgs(t *testing.T) {
	b, tst, why := splitGoArgs([]string{"-tags", "dev", "-race", "-short", "-gcflags=all=-N"})
	if why != "" || !slices.Equal(b, []string{"-tags", "dev", "-race", "-gcflags=all=-N"}) || !slices.Equal(tst, []string{"-test.short"}) {
		t.Fatalf("build %q test %q why %q", b, tst, why)
	}
	if _, _, why := splitGoArgs([]string{"-run", "TestX"}); why == "" {
		t.Error("-run cannot be reproduced by a recording")
	}
}

func TestSplitCargoArgs(t *testing.T) {
	b, tst, why := splitCargoArgs([]string{"--features", "serde", "--release", "--", "--nocapture"})
	if why != "" || !slices.Equal(b, []string{"--features", "serde", "--release"}) || !slices.Equal(tst, []string{"--nocapture"}) {
		t.Fatalf("build %q test %q why %q", b, tst, why)
	}
	for _, bad := range [][]string{
		{"--lib"},
		{"--no-run"},
		{"--", "--exact", "foo"},
		{"--", "--skip", "bar"},
		{"--", "filter_str"},
	} {
		if _, _, why := splitCargoArgs(bad); why == "" {
			t.Errorf("%q must be rejected", bad)
		}
	}
}

func TestRunnerSetupLookup(t *testing.T) {
	rf, err := rules.Parse("bgraph.toml", []byte("[runner_args]\ngo = [\"-tags=file\"]\n\"go@./server/\" = [\"-tags=server\"]\n\n[runner_env]\npytest = [\"APP_ENV=test\"]\n"))
	if err != nil {
		t.Fatal(err)
	}
	ix := &Index{opt: Options{RunnerArgs: map[string][]string{"go@tools": {"-tags=opt"}}}}
	for _, c := range []struct{ project, want string }{{"server", "-tags=server"}, {"tools", "-tags=opt"}, {".", "-tags=file"}, {"other", "-tags=file"}} {
		if got := strings.Join(ix.runnerSetupOf(rf, "go", c.project).args, " "); got != c.want {
			t.Errorf("go in %s: %q, want %q", c.project, got, c.want)
		}
	}
	if s := ix.runnerSetupOf(rf, "pytest", "."); !slices.Equal(s.env, []string{"APP_ENV=test"}) || s.key == "" {
		t.Errorf("pytest env %+v", s)
	}
	for _, bad := range []string{"[runner_args]\n\"go@../x\" = []\n", "[runner_args]\n\"Go\" = []\n", "[runner_env]\ngo = [\"NOEQUALS\"]\n"} {
		if _, err := rules.Parse("bgraph.toml", []byte(bad)); err == nil {
			t.Errorf("%q must be rejected", bad)
		}
	}
	if _, err := Open(context.Background(), ".", Options{MemoryOnly: true, RunnerArgs: map[string][]string{"go@/abs": nil}}); err == nil {
		t.Error("an absolute project key must be rejected")
	}
}

func TestRekey(t *testing.T) {
	keys := map[string]string{"go:a": "K"}
	recs := []dynamic.Record{{Unit: "go:a#T1", Env: mixEnv("E", "K")}, {Unit: "go:a#T2", Env: "E"}, {Unit: "go:b#T", Env: "E"}}
	got := rekey(recs, keys, func(string) string { return "E" })
	if got[0].Env != "E" || got[1].Env == "E" || got[2].Env != "E" {
		t.Fatalf("rekey: %+v", got)
	}
	if recs[0].Env == "E" {
		t.Fatal("rekey modified its input")
	}
}

const goDevTotal = `package shop

var hooks []func(int) int

// Total applies the hooks.
func Total(x int) int {
	for _, h := range hooks {
		x = h(x)
	}
	return x
}
`

const goDevHook = `//go:build dev

package shop

func init() { hooks = append(hooks, devBonus) }

func devBonus(x int) int {
	return x + 1
}
`

const goDevTest = `package shop

import "testing"

func TestTotal(t *testing.T) {
	if Total(1) < 1 {
		t.Fatal("total")
	}
}

func TestOther(t *testing.T) {}
`

// TestRecordGoRunnerArgs: a file compiled only with -tags dev. Recorded and selected with the runner arguments, a change to it keeps
// the test that runs it; selected without them (or recorded without them), the records do not match and nothing is narrowed on their
// account; a neutral flag does not matter.
func TestRecordGoRunnerArgs(t *testing.T) {
	if testing.Short() {
		t.Skip("builds instrumented test binaries")
	}
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go")
	}
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	t.Setenv("GOFLAGS", "")
	t.Setenv("GOWORK", "off")
	t.Setenv("GOTOOLCHAIN", "local")
	root := testRepo(t, map[string]string{
		"go.mod":             "module example.com/shop\n\ngo 1.21\n",
		"shop/total.go":      goDevTotal,
		"shop/hook_dev.go":   goDevHook,
		"shop/total_test.go": goDevTest,
	})
	state := t.TempDir()
	ctx := context.Background()
	open := func(args map[string][]string) *Index {
		t.Helper()
		ix, err := Open(ctx, root, Options{MemoryOnly: true, StateDir: state, Go: goExe, RunnerArgs: args})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ix.Close() })
		return ix
	}
	dev := map[string][]string{"go": {"-tags=dev", "-count=1"}}
	if _, err := open(dev).Record(ctx, RecordOptions{Eco: "go", Jobs: 2, Timeout: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "go"))
	for _, r := range recs {
		if r.Unit == "go:shop#TestTotal" && (r.Deps["shop/hook_dev.go"] == "" || r.LineCov["shop/hook_dev.go"] == "") {
			t.Fatalf("TestTotal recorded without the dev build: deps %v", r.Deps)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "shop", "hook_dev.go"), []byte(strings.Replace(goDevHook, "x + 1", "x + 2", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	kept := func(ix *Index) (filter bool, run []string, note string) {
		t.Helper()
		s, err := ix.Select(ctx, Change{Base: "HEAD", Worktree: true, Dynamic: DynamicOn})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range s.Tests {
			if x.Unit == "go:shop" {
				return x.ClassFilter, x.Classes, notes(s)
			}
		}
		t.Fatalf("go:shop not selected: %+v", s.Tests)
		return false, nil, ""
	}
	// Same arguments (a neutral flag differs): the records are usable, TestTotal ran the changed hook, TestOther did not.
	if f, run, note := kept(open(map[string][]string{"go": {"-tags=dev", "-v"}})); !f || !slices.Equal(run, []string{"TestTotal"}) {
		t.Fatalf("with -tags=dev: filter=%v run=%v (%s)", f, run, note)
	}
	// Without the arguments: the records were made in another environment, the package runs whole.
	if f, run, note := kept(open(nil)); f {
		t.Fatalf("without runner arguments the records must not narrow: run=%v (%s)", run, note)
	}
	// The same arguments under a project key of the module ("go@."): same records.
	if f, run, note := kept(open(map[string][]string{"go@.": {"-tags=dev"}})); !f || !slices.Equal(run, []string{"TestTotal"}) {
		t.Fatalf("with go@.: filter=%v run=%v (%s)", f, run, note)
	}

	// End-to-end record -> select -> Commands -> ShellLine parity via bgraph.toml [runner_args] and [runner_env]:
	// 1. Adding [runner_env] without re-recording invalidates the earlier record (env is part of runnerKey) while still
	//    propagating -tags=dev and BGRAPH_E2E_ENV=ok onto Commands!
	tomlCfg := "[runner_args]\n\"go@.\" = [\"-tags=dev\"]\n\n[runner_env]\ngo = [\"BGRAPH_E2E_ENV=ok\"]\n"
	if err := os.WriteFile(filepath.Join(root, "bgraph.toml"), []byte(tomlCfg), 0o644); err != nil {
		t.Fatal(err)
	}
	ixToml := open(nil)
	unrecSel, err := ixToml.Select(ctx, Change{Base: "HEAD", Worktree: true, Dynamic: DynamicOn})
	if err != nil {
		t.Fatal(err)
	}
	unrecPlan, err := Commands(unrecSel, CommandOptions{})
	if err != nil || len(unrecPlan.Commands) != 1 ||
		!slices.Equal(unrecPlan.Commands[0].Argv, []string{"go", "test", "-tags=dev", "./shop"}) ||
		!slices.Equal(unrecPlan.Commands[0].Env, []string{"BGRAPH_E2E_ENV=ok"}) {
		t.Fatalf("unrecorded env plan = %+v (%v)", unrecPlan, err)
	}

	// 2. Record at clean HEAD using bgraph.toml ([runner_args] + [runner_env]), edit hook_dev.go, select & execute ShellLine!
	if err := os.WriteFile(filepath.Join(root, "shop", "hook_dev.go"), []byte(goDevHook), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := open(nil).Record(ctx, RecordOptions{Eco: "go", Jobs: 2, Timeout: 5 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shop", "hook_dev.go"), []byte(strings.Replace(goDevHook, "x + 1", "x + 2", 1)), 0o644); err != nil {
		t.Fatal(err)
	}
	sel, err := open(nil).Select(ctx, Change{Base: "HEAD", Worktree: true, Dynamic: DynamicOn})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := Commands(sel, CommandOptions{})
	if err != nil || len(plan.Commands) != 1 {
		t.Fatalf("Commands with bgraph.toml [runner_args]: %+v (%v)", plan, err)
	}
	wantArgv := []string{"go", "test", "-tags=dev", "-run", "^(TestTotal)$", "./shop"}
	if !slices.Equal(plan.Commands[0].Argv, wantArgv) || !slices.Equal(plan.Commands[0].Env, []string{"BGRAPH_E2E_ENV=ok"}) {
		t.Fatalf("plan command = %+v, want argv=%v env=[BGRAPH_E2E_ENV=ok]", plan.Commands[0], wantArgv)
	}
	if bash, berr := exec.LookPath("bash"); berr == nil {
		shCmd := exec.Command(bash, "-c", ShellLine(plan.Commands[0]))
		shCmd.Dir = root
		if out, err := shCmd.CombinedOutput(); err != nil {
			t.Fatalf("executing generated ShellLine failed: %v\n%s", err, out)
		}
	}
	rawPlan, err := Commands(sel, CommandOptions{NoRunnerArgs: true})
	if err != nil || len(rawPlan.Commands) != 1 || slices.Contains(rawPlan.Commands[0].Argv, "-tags=dev") || len(rawPlan.Commands[0].Env) != 0 {
		t.Fatalf("NoRunnerArgs did not strip runner setup: %+v (%v)", rawPlan, err)
	}
}

// TestRecordNodeRunnerArgs: node --test with --conditions=dev resolves a subpath import to a file only that condition loads.
// Both tests go through a computed import(), so a change to that file selects both statically. Recorded with the runner
// arguments, the test that imports it passes and depends on the dev file; a change to that file keeps it and narrows the other
// one; selected without the arguments, the records do not match and nothing is narrowed on their account.
func TestRecordNodeRunnerArgs(t *testing.T) {
	nodeExe := testNode(t)
	test := "import test from 'node:test';\nimport assert from 'node:assert';\nimport { load } from '../src/loader.mjs';\n"
	root := testRepo(t, map[string]string{
		"package.json":    `{"name":"x","private":true,"type":"module","imports":{"#impl":{"dev":"./src/dev.mjs","default":"./src/prod.mjs"}}}` + "\n",
		"src/loader.mjs":  "export const load = (p) => import(p);\n",
		"src/dev.mjs":     "export const M = 'dev';\n",
		"src/prod.mjs":    "export const M = 'prod';\n",
		"test/a.test.mjs": test + "test('a', async () => { assert.equal((await load('#impl')).M, 'dev'); });\n",
		"test/b.test.mjs": test + "test('b', () => { assert.ok(true); });\n",
	})
	state := t.TempDir()
	ctx := context.Background()
	open := func(args map[string][]string) *Index {
		t.Helper()
		ix, err := Open(ctx, root, Options{MemoryOnly: true, StateDir: state, Node: nodeExe, RunnerArgs: args})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ix.Close() })
		return ix
	}
	dev := map[string][]string{"node-test": {"--conditions=dev"}}
	sum, err := open(dev).Record(ctx, RecordOptions{Eco: "node", Jobs: 2, Timeout: 3 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Recorded != 2 || len(sum.Skipped) > 0 {
		t.Fatalf("summary %+v", sum)
	}
	recs, _ := dynamic.Load(dynamic.StorePath(state, "node"))
	for _, r := range recs {
		if r.Unit == "test/a.test.mjs" && (!r.Pass || !r.Complete || r.Deps["src/dev.mjs"] == "" || r.Deps["src/prod.mjs"] != "") {
			t.Fatalf("a.test recorded without --conditions=dev: pass=%v complete=%v (%s) deps %v", r.Pass, r.Complete, r.Incomplete, r.Deps)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "src", "dev.mjs"), []byte("export const M = 'dev'; // edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	units := func(ix *Index) (kept, narrowed []string) {
		t.Helper()
		s, err := ix.Select(ctx, Change{Base: "HEAD", Worktree: true, Dynamic: DynamicOn})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range s.Tests {
			kept = append(kept, x.Unit)
		}
		for _, x := range s.Narrowed {
			narrowed = append(narrowed, x.Unit)
		}
		return kept, narrowed
	}
	if kept, narrowed := units(open(dev)); !slices.Equal(kept, []string{"test/a.test.mjs"}) || !slices.Equal(narrowed, []string{"test/b.test.mjs"}) {
		t.Fatalf("with --conditions=dev: kept %v narrowed %v", kept, narrowed)
	}
	if kept, narrowed := units(open(nil)); len(narrowed) > 0 || !slices.Equal(kept, []string{"test/a.test.mjs", "test/b.test.mjs"}) {
		t.Fatalf("without runner arguments the records must not narrow: kept %v narrowed %v", kept, narrowed)
	}
}
