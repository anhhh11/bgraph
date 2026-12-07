package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/qxbao/bgraph"
)

func TestRunMCPFlagsAndErrors(t *testing.T) {
	var errb bytes.Buffer
	if code := runMCP([]string{"-h"}, &errb); code != 0 {
		t.Fatalf("mcp -h: exit %d, stderr=%s", code, errb.String())
	}
	errb.Reset()
	if code := runMCP([]string{"--bogus"}, &errb); code != 2 {
		t.Fatalf("mcp --bogus: exit %d, want 2", code)
	}
	errb.Reset()
	if code := runMCP([]string{"extra"}, &errb); code != 2 || !strings.Contains(errb.String(), "extra arguments") {
		t.Fatalf("mcp extra: exit %d, stderr=%s", code, errb.String())
	}
	errb.Reset()
	if code := runMCP([]string{"--root", t.TempDir()}, &errb); code != 1 || !strings.Contains(errb.String(), "error:") {
		t.Fatalf("mcp non-git: exit %d, stderr=%s", code, errb.String())
	}
}

func TestRunMCPCleanEOF(t *testing.T) {
	isolateUserCache(t)
	root := initSimpleRepo(t, map[string]string{
		"go.mod": "module example.com/m\n\ngo 1.22\n",
		"a.go":   "package m\n",
	})
	// Replace os.Stdin with an immediately closed pipe so mcpserver.Run exits cleanly on client EOF.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close()
	origStdin := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = origStdin
		r.Close()
	})

	var errb bytes.Buffer
	if code := run([]string{"mcp", "--root", root}, &bytes.Buffer{}, &errb); code != 0 {
		t.Fatalf("mcp EOF: exit %d, stderr=%s", code, errb.String())
	}
}

func TestCLIMCPFlags(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"mcp", "--help"}, &out, &errb); code != 0 {
		t.Fatalf("mcp --help: exit %d, stderr=%s", code, errb.String())
	}
	for _, flagName := range []string{"-state-dir", "-python", "-node", "-ruby", "-php", "-go", "-trust-native-env"} {
		if !strings.Contains(errb.String(), flagName) {
			t.Errorf("mcp --help missing %s:\n%s", flagName, errb.String())
		}
	}

	errb.Reset()
	if code := run([]string{"mcp", "--unknown-flag"}, &out, &errb); code != 2 {
		t.Errorf("mcp --unknown-flag: exit %d, want 2", code)
	}
	errb.Reset()
	if code := run([]string{"mcp", "extra-arg"}, &out, &errb); code != 2 {
		t.Errorf("mcp extra-arg: exit %d, want 2", code)
	}
	errb.Reset()
	if code := run([]string{"mcp", "--root", filepath.Join(t.TempDir(), "missing")}, &out, &errb); code != 1 {
		t.Errorf("mcp missing root: exit %d, want 1", code)
	}

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	gitEnvFor(t)
	root := t.TempDir()
	git(t, root, "init", "-q", "-b", "main")
	write(t, root, "go.mod", "module example.com/m\n\ngo 1.22\n")
	write(t, root, "a_test.go", "package m\nimport \"testing\"\nfunc TestA(t *testing.T) {}\n")
	git(t, root, "add", "-A")
	git(t, root, "commit", "-q", "-m", "init")

	stateDir := t.TempDir()
	var capturedRoot, capturedStateDir string
	args := []string{
		"--root", root,
		"--state-dir", stateDir,
		"--python", "python3-custom",
		"--node", "node-custom",
		"--ruby", "ruby-custom",
		"--php", "php-custom",
		"--go", "go-custom",
		"--trust-native-env",
	}
	errb.Reset()
	code := runMCPWith(context.Background(), args, &errb, func(ctx context.Context, ix *bgraph.Index, ver string) error {
		st, err := ix.RepoStatus(ctx)
		if err != nil {
			return err
		}
		capturedRoot = st.Root
		capturedStateDir = st.StateDir
		// Verify custom go command was wired into Options (DynamicStatus for go probes "go-custom" and reports env_error).
		if len(st.Dynamic) != 1 || !strings.Contains(st.Dynamic[0].EnvError, "go-custom") {
			t.Errorf("expected go-custom wired into Index dynamic options, got %+v", st.Dynamic)
		}
		return nil
	})
	if code != 0 {
		t.Fatalf("runMCPWith: exit %d, stderr=%s", code, errb.String())
	}
	if capturedStateDir != stateDir || capturedRoot == "" {
		t.Errorf("captured root=%q stateDir=%q (want %q)", capturedRoot, capturedStateDir, stateDir)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "scan.sqlite")); err != nil {
		t.Errorf("expected scan.sqlite in custom --state-dir %s: %v", stateDir, err)
	}

	// Non-cancellation serve error returns exit code 1; cancelled context returns 0.
	errb.Reset()
	if code := runMCPWith(context.Background(), []string{"--root", root, "--state-dir", stateDir}, &errb, func(context.Context, *bgraph.Index, string) error {
		return errors.New("transport boom")
	}); code != 1 || !strings.Contains(errb.String(), "transport boom") {
		t.Errorf("serve error: code=%d stderr=%q", code, errb.String())
	}

	cctx, cancel := context.WithCancel(context.Background())
	errb.Reset()
	if code := runMCPWith(cctx, []string{"--root", root, "--state-dir", stateDir}, &errb, func(ctx context.Context, _ *bgraph.Index, _ string) error {
		cancel()
		return ctx.Err()
	}); code != 0 {
		t.Errorf("cancelled context should exit 0, got %d (%s)", code, errb.String())
	}
}
