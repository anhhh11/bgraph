package pydyn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand for the interpreter: with BGRAPH_FAKE_ARGV set it writes its arguments there, one per
// line, and exits (TestCollectRunnerArgs).
func TestMain(m *testing.M) {
	if p := os.Getenv("BGRAPH_FAKE_ARGV"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], "\n")), 0o644)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeArgv runs one unit through Collect with the test binary as the interpreter and returns the arguments it received.
func fakeArgv(t *testing.T, u Unit, args []string) []string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "argv")
	opt := RunOptions{Python: exe, Root: t.TempDir(), TmpDir: t.TempDir(), Timeout: time.Minute, Jobs: 1,
		Env: []string{"BGRAPH_FAKE_ARGV=" + out}, Args: args}
	if _, err := Collect(context.Background(), opt, []Unit{u}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(b), "\n")
}

// TestCollectRunnerArgs: RunOptions.Args reach the unit's command, after the test operand (pytest and Django alike).
func TestCollectRunnerArgs(t *testing.T) {
	got := fakeArgv(t, Unit{ID: "tests/test_a.py", Project: ".", Runner: "pytest"}, []string{"-m", "not slow", "-p", "myplugin"})
	want := []string{"-m", "pytest", "-p", "bgraph_collect", "-p", "no:cacheprovider", "-q", "--rootdir", ".", "tests/test_a.py",
		"-m", "not slow", "-p", "myplugin"}
	if !slices.Equal(got, want) {
		t.Errorf("pytest:\n got %q\nwant %q", got, want)
	}
	got = fakeArgv(t, Unit{ID: "app/tests/test_x.py", Project: ".", Runner: "django", Config: "manage.py"}, []string{"--settings=app.test"})
	if len(got) < 4 || !slices.Equal(got[len(got)-4:], []string{"manage.py", "test", "app.tests.test_x", "--settings=app.test"}) {
		t.Errorf("django: %q", got)
	}
}
