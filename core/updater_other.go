//go:build !windows

package core

import (
	"os/exec"
	"syscall"
	"time"
)

func configureDetachedUpdateCmd(cmd *exec.Cmd) {}

// WaitForProcessExit polls until the specified process exits or timeout elapses.
func WaitForProcessExit(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		err := syscall.Kill(pid, 0)
		if err != nil && err != syscall.EPERM {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
