package bgraph

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestRepoStatusDynamicNotEvaluatedIsExplicit: when the dynamic status of an ecosystem cannot be computed in time, repo_status
// says the records were not evaluated (usable_unknown and a warning) instead of reporting 0 usable records.
func TestRepoStatusDynamicNotEvaluatedIsExplicit(t *testing.T) {
	root := testRepo(t, map[string]string{
		"pyproject.toml":    "[tool.pytest.ini_options]\n",
		"app.py":            "X = 1\n",
		"tests/test_a.py":   "from app import X\n\ndef test_a():\n    assert X == 1\n",
		".gitignore":        "",
		"bgraph.toml":       "[dynamic_layer]\necosystems = [\"python\"]\n",
		"tests/__init__.py": "",
	})
	ctx := context.Background()
	ix, err := Open(ctx, root, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	old := dynamicStatusTimeout
	dynamicStatusTimeout = time.Nanosecond
	defer func() { dynamicStatusTimeout = old }()
	st, err := ix.RepoStatusFor(ctx, "python")
	if err != nil {
		t.Fatalf("RepoStatusFor: %v", err)
	}
	if len(st.Dynamic) != 1 {
		t.Fatalf("dynamic = %+v", st.Dynamic)
	}
	d := st.Dynamic[0]
	if !d.UsableUnknown || !strings.Contains(d.EnvError, "not evaluated") || !strings.Contains(d.EnvError, "timed out") {
		t.Errorf("timed-out dynamic status = %+v, want usable_unknown with an explicit reason", d)
	}
	if !slices.ContainsFunc(st.Warnings, func(w string) bool { return strings.Contains(w, "dynamic python: usable records not evaluated") }) {
		t.Errorf("warnings = %v, want the not-evaluated warning", st.Warnings)
	}
	if st.Stats.Units == 0 {
		t.Errorf("the HEAD analysis must not be cut by the probe deadline: %+v", st.Stats)
	}

	dynamicStatusTimeout = old
	st, err = ix.RepoStatusFor(ctx, "python")
	if err != nil {
		t.Fatal(err)
	}
	if d := st.Dynamic[0]; d.UsableUnknown || strings.Contains(d.EnvError, "not evaluated") {
		t.Errorf("dynamic status with a normal deadline = %+v, want evaluated", d)
	}
}

// TestRepoStatusUnbornOnlyForNewBranch: a HEAD branch with no commit is unborn; a HEAD that cannot be read (here a branch
// pointing to a missing commit) is an error, not "(unborn)".
func TestRepoStatusUnbornOnlyForNewBranch(t *testing.T) {
	ctx := context.Background()
	empty := testRepo(t, map[string]string{"a.txt": "a\n"})
	gitIn(t, empty, "checkout", "-q", "--orphan", "fresh") // HEAD names a branch with no commit
	ix, err := Open(ctx, empty, Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	st, err := ix.RepoStatus(ctx)
	ix.Close()
	if err != nil || !st.Unborn {
		t.Fatalf("new repository: unborn=%v err=%v, want unborn", st.Unborn, err)
	}

	root := testRepo(t, map[string]string{"a.txt": "a\n"})
	if err := os.WriteFile(filepath.Join(root, ".git", "refs", "heads", "main"), []byte("0123456789012345678901234567890123456789\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ix, err = Open(ctx, root, Options{MemoryOnly: true})
	if err != nil {
		t.Skipf("Open refuses the broken repository: %v", err)
	}
	defer ix.Close()
	st, err = ix.RepoStatus(ctx)
	if err == nil || st.Unborn {
		t.Errorf("dangling HEAD: unborn=%v err=%v, want an error", st.Unborn, err)
	}
}
