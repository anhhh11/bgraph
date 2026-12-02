package rbdyn

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestMain lets the test binary stand for ruby: with BGRAPH_FAKE_ARGV set it writes its arguments there, one per line, and
// exits (TestCollectRunnerArgs).
func TestMain(m *testing.M) {
	if p := os.Getenv("BGRAPH_FAKE_ARGV"); p != "" {
		_ = os.WriteFile(p, []byte(strings.Join(os.Args[1:], "\n")), 0o644)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestArgvRunnerArgs: runner arguments go after the file for rspec and rails, before -e (Ruby options) for minitest.
func TestArgvRunnerArgs(t *testing.T) {
	ruby := filepath.Join(t.TempDir(), "ruby") // no bundle nor rspec next to it: ruby -S <script>
	tag := []string{"--tag", "~slow"}
	for _, c := range []struct {
		u    Unit
		x    []string
		want []string
	}{
		{Unit{ID: "spec/a_spec.rb", Project: ".", Runner: "rspec"}, tag, []string{ruby, "-S", "rspec", "spec/a_spec.rb", "--tag", "~slow"}},
		{Unit{ID: "spec/a_spec.rb", Project: ".", Runner: "rspec", Config: "Gemfile"}, tag,
			[]string{ruby, "-S", "bundle", "exec", "rspec", "spec/a_spec.rb", "--tag", "~slow"}},
		{Unit{ID: "test/a_test.rb", Project: ".", Runner: "minitest", Config: "|lib,test"}, []string{"-W0", "-rbootsnap"},
			[]string{ruby, "-Ilib", "-Itest", "-W0", "-rbootsnap", "-e", MinitestLoader, "test/a_test.rb"}},
		{Unit{ID: "test/a_test.rb", Project: ".", Runner: "rails"}, []string{"-e", "ci"},
			[]string{ruby, "bin/rails", "test", "test/a_test.rb", "-e", "ci"}},
	} {
		got, err := Argv(c.u, ruby, c.x...)
		if err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s %s:\n got %q %v\nwant %q", c.u.Runner, c.u.Config, got, err, c.want)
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
	opt := RunOptions{Ruby: exe, Root: t.TempDir(), TmpDir: t.TempDir(), Timeout: time.Minute, Jobs: 1,
		Env: []string{"BGRAPH_FAKE_ARGV=" + out}, Args: []string{"--tag", "~slow"}}
	if _, err := Collect(context.Background(), opt, []Unit{{ID: "spec/a_spec.rb", Project: ".", Runner: "rspec"}}); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(b), "\n")
	if len(got) < 3 || !slices.Equal(got[len(got)-3:], []string{"spec/a_spec.rb", "--tag", "~slow"}) {
		t.Errorf("got %q", got)
	}
}
