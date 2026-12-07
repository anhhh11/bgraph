package bgraph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/qxbao/bgraph/internal/dynamic/dotnetdyn"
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
	_, unresNow, err := ix.UnresolvedAt(ctx, "")
	if err != nil || len(unresNow) != 1 {
		t.Errorf("UnresolvedAt('') = %v, %v", unresNow, err)
	}
	_, unresC1, err := ix.UnresolvedAt(ctx, c1)
	if err != nil || len(unresC1) != 0 {
		t.Errorf("UnresolvedAt(c1) = %v, %v", unresC1, err)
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

func doctorDynamicOf(t *testing.T, rep DoctorReport, eco string) DoctorDynamic {
	t.Helper()
	for _, d := range rep.Dynamic {
		if d.Eco == eco {
			return d
		}
	}
	t.Fatalf("no dynamic row for %s in %+v", eco, rep.Dynamic)
	return DoctorDynamic{}
}

// The dynamic rows count the working tree's units, like the ecosystems section; the HEAD count is reported apart.
func TestDoctorDynamicUnitsAreWorkingTree(t *testing.T) {
	src := testRepo(t, map[string]string{
		"go.mod":      "module ex\n\ngo 1.22\n",
		"a/a_test.go": "package a\n\nimport \"testing\"\n\nfunc TestA(t *testing.T) {}\n",
	})
	if err := writeRepoFile(src, "b/b_test.go", "package b\n\nimport \"testing\"\n\nfunc TestB(t *testing.T) {}\n"); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ix, err := Open(ctx, src, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	rep, err := ix.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := doctorDynamicOf(t, rep, "go")
	if d.TestUnits != 2 || d.HeadTestUnits != 1 {
		t.Errorf("go dynamic row: test_units=%d head_test_units=%d, want 2 and 1", d.TestUnits, d.HeadTestUnits)
	}
}

// fakeJDK makes a directory with bin/java (and no javac/jar): a JRE as far as doctor's probe can tell.
func fakeJDK(t *testing.T) (home, javaBin string) {
	t.Helper()
	home = t.TempDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	javaBin = filepath.Join(home, "bin", "java"+ext)
	if err := os.MkdirAll(filepath.Dir(javaBin), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(javaBin, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return home, javaBin
}

// An ecosystem enabled in [dynamic_layer] whose toolchain is found but cannot record is a warning; the JVM probe names the
// java binary and where its home came from (JAVA_HOME or java on PATH).
func TestDoctorJVMRecordUnavailableAndHomeSource(t *testing.T) {
	src := testRepo(t, map[string]string{
		"bgraph.toml": "[dynamic_layer]\necosystems = [\"jvm\"]\n",
		"README.md":   "x\n",
	})
	ctx := context.Background()
	home, javaBin := fakeJDK(t)

	t.Setenv("JAVA_HOME", home)
	ix, err := Open(ctx, src, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	rep, err := ix.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d := doctorDynamicOf(t, rep, "jvm")
	if !d.Enabled || !d.ProbeOK || d.RecordReady || d.RecordIssue == "" {
		t.Fatalf("jvm row = %+v", d)
	}
	if d.Executable != javaBin || d.ProbeDetail != "JAVA_HOME="+home {
		t.Errorf("jvm executable=%q detail=%q, want %q and JAVA_HOME=%s", d.Executable, d.ProbeDetail, javaBin, home)
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "jvm is enabled in bgraph.toml, but `bgraph record` cannot run") {
		t.Errorf("no record-unavailable warning in %v", rep.Warnings)
	}

	t.Setenv("JAVA_HOME", "")
	t.Setenv("PATH", filepath.Dir(javaBin)+string(os.PathListSeparator)+os.Getenv("PATH"))
	rep, err = ix.Doctor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	d = doctorDynamicOf(t, rep, "jvm")
	if !strings.HasPrefix(d.ProbeDetail, "java on PATH → ") || strings.Contains(d.ProbeDetail, "JAVA_HOME") {
		t.Errorf("jvm detail without JAVA_HOME = %q", d.ProbeDetail)
	}
	if filepath.Base(d.Executable) != filepath.Base(javaBin) {
		t.Errorf("jvm executable without JAVA_HOME = %q, want the java binary", d.Executable)
	}
}

// An ecosystem with no records, no test units and not enabled has nothing to report: its toolchain is not probed.
func TestDynamicStatusSkipsEnvWhenNothingToReport(t *testing.T) {
	src := testRepo(t, map[string]string{
		"pyproject.toml":   "[tool.pytest.ini_options]\n",
		"tests/test_ok.py": "def test_ok(): pass\n",
	})
	ctx := context.Background()
	ix, err := Open(ctx, src, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	st, err := ix.DynamicStatusOf(ctx, "dotnet")
	if err != nil {
		t.Fatal(err)
	}
	if st.Env != "" || st.EnvError != "" || st.TestUnits != 0 || st.Enabled {
		t.Errorf("dotnet status in a Python repo = %+v, want no environment computed", st)
	}
}

// Doctor hands its .NET SDK probe to the status query, which fingerprints with it instead of running dotnet again.
func TestDynamicStatusReusesDotnetProbe(t *testing.T) {
	src := testRepo(t, map[string]string{
		"bgraph.toml": "[dynamic_layer]\necosystems = [\"dotnet\"]\n",
		"README.md":   "x\n",
	})
	ctx := context.Background()
	ix, err := Open(ctx, src, Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer ix.Close()
	sdk := []string{"--version 0.0.0-test"} // no real SDK reports this: the env matches only if the hint was used
	st, err := ix.dynamicStatusOf(ctx, "dotnet", statusHint{dotnetSDK: sdk})
	if err != nil {
		t.Fatal(err)
	}
	head, err := ix.repo.RevParse(ctx, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	ht, err := ix.memo.commitTree(ctx, ix.repo, head)
	if err != nil {
		t.Fatal(err)
	}
	if st.EnvError != "" || st.Env != dotnetdyn.Fingerprint(sdk, nil, ht) {
		t.Errorf("status = env %q, env_error %q; want the fingerprint of the hinted SDK", st.Env, st.EnvError)
	}
}
