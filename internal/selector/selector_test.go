package selector_test

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/eco"
	"github.com/qxbao/bgraph/internal/eco/python"
	"github.com/qxbao/bgraph/internal/model"
	"github.com/qxbao/bgraph/internal/rules"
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

type stubEco struct {
	name string
	a    *eco.Analysis
}

func (e stubEco) Name() string    { return e.name }
func (e stubEco) Version() string { return "1" }
func (e stubEco) Analyze(context.Context, tree.Tree, eco.Scanner) (*eco.Analysis, error) {
	return e.a, nil
}
func (e stubEco) ClassifyChange(string, tree.Tree, tree.Tree, *eco.Analysis) ([]model.Widening, bool) {
	return nil, false
}

func TestOrphanConfigUnresolvedFallback(t *testing.T) {
	base := tree.NewMapTree(map[string]string{
		"app/broken.cfg":   "bad",
		"app/dead.src":     "dyn",
		"app/consumer.src": "uses a",
		"app/src/a.txt":    "1",
		"app/a.test":       "test a",
		"app/b.test":       "test b",
		"other/o.test":     "test o",
	})
	head := tree.NewMapTree(map[string]string{
		"app/broken.cfg":   "bad",
		"app/dead.src":     "dyn",
		"app/consumer.src": "uses a",
		"app/src/a.txt":    "2",
		"app/a.test":       "test a",
		"app/b.test":       "test b",
		"other/o.test":     "test o",
	})
	// consumer.src depends on a.txt so a.txt is referenced and does not trigger unreferenced_file widening.
	refEdge := model.Edge{From: "app/consumer.src", To: "app/src/a.txt", Kind: model.EdgeImport, Spec: "a"}
	runStub := func(a *eco.Analysis) selector.Result {
		res := selector.Run(context.Background(), selector.Input{
			Base: "b", Head: "h", BaseTree: base, HeadTree: head,
			Changed: []selector.Changed{{Path: "app/src/a.txt", Status: 'M', OldMode: "100644", NewMode: "100644"}},
			Ecos:    []eco.Ecosystem{stubEco{name: "stub", a: a}},
			Scanner: scancache.New(),
		})
		for _, w := range res.Selection.Widening {
			if w.Reason == model.ReasonUnreferenced {
				t.Fatalf("unexpected unreferenced_file widening: %+v", w)
			}
		}
		return res
	}
	baseUnits := []model.TestUnit{
		{Eco: "stub", ID: "app/a.test", Project: "app", Files: []string{"app/a.test"}},
		{Eco: "stub", ID: "app/b.test", Project: "app", Files: []string{"app/b.test"}},
		{Eco: "stub", ID: "other/o.test", Project: "other", Files: []string{"other/o.test"}},
	}
	baseProjects := []eco.Project{{Eco: "stub", Dir: "app"}, {Eco: "stub", Dir: "other"}}

	t.Run("orphan RoleConfig widens scope", func(t *testing.T) {
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    baseUnits,
			Edges:    []model.Edge{refEdge},
			Roles: map[string]model.Role{
				"app/broken.cfg":   model.RoleConfig,
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Unresolved: []model.Unresolved{{
				File: "app/broken.cfg", Spec: "broken.cfg", Class: model.UnresolvedUnknown,
				ScopeTier: model.TierModule, ScopeDir: "app", Detail: "config unreadable", WidenOrphan: true, Eco: "stub",
			}},
		})
		if res.Selection.Scope != model.TierModule {
			t.Fatalf("scope = %s, want module", res.Selection.Scope)
		}
		if len(res.Selection.Tests) != 2 || res.Selection.Tests[0].Unit != "app/a.test" || res.Selection.Tests[1].Unit != "app/b.test" {
			t.Fatalf("tests = %+v, want [app/a.test, app/b.test]", res.Selection.Tests)
		}
		for _, st := range res.Selection.Tests {
			if !st.Widened {
				t.Errorf("%s: expected Widened=true", st.Unit)
			}
		}
	})

	t.Run("orphan RoleManifest widens scope", func(t *testing.T) {
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    baseUnits,
			Edges:    []model.Edge{refEdge},
			Roles: map[string]model.Role{
				"app/broken.cfg":   model.RoleManifest,
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Unresolved: []model.Unresolved{{
				File: "app/broken.cfg", Spec: "manifest", Class: model.UnresolvedUnknown,
				ScopeTier: model.TierModule, ScopeDir: "app", Detail: "manifest unreadable", WidenOrphan: true, Eco: "stub",
			}},
		})
		if res.Selection.Scope != model.TierModule || len(res.Selection.Tests) != 2 {
			t.Fatalf("scope = %s, tests = %+v; want module with 2 app tests", res.Selection.Scope, res.Selection.Tests)
		}
	})

	t.Run("orphan untagged virtual or config node widens scope", func(t *testing.T) {
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    baseUnits,
			Edges:    []model.Edge{refEdge},
			Roles: map[string]model.Role{
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Unresolved: []model.Unresolved{{
				File: "<untagged:app>", Spec: "manifest", Class: model.UnresolvedUnknown,
				ScopeTier: model.TierModule, ScopeDir: "app", Detail: "untagged module error", WidenOrphan: true, Eco: "stub",
			}},
		})
		if res.Selection.Scope != model.TierModule {
			t.Fatalf("scope = %s, want module", res.Selection.Scope)
		}
		if len(res.Selection.Tests) != 2 || res.Selection.Tests[0].Unit != "app/a.test" || res.Selection.Tests[1].Unit != "app/b.test" {
			t.Fatalf("tests = %+v, want [app/a.test, app/b.test]", res.Selection.Tests)
		}
		for _, st := range res.Selection.Tests {
			if !st.Widened {
				t.Errorf("%s: expected Widened=true", st.Unit)
			}
		}
	})

	t.Run("unreferenced RoleSource does not widen module", func(t *testing.T) {
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    baseUnits,
			Edges:    []model.Edge{refEdge},
			Roles: map[string]model.Role{
				"app/dead.src":     model.RoleSource,
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Unresolved: []model.Unresolved{{
				File: "app/dead.src", Spec: "dyn", Class: model.UnresolvedDynamic,
				ScopeTier: model.TierModule, ScopeDir: "app", Detail: "dynamic import",
			}},
		})
		if res.Selection.Scope != model.TierNone || len(res.Selection.Tests) != 0 {
			t.Fatalf("scope = %s, tests = %+v; want none with 0 tests", res.Selection.Scope, res.Selection.Tests)
		}
	})

	t.Run("attached RoleConfig uses graph walk without module widening", func(t *testing.T) {
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    baseUnits,
			Roles: map[string]model.Role{
				"app/broken.cfg":   model.RoleConfig,
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Edges: []model.Edge{
				refEdge,
				{From: "app/a.test", To: "app/broken.cfg", Kind: model.EdgeImplicit, Spec: "broken config"},
			},
			Unresolved: []model.Unresolved{{
				File: "app/broken.cfg", Spec: "broken.cfg", Class: model.UnresolvedUnknown,
				ScopeTier: model.TierModule, ScopeDir: "app", Detail: "config unreadable", WidenOrphan: true, Eco: "stub",
			}},
		})
		if res.Selection.Scope != model.TierGraph {
			t.Fatalf("scope = %s, want graph", res.Selection.Scope)
		}
		if len(res.Selection.Tests) != 1 || res.Selection.Tests[0].Unit != "app/a.test" {
			t.Fatalf("tests = %+v, want only [app/a.test]", res.Selection.Tests)
		}
	})

	// A Python noxfile.py/setup.py with a dynamic import (RoleConfig, nothing depends on it, ScopeDir ".") must not widen to
	// the whole repo: only Unresolveds that opt in (WidenOrphan) use the fallback.
	t.Run("orphan config without WidenOrphan does not widen", func(t *testing.T) {
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    baseUnits,
			Edges:    []model.Edge{refEdge},
			Roles: map[string]model.Role{
				"app/broken.cfg":   model.RoleConfig,
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Unresolved: []model.Unresolved{{
				File: "app/broken.cfg", Spec: "importlib", Class: model.UnresolvedDynamic,
				ScopeTier: model.TierModule, ScopeDir: ".", Detail: "dynamic import",
			}},
		})
		if res.Selection.Scope != model.TierNone || len(res.Selection.Tests) != 0 {
			t.Fatalf("scope = %s, tests = %+v; want none with 0 tests", res.Selection.Scope, res.Selection.Tests)
		}
	})

	// The fallback widens to the reporting ecosystem's units only: another ecosystem's unit in the same directory stays out.
	t.Run("orphan fallback is restricted to its ecosystem", func(t *testing.T) {
		units := append(slices.Clone(baseUnits), model.TestUnit{Eco: "py", ID: "app/test_x.py", Project: "app", Files: []string{"app/test_x.py"}})
		res := runStub(&eco.Analysis{
			Projects: baseProjects,
			Tests:    units,
			Edges:    []model.Edge{refEdge},
			Roles: map[string]model.Role{
				"app/broken.cfg":   model.RoleConfig,
				"app/consumer.src": model.RoleSource,
				"app/src/a.txt":    model.RoleSource,
				"app/a.test":       model.RoleTest,
				"app/b.test":       model.RoleTest,
				"other/o.test":     model.RoleTest,
			},
			Unresolved: []model.Unresolved{{
				File: "app/broken.cfg", Spec: "broken.cfg", Class: model.UnresolvedUnknown,
				ScopeTier: model.TierModule, ScopeDir: "app", Detail: "config unreadable", WidenOrphan: true, Eco: "stub",
			}},
		})
		var got []string
		for _, st := range res.Selection.Tests {
			got = append(got, st.Unit)
		}
		if !slices.Equal(got, []string{"app/a.test", "app/b.test"}) {
			t.Fatalf("tests = %v, want [app/a.test app/b.test] (no py unit)", got)
		}
	})
}

func TestNeedsAnalysis(t *testing.T) {
	bt := tree.NewMapTree(map[string]string{"a.go": "package a\n"})
	ch1 := []selector.Changed{{Path: "a.go", Status: 'M'}}
	ch2 := []selector.Changed{{Path: "a.go", Status: 'M'}, {Path: "b.go", Status: 'M'}}
	chDup := []selector.Changed{{Path: "a.go", Status: 'M'}, {Path: "./a.go", Status: 'M'}}

	if selector.NeedsAnalysis(selector.Input{BaseTree: bt}) {
		t.Error("empty changed must not need analysis")
	}
	if selector.NeedsAnalysis(selector.Input{BaseTree: bt, Changed: ch1, RulesErr: errors.New("bad toml")}) {
		t.Error("RulesErr must not need analysis")
	}
	if selector.NeedsAnalysis(selector.Input{Changed: ch1}) {
		t.Error("nil BaseTree must not need analysis")
	}
	if selector.NeedsAnalysis(selector.Input{BaseTree: bt, Changed: ch2, MaxChanged: 1}) {
		t.Error("oversized diff (Input.MaxChanged) must not need analysis")
	}
	rf, err := rules.Parse("bgraph.toml", []byte("[options]\nmax_changed = 1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if selector.NeedsAnalysis(selector.Input{BaseTree: bt, Changed: ch2, Rules: rf}) {
		t.Error("oversized diff (Rules.Options.MaxChanged) must not need analysis")
	}
	if !selector.NeedsAnalysis(selector.Input{BaseTree: bt, Changed: chDup, Rules: rf}) {
		t.Error("deduped single changed path within max_changed should need analysis")
	}
	if !selector.NeedsAnalysis(selector.Input{BaseTree: bt, Changed: ch1}) {
		t.Error("normal change should need analysis")
	}
}
