// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package plugins

import (
	"context"
	"errors"
	"fmt"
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
	procThread32First           = kernel32DLL.NewProc("Thread32First")
	procThread32Next            = kernel32DLL.NewProc("Thread32Next")
	procOpenThread              = kernel32DLL.NewProc("OpenThread")
	procResumeThread            = kernel32DLL.NewProc("ResumeThread")
)

const (
	jobObjectExtendedLimitInformationClass = 9
	jobObjectLimitKillOnJobClose           = 0x00002000
	processSetQuota                        = 0x0100
	processTerminate                       = 0x0001
	processSynchronize                     = 0x00100000
	createSuspended                        = 0x00000004
	th32csSnapThread                       = 0x00000004
	threadSuspendResume                    = 0x0002
)

// Windows JOBOBJECT_BASIC_LIMIT_INFORMATION layout (Win32 ABI).
// On 64-bit Windows sizeof == 64; on 32-bit Windows Go aligns int64 to 4 bytes
// so sizeof == 44 while MSVC aligns IO_COUNTERS to 8 bytes (padded below).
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

// Windows JOBOBJECT_EXTENDED_LIMIT_INFORMATION layout:
// 144 bytes on 64-bit (pad = 0, IoInfo offset = 64);
// 112 bytes on 32-bit (pad = 4, IoInfo offset = 48).
type winJobObjectExtendedLimitInformation struct {
	BasicLimitInformation winJobObjectBasicLimitInformation
	_                     [8 - unsafe.Sizeof(uintptr(0))]byte
	IoInfo                winIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// Windows THREADENTRY32 layout (28 bytes on both 32-bit and 64-bit Windows).
type winThreadEntry32 struct {
	Size           uint32
	Usage          uint32
	ThreadID       uint32
	OwnerProcessID uint32
	BasePri        int32
	DeltaPri       int32
	Flags          uint32
}

func createKillOnCloseJob() (syscall.Handle, error) {
	r1, _, e1 := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		if e1 != nil && !errors.Is(e1, syscall.Errno(0)) {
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
		_ = syscall.CloseHandle(job) //nolint:errcheck // best-effort handle cleanup on setup failure
		if e2 != nil && !errors.Is(e2, syscall.Errno(0)) {
			return 0, e2
		}
		return 0, syscall.EINVAL
	}
	return job, nil
}

func assignPIDToJob(job syscall.Handle, pid int) (syscall.Handle, error) {
	hProc, err := syscall.OpenProcess(processSetQuota|processTerminate|processSynchronize, false, uint32(pid))
	if err != nil {
		return 0, err
	}

	r1, _, e1 := procAssignProcessToJobObj.Call(uintptr(job), uintptr(hProc))
	if r1 == 0 {
		_ = syscall.CloseHandle(hProc) //nolint:errcheck // best-effort handle cleanup on setup failure
		if e1 != nil && !errors.Is(e1, syscall.Errno(0)) {
			return 0, e1
		}
		return 0, syscall.EINVAL
	}
	return hProc, nil
}

func resumeProcessMainThread(pid int) error {
	snap, err := syscall.CreateToolhelp32Snapshot(th32csSnapThread, 0)
	if err != nil {
		return fmt.Errorf("snapshot threads: %w", err)
	}
	defer func() { _ = syscall.CloseHandle(snap) }() //nolint:errcheck // best-effort Win32 snapshot handle cleanup

	var te winThreadEntry32
	te.Size = uint32(unsafe.Sizeof(te))
	r1, _, e1 := procThread32First.Call(uintptr(snap), uintptr(unsafe.Pointer(&te)))
	if r1 == 0 {
		if e1 != nil && !errors.Is(e1, syscall.Errno(0)) {
			return fmt.Errorf("Thread32First: %w", e1)
		}
		return fmt.Errorf("Thread32First failed")
	}

	targetPID := uint32(pid)
	var threadID uint32
	for {
		if te.OwnerProcessID == targetPID {
			threadID = te.ThreadID
			break
		}
		r2, _, _ := procThread32Next.Call(uintptr(snap), uintptr(unsafe.Pointer(&te))) //nolint:errcheck // ERROR_NO_MORE_FILES ends iteration when r2 == 0
		if r2 == 0 {
			break
		}
	}
	if threadID == 0 {
		return fmt.Errorf("primary thread not found for pid %d", pid)
	}

	hThread, _, eOpen := procOpenThread.Call(uintptr(threadSuspendResume), 0, uintptr(threadID))
	if hThread == 0 {
		if eOpen != nil && !errors.Is(eOpen, syscall.Errno(0)) {
			return fmt.Errorf("OpenThread: %w", eOpen)
		}
		return fmt.Errorf("OpenThread failed for tid %d", threadID)
	}
	defer func() { _ = syscall.CloseHandle(syscall.Handle(hThread)) }() //nolint:errcheck // best-effort Win32 thread handle cleanup

	rRes, _, eRes := procResumeThread.Call(hThread)
	if uint32(rRes) == ^uint32(0) {
		if eRes != nil && !errors.Is(eRes, syscall.Errno(0)) {
			return fmt.Errorf("ResumeThread: %w", eRes)
		}
		return fmt.Errorf("ResumeThread failed for tid %d", threadID)
	}
	return nil
}

func terminateJobObject(job syscall.Handle, exitCode uint32) error {
	r1, _, e1 := procTerminateJobObject.Call(uintptr(job), uintptr(exitCode))
	if r1 == 0 {
		if e1 != nil && !errors.Is(e1, syscall.Errno(0)) {
			return e1
		}
		return syscall.EINVAL
	}
	return nil
}

// runCommandWithTreeCleanup spawns the child process with CREATE_SUSPENDED,
// assigns it to a Windows Job Object configured with JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
// (failing closed on any job error), and only then resumes its primary thread so
// cancellation, timeout, or process exit terminates the entire process tree.
func runCommandWithTreeCleanup(_ context.Context, cmd *exec.Cmd) error {
	job, err := createKillOnCloseJob()
	if err != nil {
		return fmt.Errorf("create kill-on-close job object: %w", err)
	}

	var spa syscall.SysProcAttr
	if cmd.SysProcAttr != nil {
		spa = *cmd.SysProcAttr
	}
	spa.CreationFlags |= createSuspended
	cmd.SysProcAttr = &spa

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
				_ = terminateJobObject(h, 1) //nolint:errcheck // best-effort job termination during cleanup
			}
			_ = syscall.CloseHandle(h) //nolint:errcheck // best-effort Win32 job handle cleanup
		}
	}

	cmd.Cancel = func() error {
		jobMu.Lock()
		h := job
		job = 0
		jobClosed = true
		jobMu.Unlock()
		if h != 0 {
			_ = terminateJobObject(h, 1) //nolint:errcheck // best-effort job termination during cancellation
			_ = syscall.CloseHandle(h)   //nolint:errcheck // best-effort Win32 job handle cleanup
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

	var hChild syscall.Handle
	if cmd.Process != nil {
		// Hold jobMu across assignPIDToJob so cmd.Cancel cannot concurrently close the handle.
		jobMu.Lock()
		alreadyClosed := jobClosed
		h := job
		var assignErr error
		if !alreadyClosed && h != 0 {
			hChild, assignErr = assignPIDToJob(h, cmd.Process.Pid)
		}
		jobMu.Unlock()

		if alreadyClosed {
			_ = cmd.Process.Kill() //nolint:errcheck // best-effort kill of canceled suspended child
			_ = cmd.Wait()         //nolint:errcheck // reap canceled child; primary cancellation error returned
			return fmt.Errorf("command canceled before job assignment")
		}
		if assignErr != nil {
			_ = cmd.Process.Kill() //nolint:errcheck // best-effort kill after job assignment failure
			closeJob(true)
			_ = cmd.Wait() //nolint:errcheck // reap failed child; primary assign error returned
			return fmt.Errorf("assign process to job object: %w", assignErr)
		}
		if err := resumeProcessMainThread(cmd.Process.Pid); err != nil {
			_ = syscall.CloseHandle(hChild) //nolint:errcheck // best-effort Win32 process handle cleanup
			closeJob(true)
			_ = cmd.Process.Kill() //nolint:errcheck // best-effort kill after resume failure
			_ = cmd.Wait()         //nolint:errcheck // reap failed child; primary resume error returned
			return fmt.Errorf("resume suspended child process: %w", err)
		}
	}

	// Close the job handle as soon as the direct child exits so orphaned grandchildren
	// holding inherited stdout/stderr pipes are terminated immediately instead of
	// stalling cmd.Wait() for the full WaitDelay.
	var waitDone chan struct{}
	if hChild != 0 {
		waitDone = make(chan struct{})
		go func() {
			defer close(waitDone)
			defer func() { _ = syscall.CloseHandle(hChild) }()           //nolint:errcheck // best-effort Win32 process handle cleanup
			_, _ = syscall.WaitForSingleObject(hChild, syscall.INFINITE) //nolint:errcheck // best-effort wait until child exit or handle close
			closeJob(false)
		}()
	}

	waitErr := cmd.Wait()
	// Closing the job handle triggers JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE for any
	// detached grandchildren that outlived the direct child process.
	closeJob(false)
	if waitDone != nil {
		<-waitDone
	}
	return waitErr
}
