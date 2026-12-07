package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qxbao/bgraph"
)

func initTestRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	os.WriteFile(cfg, nil, 0o644)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	for _, k := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+k+"_NAME", "t")
		t.Setenv("GIT_"+k+"_EMAIL", "t@example.com")
	}
	root := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "core.autocrlf=false"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q", "-b", "main")
	for rel, content := range files {
		write(t, root, rel, content)
	}
	run("add", "-A")
	run("commit", "-q", "-m", "init")
	return root
}

func TestToolsAffectedCommandsDependentsExplain(t *testing.T) {
	root := initTestRepo(t, map[string]string{
		"package.json":  `{"name":"demo","devDependencies":{"vitest":"^1.0.0"}}`,
		"src/a.ts":      "export const a = 1\n",
		"src/b.ts":      "import { a } from './a'\nexport const b = a\n",
		"src/b.test.ts": "import { b } from './b'\nconsole.log(b)\n",
		"src/c.test.ts": "console.log('c')\n",
		"src/dyn.ts":    "export const load = (x: string) => import(x)\n",
	})
	ctx := context.Background()
	ix, err := bgraph.Open(ctx, root, bgraph.Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	tools := NewTools(ix)

	// Clean working tree → scope none.
	affNone, err := tools.Affected(ctx, AffectedInput{Base: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if affNone.Scope != bgraph.TierNone || affNone.TestsTotal != 0 || affNone.Limit != DefaultLimit {
		t.Fatalf("clean affected: %+v", affNone)
	}
	if txt := affNone.Text(); !strings.Contains(txt, "scope: none") {
		t.Errorf("clean AffectedOutput.Text() = %q", txt)
	}
	cmdNone, err := tools.TestCommands(ctx, TestCommandsInput{Base: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if cmdNone.Scope != bgraph.TierNone || len(cmdNone.Commands) != 0 {
		t.Fatalf("clean commands: %+v", cmdNone)
	}
	if txt := cmdNone.Text(); !strings.Contains(txt, "nothing to run") {
		t.Errorf("clean TestCommandsOutput.Text() = %q", txt)
	}

	// Edit src/a.ts → selects src/b.test.ts only; also test PreviouslyFailed and Dynamic=false.
	write(t, root, "src/a.ts", "export const a = 2\n")
	dynFalse := false
	aff, err := tools.Affected(ctx, AffectedInput{
		Base:             "HEAD",
		PreviouslyFailed: []string{"src/c.test.ts"},
		Dynamic:          &dynFalse,
		Limit:            1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if aff.Scope != bgraph.TierGraph || aff.TestsTotal != 2 || len(aff.Tests) != 1 || !aff.Truncated || aff.Limit != 1 {
		t.Fatalf("truncated affected: %+v", aff)
	}
	if txt := aff.Text(); !strings.Contains(txt, "TRUNCATED") || !strings.Contains(txt, "selected tests:") {
		t.Errorf("AffectedOutput.Text() = %q", txt)
	}

	// Dynamic=true path on a repo without dynamic records still runs cleanly (widening/warnings present).
	dynTrue := true
	cmds, err := tools.TestCommands(ctx, TestCommandsInput{Base: "HEAD", Dynamic: &dynTrue})
	if err != nil {
		t.Fatal(err)
	}
	if cmds.Scope != bgraph.TierGraph || len(cmds.Commands) != 1 || !strings.Contains(cmds.Commands[0].Shell, "src/b.test.ts") {
		t.Fatalf("TestCommands: %+v", cmds)
	}
	if txt := cmds.Text(); !strings.Contains(txt, "run every command") || !strings.Contains(txt, "src/b.test.ts") {
		t.Errorf("TestCommandsOutput.Text() = %q", txt)
	}

	// DependentsOf: normal file + missing file + dynamic unresolved in scope + truncation.
	if _, err := tools.Dependents(ctx, DependentsInput{}); err == nil {
		t.Error("expected error for empty files")
	}
	deps, err := tools.Dependents(ctx, DependentsInput{Files: []string{"src/a.ts", "src/missing.ts"}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if deps.DependentsTotal != 2 || len(deps.Dependents) != 1 || !deps.Truncated || len(deps.Missing) != 1 || deps.UnresolvedTotal == 0 {
		t.Fatalf("Dependents: %+v", deps)
	}
	depText := deps.Text()
	for _, want := range []string{"queried: src/a.ts, src/missing.ts", "not in the graph", "unresolved imports", "dependents (tests first):", "[test] src/b.test.ts", "TRUNCATED"} {
		if !strings.Contains(depText, want) {
			t.Errorf("DependentsOutput.Text() missing %q:\n%s", want, depText)
		}
	}

	// ExplainSelection: empty target error + valid test target + default base fallback note.
	if _, err := tools.Explain(ctx, ExplainInput{Target: "   "}); err == nil {
		t.Error("expected error for blank target")
	}
	exp, err := tools.Explain(ctx, ExplainInput{Target: "src/b.test.ts", Base: "HEAD"})
	if err != nil {
		t.Fatal(err)
	}
	if exp.Scope != bgraph.TierGraph || exp.LinesTotal == 0 {
		t.Fatalf("Explain: %+v", exp)
	}
	if txt := exp.Text(); !strings.Contains(txt, "scope: graph") || !strings.Contains(txt, "src/b.test.ts") {
		t.Errorf("ExplainOutput.Text() = %q", txt)
	}

	// Missing base (no origin/main and no remote, single commit): default base still works or notes fallback.
	expFull, err := tools.Explain(ctx, ExplainInput{Target: "src/b.test.ts", Base: "does-not-exist-ref"})
	if err != nil {
		t.Fatal(err)
	}
	if expFull.Scope != bgraph.TierFull || expFull.WideningTotal == 0 {
		t.Fatalf("expected full scope for missing base: %+v", expFull)
	}
	if txt := expFull.Text(); !strings.Contains(txt, "SCOPE: FULL") || !strings.Contains(txt, "widening:") {
		t.Errorf("full ExplainOutput.Text() = %q", txt)
	}
}

func TestToolsCallDispatchAndErrors(t *testing.T) {
	root := initTestRepo(t, map[string]string{
		"package.json":  `{"name":"call","devDependencies":{"vitest":"^1.0.0"}}`,
		"src/a.ts":      "export const a = 1\n",
		"src/a.test.ts": "import { a } from './a'\nconsole.log(a)\n",
	})
	write(t, root, "src/a.ts", "export const a = 2\n")
	ctx := context.Background()
	ix, err := bgraph.Open(ctx, root, bgraph.Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	tools := NewTools(ix)

	// Empty and null args decode to zero-value input.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(`{"base":"HEAD"}`)} {
		res, err := tools.Call(ctx, ToolAffected, raw)
		if err != nil {
			t.Fatalf("Call(%s, %s): %v", ToolAffected, raw, err)
		}
		if _, ok := res.Structured.(AffectedOutput); !ok || res.Text == "" {
			t.Fatalf("unexpected affected result: %+v", res)
		}
	}

	if res, err := tools.Call(ctx, ToolTestCommands, json.RawMessage(`{"base":"HEAD"}`)); err != nil || !strings.Contains(res.Text, "src/a.test.ts") {
		t.Fatalf("Call(test_commands): %+v %v", res, err)
	}
	if res, err := tools.Call(ctx, ToolDependents, json.RawMessage(`{"files":["src/a.ts"]}`)); err != nil || !strings.Contains(res.Text, "src/a.test.ts") {
		t.Fatalf("Call(dependents_of): %+v %v", res, err)
	}
	if res, err := tools.Call(ctx, ToolExplain, json.RawMessage(`{"target":"src/a.test.ts","base":"HEAD"}`)); err != nil || !strings.Contains(res.Text, "src/a.test.ts") {
		t.Fatalf("Call(explain_selection): %+v %v", res, err)
	}

	// Unknown field rejected by DisallowUnknownFields.
	if _, err := tools.Call(ctx, ToolAffected, json.RawMessage(`{"unknown_field":1}`)); err == nil || !strings.Contains(err.Error(), "invalid arguments") {
		t.Errorf("expected invalid arguments error for unknown field, got %v", err)
	}
	// Malformed JSON rejected.
	if _, err := tools.Call(ctx, ToolTestCommands, json.RawMessage(`{bad`)); err == nil {
		t.Error("expected error for malformed json")
	}
	// Tool validation error propagates through Call.
	if _, err := tools.Call(ctx, ToolDependents, json.RawMessage(`{}`)); err == nil {
		t.Error("expected error for empty dependents_of files")
	}
	// Unknown tool name rejected.
	if _, err := tools.Call(ctx, "unknown_tool", json.RawMessage(`{}`)); err == nil {
		t.Error("expected error for unknown tool")
	}
}

func TestHelpersAndTextOverflowFormatting(t *testing.T) {
	if clampLimit(0) != DefaultLimit || clampLimit(-5) != DefaultLimit || clampLimit(MaxLimit+1) != MaxLimit || clampLimit(42) != 42 {
		t.Errorf("clampLimit mismatch")
	}
	if failClosedLimit(10) != FailClosedLimit || failClosedLimit(FailClosedLimit+5) != FailClosedLimit+5 {
		t.Errorf("failClosedLimit mismatch")
	}
	if got := nonNil(nil); got == nil || len(got) != 0 {
		t.Errorf("nonNil(nil) = %#v", got)
	}

	// Exercise textLines overflow branches across AffectedOutput, DependentsOutput, ExplainOutput, TestCommandsOutput.
	n := textLines + 3
	tests := make([]bgraph.SelectedTest, n)
	widenings := make([]bgraph.Widening, n)
	narrowed := make([]bgraph.NarrowedTest, n)
	deps := make([]bgraph.Dependent, n)
	unres := make([]bgraph.UnresolvedImport, n)
	for i := 0; i < n; i++ {
		tests[i] = bgraph.SelectedTest{Unit: fmt.Sprintf("t%d.test.ts", i), Runner: "vitest"}
		widenings[i] = bgraph.Widening{Tier: bgraph.TierModule, Reason: "manifest_changed", Path: fmt.Sprintf("p%d/package.json", i), Scope: fmt.Sprintf("p%d", i), Detail: "changed"}
		narrowed[i] = bgraph.NarrowedTest{Unit: fmt.Sprintf("n%d.test.ts", i)}
		deps[i] = bgraph.Dependent{File: fmt.Sprintf("src/f%d.ts", i), Test: i == 0}
		unres[i] = bgraph.UnresolvedImport{File: fmt.Sprintf("src/u%d.ts", i), Line: i + 1, Spec: "x", Class: "dynamic", ScopeTier: bgraph.TierModule, ScopeDir: "."}
	}

	ao := AffectedOutput{
		Scope: bgraph.TierFull, Base: "abc", Tests: tests, TestsTotal: n,
		Widening: widenings, WideningTotal: n, Warnings: widenings[:1], WarningsTotal: 1,
		Narrowed: narrowed, NarrowedTotal: n, Notes: []string{"note1"}, Truncated: true, Limit: 10,
	}
	at := ao.Text()
	for _, want := range []string{"SCOPE: FULL", "base: abc", "note: note1", "... 3 more in the structured result (tests_total=", "narrowed by dynamic records:", "... 3 more in the structured result (narrowed_total=", "... 3 more in the structured result (total=", "TRUNCATED:"} {
		if !strings.Contains(at, want) {
			t.Errorf("AffectedOutput.Text() missing %q", want)
		}
	}

	do := DependentsOutput{
		Files: []string{"src/a.ts"}, Missing: []string{"src/z.ts"},
		Dependents: deps, DependentsTotal: n, Unresolved: unres, UnresolvedTotal: n,
		Truncated: true, Limit: 5,
	}
	dt := do.Text()
	for _, want := range []string{"[test] src/f0.ts", "[file] src/f1.ts", "... 3 more in the structured result (unresolved_total=", "... 3 more in the structured result (dependents_total=", "TRUNCATED:"} {
		if !strings.Contains(dt, want) {
			t.Errorf("DependentsOutput.Text() missing %q", want)
		}
	}

	eo := ExplainOutput{
		Scope: bgraph.TierGraph, Notes: []string{"n"}, Lines: []string{"line1"},
		Widening: widenings[:1], WideningTotal: 1, Narrowed: narrowed[:1], NarrowedTotal: 1,
		Truncated: true, Limit: 5,
	}
	if et := eo.Text(); !strings.Contains(et, "note: n") || !strings.Contains(et, "line1") || !strings.Contains(et, "TRUNCATED at limit=5") {
		t.Errorf("ExplainOutput.Text() = %q", et)
	}

	co := TestCommandsOutput{
		Scope: bgraph.TierFull, Base: "abc", ChangedTotal: 1, TestsTotal: 1,
		Notes: []string{"fallback"}, Commands: []CommandLine{{Command: bgraph.Command{Note: "extra note"}, Shell: "go test ./..."}},
		Widening: widenings[:1], WideningTotal: 1, Truncated: true, Limit: 5,
	}
	ct := co.Text()
	for _, want := range []string{"SCOPE: FULL", "base: abc", "note: fallback", "# extra note", "go test ./...", "The commands are complete."} {
		if !strings.Contains(ct, want) {
			t.Errorf("TestCommandsOutput.Text() missing %q", want)
		}
	}
}
