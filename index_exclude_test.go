package bgraph

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

func TestSelectIndexExcludePathspecsAndRuleSafety(t *testing.T) {
	root := testRepo(t, map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.25\n",
		"bgraph.toml": `[index]
exclude = ["vendor_blob/**"]
reason = "huge untracked vendor tree"
`,
		"pkg/a.go":      "package pkg\nfunc A() int { return 1 }\n",
		"pkg/a_test.go": "package pkg\nimport \"testing\"\nfunc TestA(t *testing.T) { if A() != 1 { t.Fatal() } }\n",
	})
	// Drop untracked files inside [index] exclude dir: git status skips them via :(exclude,glob)vendor_blob/**.
	if err := os.MkdirAll(filepath.Join(root, "vendor_blob", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vendor_blob", "deep", "huge.dat"), []byte("payload\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ix, err := Open(ctx, root, Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	sel, err := ix.Select(ctx, Change{Base: "HEAD", Worktree: true})
	if err != nil {
		t.Fatal(err)
	}
	if sel.Scope != model.TierNone || len(sel.Tests) != 0 {
		t.Fatalf("untracked excluded files should select nothing: scope=%s tests=%+v changed=%v", sel.Scope, sel.Tests, sel.Changed)
	}

	// Now add an overlapping [[rule]] targeting vendor_blob/trigger.txt: diskIndexExcludes must fail closed
	// (not pass vendor_blob/** to git status) so the [[rule]] still fires on an untracked vendor_blob/trigger.txt!
	rulesWithOverlap := `[index]
exclude = ["vendor_blob/**"]
reason = "huge untracked vendor tree"

[[rule]]
paths = ["vendor_blob/trigger.txt"]
affects = ["pkg"]
reason = "trigger pkg tests"
`
	if err := os.WriteFile(filepath.Join(root, "bgraph.toml"), []byte(rulesWithOverlap), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "vendor_blob", "trigger.txt"), []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Commit bgraph.toml first so bgraph.toml itself doesn't widen to full.
	gitRun(t, root, "add", "bgraph.toml")
	gitRun(t, root, "commit", "-q", "-m", "add overlapping rule")

	sel2, err := ix.Select(ctx, Change{Base: "HEAD", Worktree: true})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(selectedUnits(sel2), []string{"go:pkg"}) {
		t.Fatalf("overlapping [[rule]] on untracked excluded path must still fire: got %v (scope=%s widening=%+v)", selectedUnits(sel2), sel2.Scope, sel2.Widening)
	}
}
