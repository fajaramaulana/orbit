//go:build windows

package runner

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func setNewSession(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

// KillGroup terminates the process tree rooted at pgid on Windows.
func KillGroup(pgid int, _ syscall.Signal) {
	if pgid <= 0 {
		return
	}
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pgid)).Run(); err != nil {
		if p, err := os.FindProcess(pgid); err == nil {
			_ = p.Kill()
		}
	}
}

func isProcessAlive(pid int) bool {
	return false
}
