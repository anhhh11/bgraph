//go:build !windows

package nodedyn

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func waitChildDead(t *testing.T, pidFile string) {
	t.Helper()
	var pid int
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		b, err := os.ReadFile(pidFile)
		if err == nil && strings.TrimSpace(string(b)) != "" {
			p, perr := strconv.Atoi(strings.TrimSpace(string(b)))
			if perr == nil && p > 0 {
				pid = p
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("child pid was never written to %s", pidFile)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if errors.Is(err, syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	// Clean up before failing so we never leave a stray sleep process behind.
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child process %d survived killTree (leaked worker)", pid)
}

func TestKillTreeKillsChildProcessesOnTimeoutAndCancel(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(t.TempDir(), "fake-node.sh")
	body := "#!/bin/sh\nsleep 60 &\necho $! > \"$BGRAPH_TEST_CHILD_PID\"\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	unit := Unit{ID: "test/slow.test.mjs", Project: ".", Runner: "node-test"}

	t.Run("timeout", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		outs, err := Collect(context.Background(), RunOptions{
			Node:    script,
			Root:    root,
			TmpDir:  t.TempDir(),
			Timeout: 350 * time.Millisecond,
			Jobs:    1,
			Env:     []string{"BGRAPH_TEST_CHILD_PID=" + pidFile},
		}, []Unit{unit})
		if err != nil {
			t.Fatalf("timeout should not return ctx error: %v", err)
		}
		if len(outs) != 1 || !outs[0].TimedOut {
			t.Fatalf("outs = %+v, want 1 timed-out outcome", outs)
		}
		waitChildDead(t, pidFile)
	})

	t.Run("cancel", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			for i := 0; i < 100; i++ {
				if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) != "" {
					cancel()
					return
				}
				time.Sleep(20 * time.Millisecond)
			}
			cancel()
		}()
		outs, err := Collect(ctx, RunOptions{
			Node:    script,
			Root:    root,
			TmpDir:  t.TempDir(),
			Timeout: 30 * time.Second,
			Jobs:    1,
			Env:     []string{"BGRAPH_TEST_CHILD_PID=" + pidFile},
		}, []Unit{unit})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(outs) != 0 {
			t.Fatalf("interrupted run must not be returned as finished: %+v", outs)
		}
		waitChildDead(t, pidFile)
	})
}

// A runner that passes but leaves a child holding its stdout open is a passing run (not an error), and the child is killed.
func TestPassingRunWithLingeringChild(t *testing.T) {
	old := waitDelay
	waitDelay = 300 * time.Millisecond
	t.Cleanup(func() { waitDelay = old })
	root := t.TempDir()
	script := filepath.Join(t.TempDir(), "fake-node.sh")
	body := "#!/bin/sh\nsleep 60 &\necho $! > \"$BGRAPH_TEST_CHILD_PID\"\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	pidFile := filepath.Join(t.TempDir(), "child.pid")
	outs, err := Collect(context.Background(), RunOptions{
		Node: script, Root: root, TmpDir: t.TempDir(), Timeout: 30 * time.Second, Jobs: 1,
		Env: []string{"BGRAPH_TEST_CHILD_PID=" + pidFile},
	}, []Unit{{ID: "test/a.test.mjs", Project: ".", Runner: "node-test"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(outs) != 1 || outs[0].Err != "" || outs[0].TimedOut || outs[0].Exit != 0 {
		t.Fatalf("outs = %+v, want one passing outcome", outs)
	}
	waitChildDead(t, pidFile)
}
