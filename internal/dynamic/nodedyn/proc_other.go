//go:build !windows

package nodedyn

import (
	"os/exec"
	"syscall"
)

// setProcessGroup starts the command in a process group of its own, so that killTree reaches its children.
func setProcessGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killTree kills a unit process and every process it started.
func killTree(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err == nil {
		return nil
	}
	return cmd.Process.Kill()
}

// reapGroup kills what is left of a finished unit's process group (children that outlived the runner). The group exists only
// while a member is alive, so an empty group is a no-op.
func reapGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
