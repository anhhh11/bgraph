package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/evalkit"
)

func TestEvalFlagAndStringHelpers(t *testing.T) {
	var m multi
	if err := m.Set("a/b,c/d"); err != nil {
		t.Fatal(err)
	}
	if err := m.Set("e/f"); err != nil {
		t.Fatal(err)
	}
	if m.String() != "a/b,c/d,e/f" || len(m) != 3 {
		t.Fatalf("multi = %v (%q)", m, m.String())
	}

	var mf multiFlag
	if err := mf.Set("dir1=m1.json"); err != nil {
		t.Fatal(err)
	}
	if err := mf.Set("dir2=m2.json"); err != nil {
		t.Fatal(err)
	}
	if mf.String() != "dir1=m1.json,dir2=m2.json" || len(mf) != 2 {
		t.Fatalf("multiFlag = %v (%q)", mf, mf.String())
	}

	if !contains("Alpha, Beta ,gamma", "beta") || contains("Alpha,Beta", "delta") {
		t.Errorf("contains mismatch")
	}
	if !containsFold([]string{"Foo", "Bar"}, "baz", "bar") || containsFold([]string{"Foo"}, "baz") {
		t.Errorf("containsFold mismatch")
	}
	if splitList("") != nil || !slices.Equal(splitList("a,b"), []string{"a", "b"}) {
		t.Errorf("splitList mismatch")
	}
	if sets := defaultPythonDynSets(); len(sets) != 2 || !strings.Contains(sets[0], "t2-python.json") {
		t.Errorf("defaultPythonDynSets = %v", sets)
	}

	fs := flag.NewFlagSet("test", flag.ContinueOnError)
	_ = fs.String("alpha", "def", "")
	_ = fs.String("beta", "def", "")
	if err := fs.Parse([]string{"--alpha", "val"}); err != nil {
		t.Fatal(err)
	}
	if !flagSet(fs, "alpha") || flagSet(fs, "beta") {
		t.Errorf("flagSet mismatch")
	}

	if firstLine("hello\nworld") != "hello" {
		t.Errorf("firstLine newline")
	}
	long := strings.Repeat("x", 200)
	if len(firstLine(long)) != 160 {
		t.Errorf("firstLine truncation len = %d, want 160", len(firstLine(long)))
	}
}

func TestMetaStringAndLogger(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(closeLogs)
	meta := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(meta, []byte(`{"python_datasets":{"ds1":"rev123"},"other":"str"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := metaString(meta, "python_datasets", "ds1"); got != "rev123" {
		t.Errorf("metaString = %q, want rev123", got)
	}
	if got := metaString(meta, "python_datasets", "missing"); got != "" {
		t.Errorf("metaString missing sub = %q", got)
	}
	if got := metaString(meta, "other", "k"); got != "" {
		t.Errorf("metaString non-object = %q", got)
	}
	if got := metaString(filepath.Join(dir, "nope.json"), "a", "b"); got != "" {
		t.Errorf("metaString missing file = %q", got)
	}
	bad := filepath.Join(dir, "bad.json")
	os.WriteFile(bad, []byte("{bad"), 0o644)
	if got := metaString(bad, "a", "b"); got != "" {
		t.Errorf("metaString bad json = %q", got)
	}

	logDir := filepath.Join(dir, "logs")
	log := logger(logDir)
	log("hello %s %d", "eval", 42)
	b, err := os.ReadFile(filepath.Join(logDir, "run.log"))
	if err != nil || !strings.Contains(string(b), "hello eval 42") {
		t.Fatalf("run.log: %q %v", string(b), err)
	}
}

func TestLocNameConversionsAndReport(t *testing.T) {
	if n := jvmLocName(evalkit.JVMTestLoc{Name: "t", Task: true}); n.Cat != "task" {
		t.Errorf("jvm task: %+v", n)
	}
	if n := jvmLocName(evalkit.JVMTestLoc{Name: "nf", NotFound: true}); n.Cat != "notfound" {
		t.Errorf("jvm notfound: %+v", n)
	}
	if n := jvmLocName(evalkit.JVMTestLoc{Name: "am", Ambiguous: true}); n.Cat != "ambiguous" {
		t.Errorf("jvm ambiguous: %+v", n)
	}
	if n := jvmLocName(evalkit.JVMTestLoc{Name: "u", Files: []string{"A.java"}}); n.Cat != "unique" {
		t.Errorf("jvm unique: %+v", n)
	}

	if n := goLocName(evalkit.GoTestLoc{NotFound: true}); n.Cat != "notfound" {
		t.Errorf("go notfound: %+v", n)
	}
	if n := goLocName(evalkit.GoTestLoc{Ambiguous: true}); n.Cat != "ambiguous" {
		t.Errorf("go ambiguous: %+v", n)
	}
	if n := goLocName(evalkit.GoTestLoc{Func: "TestA", Units: []string{"go:a"}}); n.Cat != "unique" || n.Class != "TestA" {
		t.Errorf("go unique: %+v", n)
	}

	if n := rbLocName(evalkit.RbTestLoc{NotUnit: true}); n.Cat != "notfound" {
		t.Errorf("rb notunit: %+v", n)
	}
	if n := rbLocName(evalkit.RbTestLoc{Ambiguous: true}); n.Cat != "ambiguous" {
		t.Errorf("rb ambiguous: %+v", n)
	}
	if n := rbLocName(evalkit.RbTestLoc{Files: []string{"spec/a_spec.rb"}}); n.Cat != "unique" {
		t.Errorf("rb unique: %+v", n)
	}

	if n := dartLocName(evalkit.DartTestLoc{Hook: true}); n.Cat != "task" {
		t.Errorf("dart hook: %+v", n)
	}
	if n := dartLocName(evalkit.DartTestLoc{NotFound: true}); n.Cat != "notfound" {
		t.Errorf("dart notfound: %+v", n)
	}
	if n := dartLocName(evalkit.DartTestLoc{Ambiguous: true}); n.Cat != "ambiguous" {
		t.Errorf("dart ambiguous: %+v", n)
	}
	if n := dartLocName(evalkit.DartTestLoc{Files: []string{"test/a_test.dart"}}); n.Cat != "unique" {
		t.Errorf("dart unique: %+v", n)
	}

	if n := dotnetLocName(evalkit.DotnetTestLoc{NotFound: true}); n.Cat != "notfound" {
		t.Errorf("dotnet notfound: %+v", n)
	}
	if n := dotnetLocName(evalkit.DotnetTestLoc{Ambiguous: true}); n.Cat != "ambiguous" {
		t.Errorf("dotnet ambiguous: %+v", n)
	}
	if n := dotnetLocName(evalkit.DotnetTestLoc{Class: "A"}); n.Cat != "unique" {
		t.Errorf("dotnet unique: %+v", n)
	}

	var agg locAgg
	agg.add(locName{Cat: "unique", Scanned: true})
	agg.add(locName{Cat: "ambiguous"})
	agg.add(locName{Cat: "notfound"})
	agg.add(locName{Cat: "task"})
	if agg.names != 4 || agg.uniq != 1 || agg.amb != 1 || agg.nf != 1 || agg.task != 1 || agg.scanned != 1 {
		t.Fatalf("locAgg = %+v", agg)
	}

	// Smoke-test printLocateReport with mixed categories including n2p and errors.
	printLocateReport([]locRow{
		{
			ID: "t1", Repo: "org/repo", Kind: "n2p", F2P: 4,
			Names: []locName{
				{Name: "a", Form: "fqn", Cat: "unique", Files: []string{"a.go"}, InPatch: true},
				{Name: "b", Form: "fqn", Cat: "ambiguous", Files: []string{"a.go", "b.go"}},
				{Name: "c", Form: "bare", Cat: "notfound", InPatch: true},
				{Name: "d", Form: "task", Cat: "task"},
			},
		},
		{ID: "t2", Repo: "org/repo", Err: "boom"},
	}, 2)
}

func TestMarkdownAndProviderWriters(t *testing.T) {
	gibMD := jvmGibMD([]evalkit.JVMGibRow{
		{ID: "i1", Repo: "org/a", Status: "ok"},
		{ID: "i2", Repo: "org/a", Status: "violation", Scope: "graph", Selected: 1, Units: 3, GIB: 2, Missing: []string{"m2"}, Changed: []string{"a.java"}},
		{ID: "i3", Repo: "org/b", Status: "skipped:no-wrapper", Detail: "missing mvnw\nline2"},
		{ID: "i4", Repo: "org/b", Status: "tool_failed", Detail: "exit 1"},
	})
	for _, want := range []string{"GIB superset check", "org/a", "org/b", "missing [m2]", "missing mvnw"} {
		if !strings.Contains(gibMD, want) {
			t.Errorf("jvmGibMD missing %q:\n%s", want, gibMD)
		}
	}

	dnMD := dotnetAffectedMD([]evalkit.DotnetAffectedRow{
		{ID: "d1", Repo: "org/d", Status: "ok"},
		{ID: "d2", Repo: "org/d", Status: "violation", Scope: "graph", Selected: 1, Units: 2, Affected: 2, Missing: []string{"Tests.csproj"}, Changed: []string{"A.cs"}},
		{ID: "d3", Repo: "org/d", Status: "skipped:old-sdk", Detail: "sdk 6"},
	})
	for _, want := range []string{"dotnet-affected superset check", "Tests.csproj", "skipped:old-sdk"} {
		if !strings.Contains(dnMD, want) {
			t.Errorf("dotnetAffectedMD missing %q:\n%s", want, dnMD)
		}
	}

	goOut := t.TempDir()
	err := writeGoProvider(goOut, []evalkit.GoProviderResult{
		{Repo: "org/b", Commit: "1234567890abcdef", GOOS: "linux", Modules: 1, Listed: 5, WithTst: 3, Units: 3, Match: true},
		{Repo: "org/a", Commit: "abcdef1234567890", GOOS: "windows", Error: "failed", Failed: []string{"pkg/x"}, Mismatches: []string{"edge"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	mdBytes, err := os.ReadFile(filepath.Join(goOut, "go-provider.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(mdBytes), "org/a") || !strings.Contains(string(mdBytes), "MISMATCH edge") {
		t.Errorf("go-provider.md:\n%s", mdBytes)
	}
	if _, err := os.Stat(filepath.Join(goOut, "go-provider.json")); err != nil {
		t.Errorf("go-provider.json missing: %v", err)
	}
}

func TestRenderReplayDyn(t *testing.T) {
	dir := t.TempDir()
	f1 := filepath.Join(dir, "r1.json")
	f2 := filepath.Join(dir, "r2.json")
	writeJSON := func(p string, rs []evalkit.DynReplayResult) {
		b, _ := json.Marshal(rs)
		if err := os.WriteFile(p, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	writeJSON(f1, []evalkit.DynReplayResult{{Repo: "a/one", Commits: []evalkit.DynReplayCommit{{C: "1"}}}})
	writeJSON(f2, []evalkit.DynReplayResult{
		{Repo: "a/one", Commits: []evalkit.DynReplayCommit{{C: "2", Hybrid: map[string]evalkit.DynSel{"fresh": {}}}}},
		{Repo: "b/two"},
	})

	outDir := filepath.Join(dir, "out")
	code, err := renderReplayDyn(outDir, []string{f1, f2}, []string{"default"})
	if err != nil || code != 0 {
		t.Fatalf("renderReplayDyn: code=%d err=%v", code, err)
	}
	b, err := os.ReadFile(filepath.Join(outDir, "replaydyn.json"))
	if err != nil {
		t.Fatal(err)
	}
	var merged []evalkit.DynReplayResult
	if err := json.Unmarshal(b, &merged); err != nil || len(merged) != 2 || merged[0].Commits[0].C != "2" {
		t.Fatalf("merged replaydyn.json: err=%v merged=%+v", err, merged)
	}
	if code, err := renderReplayDyn(outDir, []string{filepath.Join(dir, "missing.json")}, []string{"default"}); err == nil || code != 1 {
		t.Errorf("expected error for missing file: code=%d err=%v", code, err)
	}
}

func TestCmdManifestAndValidationErrors(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(closeLogs) // runs before the TempDir removal: the commands leave their run.log open
	tasksFile := filepath.Join(dir, "tasks.jsonl")
	lines := []string{
		`{"instance_id":"r1-1","repo":"org/alpha","source":"mswe","base_commit":"aaa"}`,
		`{"instance_id":"r2-1","repo":"org/beta","source":"mswe","base_commit":"bbb"}`,
		`{"instance_id":"r3-1","repo":"org/gamma","source":"mswe","base_commit":"ccc"}`,
		`{"instance_id":"r4-1","repo":"catchorg/Catch2","source":"mswe","base_commit":"ddd"}`,
	}
	if err := os.WriteFile(tasksFile, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	metaFile := filepath.Join(dir, "meta.json")
	if err := os.WriteFile(metaFile, []byte(`{"SWE-bench/SWE-bench_Multilingual":"rev1","python_datasets":{"princeton-nlp/SWE-bench_Verified":"rev2"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, eco := range []string{"node", "python", "rust", "go", "ruby", "cpp", "swift", "php", "dart"} {
		outPath := filepath.Join(dir, "man-"+eco+".json")
		args := []string{"--tasks", tasksFile, "--meta", metaFile, "--ecosystem", eco, "--out", outPath}
		if eco == "node" {
			args = append(args, "--replay", "ORG/ALPHA,org/extra")
		}
		if err := cmdManifest(args); err != nil {
			t.Fatalf("cmdManifest(%s): %v", eco, err)
		}
		b, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatalf("read manifest(%s): %v", eco, err)
		}
		var man evalkit.Manifest
		if err := json.Unmarshal(b, &man); err != nil || len(man.Repos) < 4 {
			t.Fatalf("invalid manifest(%s): err=%v repos=%d", eco, err, len(man.Repos))
		}
	}

	// Required-flag validation across subcommands (all return clean errors without running external tools).
	ctx := context.Background()
	if err := cmdT1(ctx, nil); err == nil {
		t.Error("cmdT1 accepted missing flags")
	}
	if err := cmdReplay(ctx, nil); err == nil {
		t.Error("cmdReplay accepted missing flags")
	}
	if err := cmdBaseline(ctx, nil); err == nil {
		t.Error("cmdBaseline accepted missing subcommand")
	}
	if err := cmdLockdiff(ctx, nil); err == nil {
		t.Error("cmdLockdiff accepted missing flags")
	}
	if err := cmdLockdiff(ctx, []string{"--format", "unknown", "--repos", "a__b", "--work", dir, "--out", filepath.Join(dir, "ld")}); err == nil {
		t.Error("cmdLockdiff accepted unknown format")
	}
	if err := cmdRustLocate(ctx, nil); err == nil {
		t.Error("cmdRustLocate accepted missing flags")
	}
	if err := cmdPyLocate(ctx, nil); err == nil {
		t.Error("cmdPyLocate accepted missing flags")
	}
	if err := cmdJVMLocate(ctx, nil, "jvm"); err == nil {
		t.Error("cmdJVMLocate accepted missing flags")
	}
	if err := cmdCargoMeta(ctx, nil); err == nil {
		t.Error("cmdCargoMeta accepted missing flags")
	}
	if err := cmdJVMGib(ctx, nil); err == nil {
		t.Error("cmdJVMGib accepted missing flags")
	}
	if err := cmdJVMProvider(ctx, nil); err == nil {
		t.Error("cmdJVMProvider accepted missing flags")
	}
	if err := cmdDotnetAffected(ctx, nil); err == nil {
		t.Error("cmdDotnetAffected accepted missing flags")
	}
	if err := cmdDotnetProvider(ctx, nil); err == nil {
		t.Error("cmdDotnetProvider accepted missing flags")
	}
	if err := cmdGoProvider(ctx, nil); err == nil {
		t.Error("cmdGoProvider accepted missing flags")
	}
	if err := cmdSwiftProvider(ctx, nil); err == nil {
		t.Error("cmdSwiftProvider accepted missing flags")
	}
	if err := cmdCPPProvider(ctx, nil); err == nil {
		t.Error("cmdCPPProvider accepted missing flags")
	}
	if code, err := cmdT2Dyn(ctx, []string{"--set", "bad-spec", "--out", filepath.Join(dir, "t2d")}); err == nil || code != 2 {
		t.Errorf("cmdT2Dyn bad --set: code=%d err=%v", code, err)
	}
	if code, err := cmdReplayDyn(ctx, []string{"--set", "bad-spec", "--out", filepath.Join(dir, "rd")}); err == nil || code != 2 {
		t.Errorf("cmdReplayDyn bad --set: code=%d err=%v", code, err)
	}
}
