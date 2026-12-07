package selector_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/cpp"
	"github.com/qxbao/bgraph/internal/eco/dart"
	"github.com/qxbao/bgraph/internal/eco/dotnet"
	"github.com/qxbao/bgraph/internal/eco/golang"
	"github.com/qxbao/bgraph/internal/eco/jvm"
	"github.com/qxbao/bgraph/internal/eco/node"
	"github.com/qxbao/bgraph/internal/eco/php"
	"github.com/qxbao/bgraph/internal/eco/python"
	"github.com/qxbao/bgraph/internal/eco/ruby"
	"github.com/qxbao/bgraph/internal/eco/rust"
	"github.com/qxbao/bgraph/internal/eco/swift"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/scancache"
	"github.com/qxbao/bgraph/internal/selector"
	"github.com/qxbao/bgraph/internal/tree"
)

// TestWidenedTag checks the precise/widened classification of docs/dynamic-layer.md §1 and the classification details of Run.
func TestWidenedTag(t *testing.T) {
	base := map[string]string{
		"pyproject.toml":          "[project]\nname = \"x\"\nversion = \"1\"\n",
		"pkg/__init__.py":         "",
		"pkg/loader.py":           "import importlib\ndef load(n):\n    return importlib.import_module(n)\n",
		"pkg/a.py":                "X = 1\n",
		"tests/test_loader.py":    "from pkg.loader import load\n",
		"tests/test_a.py":         "import pkg.a\n",
		"tests/test_failed.py":    "import json\n",
		"tests/test_loader2.py":   "import pkg.loader\n",
		"tests/test_unrelated.py": "import json\n",
	}
	head := map[string]string{}
	for k, v := range base {
		head[k] = v
	}
	head["pkg/a.py"] = "X = 2\n"
	res := selector.Run(context.Background(), selector.Input{
		Base: "b", Head: "h", BaseTree: tree.NewMapTree(base), HeadTree: tree.NewMapTree(head),
		Changed:          []selector.Changed{{Path: "pkg/a.py", Status: 'M', OldMode: "100644", NewMode: "100644"}},
		Ecos:             []eco.Ecosystem{python.New(nil)},
		Scanner:          scancache.New(),
		PreviouslyFailed: []string{"tests/test_failed.py"},
	})
	want := map[string]bool{ // unit → widened
		"tests/test_a.py":       false,
		"tests/test_failed.py":  false,
		"tests/test_loader.py":  true,
		"tests/test_loader2.py": true,
	}
	got := map[string]bool{}
	for _, st := range res.Selection.Tests {
		got[st.Unit] = st.Widened
	}
	if len(got) != len(want) {
		t.Fatalf("selected %v, want %v", got, want)
	}
	for u, w := range want {
		if g, ok := got[u]; !ok || g != w {
			t.Errorf("%s: widened=%v (selected %v), want %v", u, g, ok, w)
		}
		if res.UnitEco[u] != python.Name {
			t.Errorf("%s: eco %q", u, res.UnitEco[u])
		}
	}
	if len(res.Changes) != 1 {
		t.Fatalf("changes: %+v", res.Changes)
	}
	c := res.Changes[0]
	if c.Path != "pkg/a.py" || c.Roles[python.Name] != [2]model.Role{model.RoleSource, model.RoleSource} || c.Global || c.Rule || len(c.Claimed) > 0 || !c.Dependents {
		t.Errorf("change info: %+v", c)
	}
	if res.Graph == nil || len(res.ChangedSeeds) != 1 || res.ChangedSeeds[0] != "pkg/a.py" {
		t.Errorf("graph %v, changed seeds %v", res.Graph != nil, res.ChangedSeeds)
	}
}

// ChangedSeeds holds the paths the precise walk starts from, including the paths that read a changed file through a link.
func TestChangedSeedsAliases(t *testing.T) {
	files := map[string]string{
		"pyproject.toml":      "[project]\nname = \"x\"\nversion = \"1\"\n",
		"pkg/__init__.py":     "",
		"pkg/a.py":            "X = 1\n",
		"tests/test_alias.py": "import alias.a\n",
	}
	links := map[string]string{"alias": "pkg"}
	head := map[string]string{}
	for k, v := range files {
		head[k] = v
	}
	head["pkg/a.py"] = "X = 2\n"
	res := selector.Run(context.Background(), selector.Input{
		Base: "b", Head: "h", BaseTree: tree.NewMapTreeLinks(files, links), HeadTree: tree.NewMapTreeLinks(head, links),
		Changed: []selector.Changed{{Path: "pkg/a.py", Status: 'M', OldMode: "100644", NewMode: "100644"}},
		Ecos:    []eco.Ecosystem{python.New(nil)},
		Scanner: scancache.New(),
	})
	seeds := map[string]bool{}
	for _, s := range res.ChangedSeeds {
		seeds[s] = true
	}
	if !seeds["pkg/a.py"] || !seeds["alias/a.py"] {
		t.Errorf("changed seeds %v (tests %+v)", res.ChangedSeeds, res.Selection.Tests)
	}
}

func TestParallelAnalyzeDeterminism(t *testing.T) {
	base := map[string]string{
		"web/package.json":        `{"name":"web","devDependencies":{"vitest":"1.0.0"}}`,
		"web/src/util.ts":         `export const x = 1`,
		"web/src/util.test.ts":    `import { x } from "./util"; export const t = x`,
		"py/pyproject.toml":       "[project]\nname = \"py\"\nversion = \"1\"\n",
		"py/pkg/__init__.py":      "",
		"py/pkg/loader.py":        "import importlib\ndef load(n): return importlib.import_module(n)\n",
		"py/pkg/a.py":             "X = 1\n",
		"py/tests/test_a.py":      "import pkg.a\n",
		"py/tests/test_loader.py": "from pkg.loader import load\n",
		"srv/go.mod":              "module example.com/srv\ngo 1.25\n",
		"srv/lib/lib.go":          "package lib\nfunc V() int { return 1 }\n",
		"srv/lib/lib_test.go":     "package lib\nimport \"testing\"\nfunc TestV(t *testing.T) { _ = V() }\n",
	}
	head := map[string]string{}
	for k, v := range base {
		head[k] = v
	}
	head["web/src/util.ts"] = `export const x = 2`
	head["py/pkg/a.py"] = "X = 2\n"
	head["srv/lib/lib.go"] = "package lib\nfunc V() int { return 2 }\n"

	changed := []selector.Changed{
		{Path: "web/src/util.ts", Status: 'M', OldMode: "100644", NewMode: "100644"},
		{Path: "py/pkg/a.py", Status: 'M', OldMode: "100644", NewMode: "100644"},
		{Path: "srv/lib/lib.go", Status: 'M', OldMode: "100644", NewMode: "100644"},
	}
	allEcos := func() []eco.Ecosystem {
		return []eco.Ecosystem{
			node.New(nil), rust.New(nil), python.New(nil), dotnet.New(nil),
			jvm.New(nil), golang.New(nil), php.New(nil), ruby.New(nil),
			swift.New(), cpp.New(), dart.New(nil),
		}
	}
	bt := tree.NewMapTree(base)
	ht := tree.NewMapTree(head)
	first := selector.Run(context.Background(), selector.Input{
		Base: "b", Head: "h", BaseTree: bt, HeadTree: ht,
		Changed: changed, Ecos: allEcos(), Scanner: scancache.New(),
	})
	if len(first.Selection.Tests) != 4 {
		t.Fatalf("got %d tests (%+v), want 4", len(first.Selection.Tests), first.Selection.Tests)
	}
	for i := range 10 {
		got := selector.Run(context.Background(), selector.Input{
			Base: "b", Head: "h", BaseTree: bt, HeadTree: ht,
			Changed: changed, Ecos: allEcos(), Scanner: scancache.New(),
		})
		if !reflect.DeepEqual(got.Selection, first.Selection) {
			t.Fatalf("run %d selection differed:\ngot:  %+v\nwant: %+v", i, got.Selection, first.Selection)
		}
	}
}

type errEco struct {
	name  string
	err   error
	wait  bool          // block until the context is cancelled
	delay time.Duration // sleep before returning
	panic string        // panic with this value
}

func (e errEco) Name() string    { return e.name }
func (e errEco) Version() string { return "1" }
func (e errEco) Analyze(ctx context.Context, _ tree.Tree, _ eco.Scanner) (*eco.Analysis, error) {
	if e.wait {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if e.delay > 0 {
		time.Sleep(e.delay)
	}
	if e.panic != "" {
		panic(e.panic)
	}
	return &eco.Analysis{Roles: map[string]model.Role{}}, e.err
}
func (e errEco) ClassifyChange(string, tree.Tree, tree.Tree, *eco.Analysis) ([]model.Widening, bool) {
	return nil, false
}

func runErrEcos(t *testing.T, ecos ...eco.Ecosystem) model.Selection {
	t.Helper()
	tr := tree.NewMapTree(map[string]string{"a.txt": "1"})
	res := selector.Run(context.Background(), selector.Input{
		Base: "b", Head: "h", BaseTree: tr, HeadTree: tr,
		Changed: []selector.Changed{{Path: "a.txt", Status: 'M', OldMode: "100644", NewMode: "100644"}},
		Ecos:    ecos,
		Scanner: scancache.New(),
	})
	if res.Selection.Scope != model.TierFull || len(res.Selection.Widening) == 0 {
		t.Fatalf("expected TierFull error widening, got %+v", res.Selection)
	}
	return res.Selection
}

// TestParallelAnalyzeErrorPrecedence: a failing analyzer cancels the jobs after it, whatever the worker count (a slow
// analyzer that only returns once cancelled must not hang the selection even with one or two workers).
func TestParallelAnalyzeErrorPrecedence(t *testing.T) {
	for _, workers := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			defer selector.SetAnalyzeWorkers(workers)()
			sel := runErrEcos(t,
				errEco{name: "boom", err: errors.New("broken analyzer")},
				errEco{name: "slow", wait: true},
			)
			if got := sel.Widening[0].Detail; got != "boom (base): broken analyzer" {
				t.Fatalf("detail = %q, want the first failing job", got)
			}
		})
	}
}

// TestParallelAnalyzeFirstFailureInOrder: when several analyzers fail, the reported error is the first in sequential
// order (ecosystem order, base before head), even when a later one fails first.
func TestParallelAnalyzeFirstFailureInOrder(t *testing.T) {
	for _, workers := range []int{1, 2, 4} {
		t.Run(fmt.Sprintf("workers=%d", workers), func(t *testing.T) {
			defer selector.SetAnalyzeWorkers(workers)()
			for range 5 {
				sel := runErrEcos(t,
					errEco{name: "late", err: errors.New("late failure"), delay: 20 * time.Millisecond},
					errEco{name: "early", err: errors.New("early failure")},
				)
				if got := sel.Widening[0].Detail; got != "late (base): late failure" {
					t.Fatalf("detail = %q, want the failure of the first ecosystem", got)
				}
			}
		})
	}
}

// TestParallelAnalyzePanicIsAnError: a panicking analyzer is that job's error (full scope), not a crash of the process.
func TestParallelAnalyzePanicIsAnError(t *testing.T) {
	sel := runErrEcos(t,
		errEco{name: "ok"},
		errEco{name: "crash", panic: "nil map write"},
	)
	got := sel.Widening[0].Detail
	if !strings.HasPrefix(got, "crash (base): panic: nil map write") || !strings.Contains(got, "goroutine") {
		t.Fatalf("detail = %q, want the panic with its stack", got)
	}
}
