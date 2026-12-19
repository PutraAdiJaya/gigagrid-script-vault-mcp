//go:build !windows

package runner

import (
	"os/exec"
	"syscall"
)

func configureProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid: true,
	}
}

func startProcess(cmd *exec.Cmd) (func(), func(), error) {
	if err := cmd.Start(); err != nil {
		return nil, func() {}, err
	}
	pid := cmd.Process.Pid
	killFn := func() {
		if pid > 0 {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	}
	return killFn, func() {}, nil
}
