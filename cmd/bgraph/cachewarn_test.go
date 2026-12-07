package main

import (
	"bytes"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

// isolateUserCache points os.UserCacheDir at a temp dir on every OS (XDG_CACHE_HOME on Linux, LOCALAPPDATA on Windows,
// HOME on macOS), so tests never leave state in the developer's cache. The Go toolchain's own locations derive from the
// same variables; they are pinned first so tests that run `go test` keep a warm build cache and the user's go env.
func isolateUserCache(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("go"); err == nil {
		vars := []string{"GOCACHE", "GOPATH", "GOMODCACHE", "GOENV"}
		if out, err := exec.Command("go", append([]string{"env"}, vars...)...).Output(); err == nil {
			vals := strings.Split(strings.TrimRight(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n"), "\n")
			for i, v := range vars {
				if i < len(vals) && vals[i] != "" {
					t.Setenv(v, vals[i])
				}
			}
		}
	}
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LOCALAPPDATA", dir)
	if runtime.GOOS == "darwin" || runtime.GOOS == "ios" {
		t.Setenv("HOME", dir)
	}
	return dir
}

func TestIsolateUserCache(t *testing.T) {
	dir := isolateUserCache(t)
	got, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(got, dir) {
		t.Fatalf("os.UserCacheDir() = %s, want under %s", got, dir)
	}
}

// A CLI run whose durable cache falls back to memory says so on stderr.
func TestCLIReportsCacheFallback(t *testing.T) {
	root := initSimpleRepo(t, map[string]string{
		"go.mod": "module example.com/w\n\ngo 1.22\n",
		"a.go":   "package w\n",
	})
	// No variable os.UserCacheDir can use on any OS → scancache.DefaultDir fails.
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("LOCALAPPDATA", "")
	t.Setenv("HOME", "")
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("os.UserCacheDir still resolves on this platform")
	}
	var out, errb bytes.Buffer
	if code := run([]string{"index", "--root", root}, &out, &errb); code != 0 {
		t.Fatalf("index: exit %d, stderr=%s", code, errb.String())
	}
	if !strings.Contains(errb.String(), "warning: scancache: cannot locate default cache directory") {
		t.Fatalf("stderr does not report the in-memory fallback: %q", errb.String())
	}
}
