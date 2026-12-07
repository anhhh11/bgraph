package bgraph

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/audit"
	"github.com/qxbao/bgraph/internal/explain"
	"github.com/qxbao/bgraph/internal/model"
)

func TestTASTINGResultCacheHitMissAndFailClosedGuards(t *testing.T) {
	files := map[string]string{
		"go.mod":        "module example.com/demo\n\ngo 1.25\n",
		"lib/lib.go":    "package lib\n\nfunc Value() int { return 1 }\n",
		"a/a_test.go":   "package a\n\nimport (\n\t\"testing\"\n\t\"example.com/demo/lib\"\n)\n\nfunc TestA(t *testing.T) { if lib.Value() == 0 { t.Fatal() } }\n",
		"b/b_test.go":   "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n",
		"emb/data.txt":  "hello\n",
		"emb/e_test.go": "package emb\n\nimport (\n\t_ \"embed\"\n\t\"testing\"\n\t\"example.com/demo/lib\"\n)\n\n//go:embed data.txt\nvar data string\n\nfunc TestEmb(t *testing.T) { _ = data; _ = lib.Value() }\n",
	}
	root := testRepo(t, files)
	state := t.TempDir()
	ctx := context.Background()

	c1 := gitRun(t, root, "rev-parse", "HEAD")

	// Commit c2: modify lib/lib.go -> affects go:a (plain precise closure) and go:emb (has //go:embed EdgePattern!).
	if err := os.WriteFile(filepath.Join(root, "lib", "lib.go"), []byte("package lib\n\nfunc Value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "lib/lib.go")
	gitRun(t, root, "commit", "-m", "v2")
	c2 := gitRun(t, root, "rev-parse", "HEAD")

	ix, err := Open(ctx, root, Options{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	// Without ReusePassed, both go:a and go:emb are selected.
	selBase, err := ix.Select(ctx, Change{Base: c1, Head: c2})
	if err != nil {
		t.Fatal(err)
	}
	if len(selBase.Tests) != 2 {
		t.Fatalf("expected 2 selected units (go:a, go:emb), got %+v", selBase.Tests)
	}

	// Record passing results for BOTH go:a and go:emb at c2.
	// go:emb MUST be refused by TASTING because it has an EdgePattern (//go:embed).
	n, err := ix.RecordPassedResults(ctx, c2, []PassedUnit{
		{Unit: "go:a", DurationMs: 35},
		{Unit: "go:emb", DurationMs: 20},
	})
	if err != nil {
		t.Fatalf("RecordPassedResults: %v", err)
	}
	if n != 1 {
		t.Fatalf("expected exactly 1 unit recorded (go:a only, refusing //go:embed go:emb), got %d", n)
	}

	// With ReusePassed=true on c1..c2: go:a is elided into CachedPassed, while go:emb stays in Tests!
	selCached, err := ix.Select(ctx, Change{Base: c1, Head: c2, ReusePassed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(selCached.Tests) != 1 || selCached.Tests[0].Unit != "go:emb" {
		t.Fatalf("expected only go:emb to remain in Tests, got %+v", selCached.Tests)
	}
	if len(selCached.CachedPassed) != 1 || selCached.CachedPassed[0].Unit != "go:a" {
		t.Fatalf("expected go:a in CachedPassed, got %+v", selCached.CachedPassed)
	}
	// Explain must transparently describe the elided unit.
	expLines := explain.Lines(selCached, "go:a")
	if !strings.Contains(strings.Join(expLines, "\n"), "elided by the result cache") {
		t.Fatalf("expected explain to describe result cache elision, got %v", expLines)
	}

	// Fail-closed: PreviouslyFailed MUST override the result cache and keep go:a!
	selPF, err := ix.Select(ctx, Change{Base: c1, Head: c2, ReusePassed: true, PreviouslyFailed: []string{"go:a"}})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(selPF.Tests, func(s SelectedTest) bool { return s.Unit == "go:a" }) {
		t.Fatalf("PreviouslyFailed unit go:a must never be elided by result cache")
	}
	if len(selPF.CachedPassed) != 0 {
		t.Fatalf("expected 0 cached passed when go:a is PreviouslyFailed, got %+v", selPF.CachedPassed)
	}

	// Stale content miss: mutate lib/lib.go in working tree -> fingerprint changes -> go:a MUST run!
	if err := os.WriteFile(filepath.Join(root, "lib", "lib.go"), []byte("package lib\n\nfunc Value() int { return 3 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	selStale, err := ix.Select(ctx, Change{Base: c1, Worktree: true, ReusePassed: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(selStale.Tests, func(s SelectedTest) bool { return s.Unit == "go:a" }) {
		t.Fatalf("stale closure content must miss cache and run go:a")
	}
	if len(selStale.CachedPassed) != 0 {
		t.Fatalf("expected 0 cached hits on stale content, got %+v", selStale.CachedPassed)
	}

	// Cross-iteration / revert reuse: revert lib/lib.go back to v2 in working tree -> cache HIT again!
	if err := os.WriteFile(filepath.Join(root, "lib", "lib.go"), []byte("package lib\n\nfunc Value() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	selReverted, err := ix.Select(ctx, Change{Base: c1, Worktree: true, ReusePassed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(selReverted.CachedPassed) != 1 || selReverted.CachedPassed[0].Unit != "go:a" {
		t.Fatalf("reverted closure matching recorded fingerprint should hit cache, got %+v", selReverted.CachedPassed)
	}
}

func TestTASTINGRefusesUnresolvedDynamicImports(t *testing.T) {
	files := map[string]string{
		"package.json":  `{"name":"dyn","scripts":{"test":"vitest run"}}`,
		"src/dyn.js":    "export function load(x) { return import(x); }\n",
		"src/a.test.js": "import { load } from './dyn.js';\n",
		"src/pure.js":   "export const x = 1;\n",
		"src/b.test.js": "import { x } from './pure.js';\n",
	}
	root := testRepo(t, files)
	state := t.TempDir()
	ctx := context.Background()
	c1 := gitRun(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "src", "dyn.js"), []byte("export function load(x) { return import(x); }\n// touch\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "src/dyn.js")
	gitRun(t, root, "commit", "-m", "edit dyn")
	c2 := gitRun(t, root, "rev-parse", "HEAD")

	ix, err := Open(ctx, root, Options{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	// Both src/a.test.js (direct dynamic import) and src/b.test.js (same module scope covered by unresolved dynamic import)
	// MUST be refused by TASTING fail-closed unresolved checks!
	n, err := ix.RecordPassedResults(ctx, c2, []PassedUnit{
		{Unit: "src/a.test.js", DurationMs: 10},
		{Unit: "src/b.test.js", DurationMs: 10},
	})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expected 0 units recorded when unresolved dynamic import covers module scope, got %d", n)
	}

	sel, err := ix.Select(ctx, Change{Base: c1, Head: c2, ReusePassed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(sel.CachedPassed) != 0 {
		t.Fatalf("expected 0 cached elisions with unresolved dynamic import, got %+v", sel.CachedPassed)
	}
}

func TestTASTINGRecordAuditResultsAndFlakyPoisoning(t *testing.T) {
	files := map[string]string{
		"go.mod":      "module example.com/aud\n\ngo 1.25\n",
		"a/a.go":      "package a\n\nfunc F() int { return 1 }\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) { _ = F() }\n",
	}
	root := testRepo(t, files)
	state := t.TempDir()
	ctx := context.Background()
	c1 := gitRun(t, root, "rev-parse", "HEAD")

	if err := os.WriteFile(filepath.Join(root, "a", "a.go"), []byte("package a\n\nfunc F() int { return 2 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitRun(t, root, "add", "a/a.go")
	gitRun(t, root, "commit", "-m", "edit a")
	c2 := gitRun(t, root, "rev-parse", "HEAD")

	ix, err := Open(ctx, root, Options{StateDir: state})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	// 1) If ANY failure is unmapped, RecordAuditResults must fail closed and record 0 passing units.
	goJSONWithUnmappedFail := `{"Action":"pass","Package":"example.com/aud/a","Test":"TestA","Elapsed":0.02}
{"Action":"pass","Package":"example.com/aud/a","Elapsed":0.02}
{"Action":"fail","Package":"example.com/unknown/pkg","Test":"TestGhost","Elapsed":0.01}
`
	resUnmapped, err := audit.ParseBytes([]byte(goJSONWithUnmappedFail), audit.FormatGoJSON)
	if err != nil {
		t.Fatal(err)
	}
	n, err := ix.RecordAuditResults(ctx, Change{Base: c1, Head: c2}, []AuditResult{resUnmapped})
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("expected 0 passes recorded when an unmapped failure exists, got %d", n)
	}

	// 2) Clean passing go-json records go:a and ReusePassed elides it (dropping Scope to TierNone!).
	goJSONPass := `{"Action":"pass","Package":"example.com/aud/a","Test":"TestA","Elapsed":0.03}
{"Action":"pass","Package":"example.com/aud/a","Elapsed":0.03}
`
	resPass, err := audit.ParseBytes([]byte(goJSONPass), audit.FormatGoJSON)
	if err != nil {
		t.Fatal(err)
	}
	n, err = ix.RecordAuditResults(ctx, Change{Base: c1, Head: c2}, []AuditResult{resPass})
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("expected 1 unit recorded from clean go-json, got %d", n)
	}
	sel, err := ix.Select(ctx, Change{Base: c1, Head: c2, ReusePassed: true})
	if err != nil {
		t.Fatal(err)
	}
	if sel.Scope != model.TierNone || len(sel.Tests) != 0 || len(sel.CachedPassed) != 1 {
		t.Fatalf("expected Scope=none with 1 elided unit, got scope=%s tests=%d cached=%d", sel.Scope, len(sel.Tests), len(sel.CachedPassed))
	}

	// 3) Later failure on exact same commit/fingerprint poisons the cache entry as flaky!
	goJSONFail := `{"Action":"fail","Package":"example.com/aud/a","Test":"TestA","Elapsed":0.01}
{"Action":"fail","Package":"example.com/aud/a","Elapsed":0.01}
`
	resFail, err := audit.ParseBytes([]byte(goJSONFail), audit.FormatGoJSON)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ix.RecordAuditResults(ctx, Change{Base: c1, Head: c2}, []AuditResult{resFail}); err != nil {
		t.Fatal(err)
	}
	selAfterFlake, err := ix.Select(ctx, Change{Base: c1, Head: c2, ReusePassed: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(selAfterFlake.Tests) != 1 || selAfterFlake.Tests[0].Unit != "go:a" || len(selAfterFlake.CachedPassed) != 0 {
		t.Fatalf("poisoned flaky unit must not be reused, got tests=%+v cached=%+v", selAfterFlake.Tests, selAfterFlake.CachedPassed)
	}
}
