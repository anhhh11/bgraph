package bgraph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestIndexDoctorShallowAndAnalyzeRev(t *testing.T) {
	src := testRepo(t, map[string]string{
		"package.json":  `{"name":"p","devDependencies":{"vitest":"^1.0.0"}}`,
		"src/a.ts":      "export const a = 1\n",
		"src/a.test.ts": "import { a } from './a'\nconsole.log(a)\n",
	})
	runGit := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "core.autocrlf=false"}, args...)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	c1 := runGit(src, "rev-parse", "HEAD")

	// Second commit adds an unresolved dynamic import so AnalyzeRev(c1) and Analyze() differ.
	if err := writeRepoFile(src, "src/dyn.ts", "export const f = (x: string) => import(x)\n"); err != nil {
		t.Fatal(err)
	}
	runGit(src, "add", "-A")
	runGit(src, "commit", "-q", "-m", "second")

	stateDir := t.TempDir()
	ctx := context.Background()
	ix, err := Open(ctx, src, Options{StateDir: stateDir})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()

	if ix.StateDir() != stateDir {
		t.Errorf("StateDir = %q, want %q", ix.StateDir(), stateDir)
	}
	st1, err := ix.AnalyzeRev(ctx, c1)
	if err != nil {
		t.Fatal(err)
	}
	if st1.Rev != c1 || st1.Files != 3 || st1.Units != 1 || len(st1.Unresolved) != 0 {
		t.Errorf("AnalyzeRev(c1) = %+v", st1)
	}
	revNow, unresNow, err := ix.UnresolvedAt(ctx, "")
	if err != nil || revNow != "" || len(unresNow) != 1 {
		t.Errorf("UnresolvedAt('') = %q, %v, %v", revNow, unresNow, err)
	}
	revC1, unresC1, err := ix.UnresolvedAt(ctx, c1)
	if err != nil || revC1 != c1 || len(unresC1) != 0 {
		t.Errorf("UnresolvedAt(c1) = %q, %v, %v", revC1, unresC1, err)
	}

	// Shallow clone check in Index.Doctor.
	shallowDir := filepath.Join(t.TempDir(), "shallow")
	cmd := exec.Command("git", "clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(src), shallowDir)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("shallow clone: %v\n%s", err, out)
	}
	six, err := Open(ctx, shallowDir, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer six.Close()

	rep, err := six.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK || !rep.Git.Shallow {
		t.Errorf("shallow DoctorReport = %+v", rep.Git)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "shallow clone") {
		t.Errorf("expected shallow clone warning, got %v", rep.Warnings)
	}
}

func writeRepoFile(root, rel, content string) error {
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, []byte(content), 0o644)
}
