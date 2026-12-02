package bgraph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/model"
)

const localRulesTOML = "[index]\nexclude = [\"upstream/**\"]\nreason = \"vendored upstream\"\n"

func gitIn(t *testing.T, root string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.autocrlf=false"}, args...)...)
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeIn(t *testing.T, root, rel, content string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantLocalRulesApplied(t *testing.T, sel Selection) {
	t.Helper()
	if ids := unitIDs(sel); !slices.Equal(ids, []string{"go:app/svc"}) || sel.Scope != model.TierGraph {
		t.Fatalf("bgraph.toml not applied: want [go:app/svc] at graph, got %v %s (%+v)", ids, sel.Scope, sel.Widening)
	}
	if slices.Contains(sel.Changed, "bgraph.toml") {
		t.Fatalf("a local bgraph.toml is not a change: %v", sel.Changed)
	}
}

// A bgraph.toml the repository does not share (git-ignored, or untracked) configures the selection from disk and is not a change.
func TestLocalRulesFile(t *testing.T) {
	svc := map[string]string{"app/svc/svc.go": "package svc\n\nfunc F() int { return 2 }\n"}

	t.Run("ignored", func(t *testing.T) {
		root := excludeRepo(t, "")
		writeIn(t, root, ".git/info/exclude", "/bgraph.toml\n")
		writeIn(t, root, "bgraph.toml", localRulesTOML)
		wantLocalRulesApplied(t, selectWorktree(t, root, svc))
	})

	t.Run("untracked", func(t *testing.T) {
		root := excludeRepo(t, "")
		writeIn(t, root, "bgraph.toml", localRulesTOML)
		wantLocalRulesApplied(t, selectWorktree(t, root, svc))
	})

	// Head naming a commit that has no bgraph.toml: the file on disk applies.
	t.Run("commit head", func(t *testing.T) {
		root := excludeRepo(t, "")
		writeIn(t, root, ".git/info/exclude", "/bgraph.toml\n")
		writeIn(t, root, "bgraph.toml", localRulesTOML)
		for rel, c := range svc {
			writeIn(t, root, rel, c)
		}
		gitIn(t, root, "commit", "-qam", "svc")
		ix, err := Open(context.Background(), root, Options{MemoryOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		defer ix.Close()
		sel, err := ix.Select(context.Background(), Change{Base: "HEAD~1", Head: "HEAD"})
		if err != nil {
			t.Fatal(err)
		}
		wantLocalRulesApplied(t, sel)
	})

	// Staged for a commit, bgraph.toml is a change of the repository like any other.
	t.Run("staged stays a change", func(t *testing.T) {
		root := excludeRepo(t, "")
		writeIn(t, root, "bgraph.toml", localRulesTOML)
		gitIn(t, root, "add", "bgraph.toml")
		if sel := selectWorktree(t, root, svc); !slices.Contains(sel.Changed, "bgraph.toml") {
			t.Fatalf("staged bgraph.toml must stay in the change set: %v", sel.Changed)
		}
	})

	// Record does not count an untracked bgraph.toml as a difference from HEAD.
	t.Run("record not dirty", func(t *testing.T) {
		root := excludeRepo(t, "")
		writeIn(t, root, "bgraph.toml", localRulesTOML)
		ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		defer ix.Close()
		if _, err := ix.Record(context.Background(), RecordOptions{Eco: "ruby"}); err != nil && strings.Contains(err.Error(), "differs from HEAD") {
			t.Fatalf("an untracked bgraph.toml must not make the working tree dirty: %v", err)
		}
	})
}

// DynamicStatus.Enabled follows [dynamic_layer] ecosystems of the configuration in effect, a git-ignored bgraph.toml included.
func TestDynamicStatusEnabled(t *testing.T) {
	for _, c := range []struct {
		toml string
		want bool
	}{{"[dynamic_layer]\necosystems = [\"go\"]\n", true}, {"[dynamic_layer]\necosystems = [\"python\"]\n", false}, {"", false}} {
		root := excludeRepo(t, "")
		if c.toml != "" {
			writeIn(t, root, ".git/info/exclude", "/bgraph.toml\n")
			writeIn(t, root, "bgraph.toml", c.toml)
		}
		ix, err := Open(context.Background(), root, Options{MemoryOnly: true, StateDir: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		st, err := ix.DynamicStatusOf(context.Background(), "go")
		ix.Close()
		if err != nil {
			t.Fatal(err)
		}
		if st.Enabled != c.want || st.TestUnits == 0 || st.Records != 0 {
			t.Errorf("%q: enabled=%v test units=%d records=%d, want enabled=%v", c.toml, st.Enabled, st.TestUnits, st.Records, c.want)
		}
	}
}
