package phpdyn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand for php: with BGRAPH_FAKE_ARGV set it writes its arguments there, one per line, and
// exits (TestCollectRunnerArgs).
func TestMain(m *testing.M) {
	if p := os.Getenv("BGRAPH_FAKE_ARGV"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], "\n")), 0o644)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestCollectRunnerArgs: RunOptions.Args reach each test file's command, after the configuration and before bgraph's flags and
// the operand.
func TestCollectRunnerArgs(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "app"), 0o755); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "argv")
	opt := RunOptions{PHP: exe, Probe: Probe{Version: "8.3.0", Xdebug: "3.3.2"}, Root: root, TmpDir: t.TempDir(), Timeout: time.Minute,
		Jobs: 1, Env: []string{"BGRAPH_FAKE_ARGV=" + out}, Args: []string{"--group", "slow db"}}
	u := Unit{ID: "app::php", Project: "app", Runner: RunnerPHPUnit, Config: "app/phpunit.xml", BinDir: "app/vendor/bin"}
	if _, err := Collect(context.Background(), opt, []FileUnit{{Unit: u, File: "app/tests/ATest.php"}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(b), "\n")
	want := []string{filepath.Join(root, "app/vendor/bin", "phpunit"), "--configuration", "phpunit.xml", "--group", "slow db",
		"--no-coverage"}
	if len(got) < len(want) || !slices.Equal(got[:len(want)], want) || got[len(got)-1] != "tests/ATest.php" {
		t.Errorf("got %q", got)
	}
}
