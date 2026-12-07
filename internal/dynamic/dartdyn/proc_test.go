//go:build !windows

package dartdyn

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
		if b, err := os.ReadFile(pidFile); err == nil && strings.TrimSpace(string(b)) != "" {
			if p, perr := strconv.Atoi(strings.TrimSpace(string(b))); perr == nil && p > 0 {
				pid = p
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	if pid == 0 {
		t.Fatalf("child pid never written to %s", pidFile)
	}
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL)
	t.Fatalf("child process %d survived killTree", pid)
}

func TestKillTreeKillsChildProcessesOnTimeoutAndCancel(t *testing.T) {
	root := t.TempDir()
	script := filepath.Join(t.TempDir(), "fake-dart.sh")
	// The prepare step (`dart run test --version`) succeeds at once; the test run hangs with a child process.
	body := "#!/bin/sh\n[ \"$1\" = run ] && exit 0\nsleep 60 &\necho $! > \"$BGRAPH_TEST_CHILD_PID\"\nwait\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	u := Unit{ID: "test/slow_test.dart", Project: ".", Runner: RunnerDart}

	t.Run("timeout", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "child.pid")
		outs, err := Collect(context.Background(), RunOptions{
			Dart:    script,
			Root:    root,
			TmpDir:  t.TempDir(),
			Timeout: 350 * time.Millisecond,
			Jobs:    1,
			Env:     []string{"BGRAPH_TEST_CHILD_PID=" + pidFile},
		}, []Unit{u})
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
			Dart:    script,
			Root:    root,
			TmpDir:  t.TempDir(),
			Timeout: 30 * time.Second,
			Jobs:    1,
			Env:     []string{"BGRAPH_TEST_CHILD_PID=" + pidFile},
		}, []Unit{u})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if len(outs) != 0 {
			t.Fatalf("interrupted run must not be returned as finished: %+v", outs)
		}
		waitChildDead(t, pidFile)
	})
}
