package bgraph_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qxbao/bgraph"
	"github.com/qxbao/bgraph/internal/model"
)

func initStatusRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	cfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(cfg, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", cfg)
	for _, k := range []string{"AUTHOR", "COMMITTER"} {
		t.Setenv("GIT_"+k+"_NAME", "t")
		t.Setenv("GIT_"+k+"_EMAIL", "t@example.com")
	}
	root := t.TempDir()
	runGit := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "core.autocrlf=false"}, args...)...)
		cmd.Dir = root
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init", "-q", "-b", "main")
	for rel, content := range files {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if len(files) > 0 {
		runGit("add", "-A")
		runGit("commit", "-q", "-m", "init")
	}
	return root
}

func TestUnresolvedAtAndRepoStatus(t *testing.T) {
	root := initStatusRepo(t, map[string]string{
		".gitignore":    "bgraph.toml\n",
		"package.json":  `{"name":"s","devDependencies":{"vitest":"^1.0.0"}}`,
		"src/a.ts":      "export const load = (p: string) => import(p)\n",
		"src/a.test.ts": "import { load } from './a'\nconsole.log(load)\n",
	})
	// Gitignored local bgraph.toml on disk.
	if err := os.WriteFile(filepath.Join(root, "bgraph.toml"), []byte("[[rule]]\npaths = [\"README.md\"]\naffects = \"none\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	ix, err := bgraph.Open(ctx, root, bgraph.Options{MemoryOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	rev, list, err := ix.UnresolvedAt(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if rev != "" || len(list) != 1 || list[0].File != "src/a.ts" {
		t.Fatalf("UnresolvedAt(\"\") = (%q, %+v)", rev, list)
	}
	if s := bgraph.SuggestRule(list[0]); !strings.HasPrefix(s, "[[rule]]\n") {
		t.Errorf("SuggestRule = %q", s)
	}
	if s := bgraph.SuggestRule(bgraph.UnresolvedImport{File: "bgraph.toml", ScopeTier: model.TierNone}); s != "" {
		t.Errorf("SuggestRule(bgraph.toml) = %q, want empty", s)
	}

	headOID, headList, err := ix.UnresolvedAt(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if len(headOID) < 40 || len(headList) != 1 {
		t.Fatalf("UnresolvedAt(HEAD) = (%q, %+v)", headOID, headList)
	}
	if _, _, err := ix.UnresolvedAt(ctx, "no-such-commit"); err == nil {
		t.Error("UnresolvedAt(no-such-commit) should fail")
	}

	st, err := ix.RepoStatus(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !st.MemoryOnly || !st.Config.Present || st.Config.Source != "local" || !st.Config.Valid || st.Config.Rules != 1 {
		t.Fatalf("RepoStatus config = %+v", st)
	}
	if len(st.Dynamic) != 1 || st.Dynamic[0].Eco != "node" || st.Dynamic[0].EnvError != "no state directory" {
		t.Fatalf("RepoStatus MemoryOnly dynamic = %+v", st.Dynamic)
	}
}
