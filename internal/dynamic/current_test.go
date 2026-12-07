package dynamic

import (
	"testing"
	"time"

	"github.com/qxbao/bgraph/internal/tree"
)

func TestCurrent(t *testing.T) {
	tr := tree.NewMapTree(map[string]string{
		"a.py":        "x = 1\n",
		"b.py":        "y = 1\n",
		"test_a.py":   "import a\n",
		"test_b.py":   "import b\n",
		"test_inc.py": "import b\n",
	})
	ka, kb := tr.Key("a.py"), tr.Key("b.py")
	kta, ktb, kti := tr.Key("test_a.py"), tr.Key("test_b.py"), tr.Key("test_inc.py")
	t0 := time.Unix(1000, 0).UTC()
	recs := []Record{
		// Current passing complete record.
		{Eco: "python", Unit: "test_a.py", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"test_a.py": kta, "a.py": ka}},
		// Newer failing record overrides an older passing record for test_b.py -> NOT current.
		{Eco: "python", Unit: "test_b.py", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"test_b.py": ktb, "b.py": kb}},
		{Eco: "python", Unit: "test_b.py", Collector: "python-audit-1", Env: "env1", Pass: false, Complete: true, Recorded: t0.Add(time.Minute),
			Deps: map[string]string{"test_b.py": ktb, "b.py": kb}},
		// Passing incomplete record IS current (re-running identical inputs gives the same verdict).
		{Eco: "python", Unit: "test_inc.py", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: false, Incomplete: "subprocess", Recorded: t0,
			Deps: map[string]string{"test_inc.py": kti, "b.py": kb}},
		// Wrong collector -> NOT current.
		{Eco: "python", Unit: "wrong_col.py", Collector: "python-audit-0", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"a.py": ka}},
		// Wrong env -> NOT current.
		{Eco: "python", Unit: "wrong_env.py", Collector: "python-audit-1", Env: "env2", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"a.py": ka}},
		// Wrong eco -> NOT current.
		{Eco: "node", Unit: "wrong_eco.mjs", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"a.py": ka}},
		// Empty Deps -> NOT current.
		{Eco: "python", Unit: "empty_deps.py", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{}},
		// Missing dependency in tree -> NOT current.
		{Eco: "python", Unit: "missing_dep.py", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"a.py": ka, "deleted.py": "deadbeef"}},
		// Stale dependency key -> NOT current.
		{Eco: "python", Unit: "stale_dep.py", Collector: "python-audit-1", Env: "env1", Pass: true, Complete: true, Recorded: t0,
			Deps: map[string]string{"a.py": "0000000"}},
	}

	got := Current(recs, "python", "env1", "python-audit-1", tr)
	if len(got) != 2 || got["test_a.py"].Unit != "test_a.py" || got["test_inc.py"].Unit != "test_inc.py" {
		t.Fatalf("Current = %v, want {test_a.py, test_inc.py}", got)
	}
	// Editing a.py invalidates test_a.py while test_inc.py stays current.
	tr2 := tree.NewMapTree(map[string]string{
		"a.py":        "x = 2\n",
		"b.py":        "y = 1\n",
		"test_a.py":   "import a\n",
		"test_b.py":   "import b\n",
		"test_inc.py": "import b\n",
	})
	got2 := Current(recs, "python", "env1", "python-audit-1", tr2)
	if len(got2) != 1 || got2["test_inc.py"].Unit != "test_inc.py" {
		t.Fatalf("after a.py edit, Current = %v, want {test_inc.py}", got2)
	}
	if len(Current(recs, "python", "env1", "python-audit-1", nil)) != 0 {
		t.Fatal("nil tree must yield empty Current")
	}
}
