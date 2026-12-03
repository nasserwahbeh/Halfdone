package app

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const killedExitCode = 1

// processGroup is a job object that holds the app and its children, and kills them all if halfdone itself dies.
type processGroup windows.Handle

// startInGroup starts the process suspended so that it cannot create children before it belongs to the job.
func startInGroup(command *exec.Cmd) (processGroup, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, fmt.Errorf("create job object: %w", err)
	}

	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{
		BasicLimitInformation: windows.JOBOBJECT_BASIC_LIMIT_INFORMATION{
			LimitFlags: windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE,
		},
	}

	if _, err := windows.SetInformationJobObject(
		job,
		windows.JobObjectExtendedLimitInformation,
		uintptr(unsafe.Pointer(&limits)),
		uint32(unsafe.Sizeof(limits)),
	); err != nil {
		return 0, errors.Join(fmt.Errorf("configure job object: %w", err), windows.CloseHandle(job))
	}

	command.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_SUSPENDED}

	if err := command.Start(); err != nil {
		return 0, errors.Join(err, windows.CloseHandle(job))
	}

	if err := adoptSuspended(job, uint32(command.Process.Pid)); err != nil {
		return 0, errors.Join(err, command.Process.Kill(), windows.CloseHandle(job))
	}

	return processGroup(job), nil
}

func (g processGroup) kill() error {
	job := windows.Handle(g)

	return errors.Join(windows.TerminateJobObject(job, killedExitCode), windows.CloseHandle(job))
}

func adoptSuspended(job windows.Handle, processID uint32) error {
	process, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, processID)
	if err != nil {
		return fmt.Errorf("open process: %w", err)
	}
	defer func() { _ = windows.CloseHandle(process) }()

	if err := windows.AssignProcessToJobObject(job, process); err != nil {
		return fmt.Errorf("assign process to job object: %w", err)
	}

	return resumeThreads(processID)
}

func resumeThreads(processID uint32) error {
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPTHREAD, 0)
	if err != nil {
		return fmt.Errorf("list threads: %w", err)
	}
	defer func() { _ = windows.CloseHandle(snapshot) }()

	entry := windows.ThreadEntry32{Size: uint32(unsafe.Sizeof(windows.ThreadEntry32{}))}

	for err = windows.Thread32First(snapshot, &entry); err == nil; err = windows.Thread32Next(snapshot, &entry) {
		if entry.OwnerProcessID != processID {
			continue
		}

		if err := resumeThread(entry.ThreadID); err != nil {
			return err
		}
	}

	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return fmt.Errorf("list threads: %w", err)
	}

	return nil
}

func resumeThread(threadID uint32) error {
	thread, err := windows.OpenThread(windows.THREAD_SUSPEND_RESUME, false, threadID)
	if err != nil {
		return fmt.Errorf("open thread: %w", err)
	}
	defer func() { _ = windows.CloseHandle(thread) }()

	if _, err := windows.ResumeThread(thread); err != nil {
		return fmt.Errorf("resume thread: %w", err)
	}

	return nil
}
