//go:build windows

package core

import (
	"os/exec"
	"syscall"
	"time"
)

const winCreateNewConsole = 0x00000010

func configureDetachedUpdateCmd(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: winCreateNewConsole,
	}
}

// WaitForProcessExit waits until the specified Windows process exits or timeout elapses.
func WaitForProcessExit(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	h, err := syscall.OpenProcess(syscall.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		// Process already exited or inaccessible.
		return
	}
	defer syscall.CloseHandle(h)

	ms := uint32(timeout.Milliseconds())
	if ms == 0 {
		ms = 5000
	}
	_, _ = syscall.WaitForSingleObject(h, ms)
}
