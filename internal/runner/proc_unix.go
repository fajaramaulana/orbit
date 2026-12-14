//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

func setNewSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// KillGroup sends sig to the whole process group led by pgid.
func KillGroup(pgid int, sig syscall.Signal) {
	if pgid <= 0 {
		return
	}
	_ = syscall.Kill(-pgid, sig)
}

func isProcessAlive(pid int) bool {
	return pid > 0 && syscall.Kill(pid, 0) == nil
}
