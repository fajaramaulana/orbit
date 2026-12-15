//go:build windows

package verifier

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func setNewProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func killProcessGroup(pgid int, _ syscall.Signal) {
	if pgid <= 0 {
		return
	}
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pgid)).Run(); err != nil {
		if p, err := os.FindProcess(pgid); err == nil {
			_ = p.Kill()
		}
	}
}
