package main

import (
	"bytes"
	"os"
	"strings"
	"testing"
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
