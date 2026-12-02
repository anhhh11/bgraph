package nodedyn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand for node: with BGRAPH_FAKE_ARGV set it writes its arguments there, one per line, and
// exits (TestCollectRunnerArgs).
func TestMain(m *testing.M) {
	if p := os.Getenv("BGRAPH_FAKE_ARGV"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], "\n")), 0o644)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestArgsRunnerArgs: runner arguments go right after the file operand and before bgraph's flags; node --test takes them
// before the file.
func TestArgsRunnerArgs(t *testing.T) {
	x := []string{"--selectProjects", "unit", "--conditions=dev"}
	for _, c := range []struct {
		runner, version string
		want            string
	}{
		{"vitest", "5.0.1", "B run a.test.ts --selectProjects unit --conditions=dev --coverage.enabled=false --reporter=dot --update=none --fsModuleCache=false"},
		{"jest", "29.7.0", "B --runTestsByPath a.test.ts --selectProjects unit --conditions=dev -i --ci --no-cache --no-watchman --coverage=false"},
		{"mocha", "11.7.5", "B a.test.ts --selectProjects unit --conditions=dev"},
		{"node-test", "", "--test --selectProjects unit --conditions=dev a.test.ts"},
	} {
		a, err := Args(c.runner, "B", c.version, "a.test.ts", x...)
		if err != nil || strings.Join(a, " ") != c.want {
			t.Errorf("%s:\n got %v %v\nwant %s", c.runner, a, err, c.want)
		}
	}
}

// TestCollectRunnerArgs: RunOptions.Args reach the unit's command.
func TestCollectRunnerArgs(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "argv")
	opt := RunOptions{Node: exe, Root: t.TempDir(), TmpDir: t.TempDir(), Timeout: time.Minute, Jobs: 1,
		Env: []string{"BGRAPH_FAKE_ARGV=" + out}, Args: []string{"--conditions=dev", "--import", "./setup a.mjs"}}
	if _, err := Collect(context.Background(), opt, []Unit{{ID: "test/a.test.js", Project: ".", Runner: "node-test"}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"--test", "--conditions=dev", "--import", "./setup a.mjs", "test/a.test.js"}
	if got := strings.Split(string(b), "\n"); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
