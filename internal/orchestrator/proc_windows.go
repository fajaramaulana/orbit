//go:build windows

package orchestrator

import (
	"os"
	"os/exec"
	"strconv"
	"syscall"
)

func setHookProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: syscall.CREATE_NEW_PROCESS_GROUP}
}

func killHookProcessGroup(pgid int, _ syscall.Signal) {
	if pgid <= 0 {
		return
	}
	if err := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(pgid)).Run(); err != nil {
		if p, err := os.FindProcess(pgid); err == nil {
			_ = p.Kill()
		}
	}
}
