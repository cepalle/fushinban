// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package plugins

import (
	"context"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

var (
	kernel32DLL                 = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW        = kernel32DLL.NewProc("CreateJobObjectW")
	procSetInformationJobObject = kernel32DLL.NewProc("SetInformationJobObject")
	procAssignProcessToJobObj   = kernel32DLL.NewProc("AssignProcessToJobObject")
	procTerminateJobObject      = kernel32DLL.NewProc("TerminateJobObject")
)

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x00002000
	processSetQuota                        = 0x0100
	processTerminate                       = 0x0001
)

// Windows JOBOBJECT_BASIC_LIMIT_INFORMATION layout (Win32 ABI).
// On 64-bit Windows sizeof == 64; on 32-bit Windows sizeof == 44 (+4 pad before ioCounters).
type winJobObjectBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type winIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

// Windows JOBOBJECT_EXTENDED_LIMIT_INFORMATION layout (144 bytes on 64-bit).
type winJobObjectExtendedLimitInformation struct {
	BasicLimitInformation winJobObjectBasicLimitInformation
	IoInfo                winIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

func createKillOnCloseJob() (syscall.Handle, error) {
	r1, _, e1 := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return 0, e1
		}
		return 0, syscall.EINVAL
	}
	job := syscall.Handle(r1)

	var info winJobObjectExtendedLimitInformation
	info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose

	r2, _, e2 := procSetInformationJobObject.Call(
		uintptr(job),
		uintptr(jobObjectExtendedLimitInformationClass),
		uintptr(unsafe.Pointer(&info)),
		unsafe.Sizeof(info),
	)
	if r2 == 0 {
		_ = syscall.CloseHandle(job)
		if e2 != nil && e2 != syscall.Errno(0) {
			return 0, e2
		}
		return 0, syscall.EINVAL
	}
	return job, nil
}

func assignPIDToJob(job syscall.Handle, pid int) error {
	hProc, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(pid))
	if err != nil {
		return err
	}
	defer func() { _ = syscall.CloseHandle(hProc) }()

	r1, _, e1 := procAssignProcessToJobObj.Call(uintptr(job), uintptr(hProc))
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return e1
		}
		return syscall.EINVAL
	}
	return nil
}

func terminateJobObject(job syscall.Handle, exitCode uint32) error {
	r1, _, e1 := procTerminateJobObject.Call(uintptr(job), uintptr(exitCode))
	if r1 == 0 {
		if e1 != nil && e1 != syscall.Errno(0) {
			return e1
		}
		return syscall.EINVAL
	}
	return nil
}

// runCommandWithTreeCleanup assigns the child process to a Windows Job Object
// configured with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE so cancellation, timeout,
// or process exit terminates the entire process tree (including grandchildren).
func runCommandWithTreeCleanup(_ context.Context, cmd *exec.Cmd) error {
	job, _ := createKillOnCloseJob()

	var (
		jobMu     sync.Mutex
		jobClosed bool
	)

	closeJob := func(terminate bool) {
		jobMu.Lock()
		h := job
		job = 0
		jobClosed = true
		jobMu.Unlock()
		if h != 0 {
			if terminate {
				_ = terminateJobObject(h, 1)
			}
			_ = syscall.CloseHandle(h)
		}
	}

	cmd.Cancel = func() error {
		jobMu.Lock()
		h := job
		job = 0
		jobClosed = true
		jobMu.Unlock()
		if h != 0 {
			_ = terminateJobObject(h, 1)
			_ = syscall.CloseHandle(h)
			return nil
		}
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return nil
	}

	if err := cmd.Start(); err != nil {
		closeJob(false)
		return err
	}

	if cmd.Process != nil {
		jobMu.Lock()
		alreadyClosed := jobClosed
		h := job
		jobMu.Unlock()

		if alreadyClosed {
			_ = cmd.Process.Kill()
		} else if h != 0 {
			_ = assignPIDToJob(h, cmd.Process.Pid)
		}
	}

	waitErr := cmd.Wait()
	// Closing the job handle triggers JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE for any
	// detached grandchildren that outlived the direct child process.
	closeJob(false)
	return waitErr
}
