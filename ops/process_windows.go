//go:build windows

package ops

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const (
	createSuspended       = 0x00000004
	createNewProcessGroup = 0x00000200

	jobObjectBasicAccountingInfoClass = 1
	jobObjectExtendedLimitInfoClass   = 9
	jobObjectLimitKillOnJobClose      = 0x00002000

	processSetQuota     = 0x0100
	processTerminate    = 0x0001
	threadSuspendResume = 0x0002

	th32csSnapThread = 0x00000004

	errorNoMoreFiles   = syscall.Errno(18)
	invalidHandleValue = ^syscall.Handle(0)
	invalidThreadCount = ^uint32(0)
)

var (
	kernel32                      = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW          = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject   = kernel32.NewProc("SetInformationJobObject")
	procQueryInformationJobObject = kernel32.NewProc("QueryInformationJobObject")
	procOpenProcess               = kernel32.NewProc("OpenProcess")
	procAssignProcessToJobObject  = kernel32.NewProc("AssignProcessToJobObject")
	procCreateToolhelp32Snapshot  = kernel32.NewProc("CreateToolhelp32Snapshot")
	procThread32First             = kernel32.NewProc("Thread32First")
	procThread32Next              = kernel32.NewProc("Thread32Next")
	procOpenThread                = kernel32.NewProc("OpenThread")
	procResumeThread              = kernel32.NewProc("ResumeThread")
	procTerminateJobObject        = kernel32.NewProc("TerminateJobObject")
	procCloseHandle               = kernel32.NewProc("CloseHandle")
)

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobObjectBasicLimitInformation struct {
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

type jobObjectExtendedLimitInformation struct {
	BasicLimitInformation jobObjectBasicLimitInformation
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

type jobObjectBasicAccountingInformation struct {
	TotalUserTime             int64
	TotalKernelTime           int64
	ThisPeriodTotalUserTime   int64
	ThisPeriodTotalKernelTime int64
	TotalPageFaultCount       uint32
	TotalProcesses            uint32
	ActiveProcesses           uint32
	TotalTerminatedProcesses  uint32
}

type threadEntry32 struct {
	Size           uint32
	Usage          uint32
	ThreadID       uint32
	OwnerProcessID uint32
	BasePri        int32
	DeltaPri       int32
	Flags          uint32
}

type processJob struct {
	mu     sync.Mutex
	handle syscall.Handle
	killed bool
}

func runProcess(cmd *exec.Cmd) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createSuspended | createNewProcessGroup

	ready := make(chan struct{})
	var job *processJob
	cmd.Cancel = func() error {
		// The child is suspended until attachProcessJob puts it in the job. A context
		// cancellation during Start or attach must wait for that handoff.
		<-ready
		if job != nil {
			return job.kill()
		}
		if cmd.Process != nil {
			return cmd.Process.Kill()
		}
		return os.ErrProcessDone
	}
	if err := cmd.Start(); err != nil {
		close(ready)
		return err
	}
	attached, attachErr := attachProcessJob(cmd)
	job = attached
	close(ready)
	if attachErr != nil {
		killErr := cmd.Process.Kill()
		if errors.Is(killErr, os.ErrProcessDone) {
			killErr = nil
		}
		waitErr := cmd.Wait()
		var childExit *exec.ExitError
		if errors.As(waitErr, &childExit) {
			waitErr = nil // The suspended child was killed during setup.
		}
		return errors.Join(fmt.Errorf("ops: attach Windows process job: %w", attachErr), killErr, waitErr)
	}
	waitErr := cmd.Wait()
	closeErr := job.close()
	return errors.Join(waitErr, closeErr)
}

func errnoErr(err error) error {
	if errno, ok := err.(syscall.Errno); ok && errno == 0 {
		return syscall.EINVAL
	}
	if err == nil {
		return syscall.EINVAL
	}
	return err
}

func closeWinHandle(handle syscall.Handle) error {
	r1, _, err := procCloseHandle.Call(uintptr(handle))
	if r1 == 0 {
		return errnoErr(err)
	}
	return nil
}

func attachProcessJob(cmd *exec.Cmd) (_ *processJob, resultErr error) {
	if cmd.Process == nil {
		return nil, errors.New("attach job: command has not started")
	}
	r1, _, callErr := procCreateJobObjectW.Call(0, 0)
	if r1 == 0 {
		return nil, fmt.Errorf("create job: %w", errnoErr(callErr))
	}
	job := syscall.Handle(r1)
	defer func() {
		if resultErr != nil {
			if closeErr := closeWinHandle(job); closeErr != nil {
				resultErr = fmt.Errorf("%w; close failed: %v", resultErr, closeErr)
			}
		}
	}()

	var limits jobObjectExtendedLimitInformation
	limits.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
	r1, _, callErr = procSetInformationJobObject.Call(
		uintptr(job),
		uintptr(jobObjectExtendedLimitInfoClass),
		uintptr(unsafe.Pointer(&limits)),
		unsafe.Sizeof(limits),
	)
	runtime.KeepAlive(&limits)
	if r1 == 0 {
		return nil, fmt.Errorf("set job kill-on-close: %w", errnoErr(callErr))
	}

	pid := uint32(cmd.Process.Pid)
	r1, _, callErr = procOpenProcess.Call(
		uintptr(processSetQuota|processTerminate),
		0,
		uintptr(pid),
	)
	if r1 == 0 {
		return nil, fmt.Errorf("open suspended process: %w", errnoErr(callErr))
	}
	process := syscall.Handle(r1)
	defer closeWinHandle(process)

	r1, _, callErr = procAssignProcessToJobObject.Call(uintptr(job), uintptr(process))
	if r1 == 0 {
		return nil, fmt.Errorf("assign process to job: %w", errnoErr(callErr))
	}

	threadID, err := initialThreadID(pid)
	if err != nil {
		return nil, err
	}
	r1, _, callErr = procOpenThread.Call(uintptr(threadSuspendResume), 0, uintptr(threadID))
	if r1 == 0 {
		return nil, fmt.Errorf("open suspended thread: %w", errnoErr(callErr))
	}
	thread := syscall.Handle(r1)
	defer closeWinHandle(thread)

	r1, _, callErr = procResumeThread.Call(uintptr(thread))
	previous := uint32(r1)
	if previous == invalidThreadCount {
		return nil, fmt.Errorf("resume initial thread: %w", errnoErr(callErr))
	}
	if previous != 1 {
		return nil, fmt.Errorf("resume initial thread: unexpected suspend count %d", previous)
	}
	return &processJob{handle: job}, nil
}

func initialThreadID(pid uint32) (uint32, error) {
	r1, _, callErr := procCreateToolhelp32Snapshot.Call(uintptr(th32csSnapThread), 0)
	snapshot := syscall.Handle(r1)
	if snapshot == invalidHandleValue {
		return 0, fmt.Errorf("snapshot process threads: %w", errnoErr(callErr))
	}
	defer closeWinHandle(snapshot)

	var entry threadEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	r1, _, callErr = procThread32First.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
	runtime.KeepAlive(&entry)
	var err error
	if r1 == 0 {
		err = errnoErr(callErr)
	}
	var threadID uint32
	for err == nil {
		if entry.OwnerProcessID == pid {
			if threadID != 0 {
				return 0, errors.New("suspended process has more than one thread")
			}
			threadID = entry.ThreadID
		}
		entry.Size = uint32(unsafe.Sizeof(entry))
		r1, _, callErr = procThread32Next.Call(uintptr(snapshot), uintptr(unsafe.Pointer(&entry)))
		runtime.KeepAlive(&entry)
		if r1 == 0 {
			err = errnoErr(callErr)
		} else {
			err = nil
		}
	}
	if !errors.Is(err, errorNoMoreFiles) {
		return 0, fmt.Errorf("enumerate process threads: %w", err)
	}
	if threadID == 0 {
		return 0, errors.New("suspended process has no initial thread")
	}
	return threadID, nil
}

func (j *processJob) kill() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 || j.killed {
		return nil
	}
	r1, _, callErr := procTerminateJobObject.Call(uintptr(j.handle), 1)
	if r1 == 0 {
		return errnoErr(callErr)
	}
	j.killed = true
	return nil
}

func (j *processJob) close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.handle == 0 {
		return nil
	}
	handle := j.handle
	j.handle = 0
	var terminateErr error
	if !j.killed {
		r1, _, callErr := procTerminateJobObject.Call(uintptr(handle), 1)
		if r1 == 0 {
			terminateErr = errnoErr(callErr)
		}
	}
	waitErr := waitForEmptyJob(handle, 2*time.Second)
	closeErr := closeWinHandle(handle)
	return errors.Join(terminateErr, waitErr, closeErr)
}

func waitForEmptyJob(handle syscall.Handle, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		var accounting jobObjectBasicAccountingInformation
		r1, _, callErr := procQueryInformationJobObject.Call(
			uintptr(handle),
			uintptr(jobObjectBasicAccountingInfoClass),
			uintptr(unsafe.Pointer(&accounting)),
			unsafe.Sizeof(accounting),
			0,
		)
		runtime.KeepAlive(&accounting)
		if r1 == 0 {
			return fmt.Errorf("query job processes: %w", errnoErr(callErr))
		}
		if accounting.ActiveProcesses == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("wait for job cleanup: %d processes remain", accounting.ActiveProcesses)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
