//go:build windows

package runner

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func configureProcAttr(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
}

// startProcess starts cmd inside a Windows Job Object configured with
// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so TerminateJobObject cleanly kills
// the entire process tree on timeout. The returned cleanupFn MUST be called
// when execution finishes to avoid leaking the Job Object handle.
func startProcess(cmd *exec.Cmd) (func(), func(), error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		if err := cmd.Start(); err != nil {
			return nil, func() {}, err
		}
		return func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}, func() {}, nil
	}

	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&info)),
		uint32(unsafe.Sizeof(info)),
	)
	if err != nil {
		_ = windows.CloseHandle(job)
		if err := cmd.Start(); err != nil {
			return nil, func() {}, err
		}
		return func() {
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
		}, func() {}, nil
	}

	if err := cmd.Start(); err != nil {
		_ = windows.CloseHandle(job)
		return nil, func() {}, err
	}

	procHandle, err := windows.OpenProcess(
		windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE|windows.PROCESS_QUERY_INFORMATION,
		false,
		uint32(cmd.Process.Pid),
	)
	if err == nil {
		_ = windows.AssignProcessToJobObject(job, procHandle)
		_ = windows.CloseHandle(procHandle)
	}

	var closeOnce sync.Once
	cleanupFn := func() {
		closeOnce.Do(func() {
			_ = windows.CloseHandle(job)
		})
	}
	killFn := func() {
		_ = windows.TerminateJobObject(job, 1)
		cleanupFn()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}
	return killFn, cleanupFn, nil
}
