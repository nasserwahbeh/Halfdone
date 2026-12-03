//go:build unix

package app

import (
	"errors"
	"os/exec"
	"syscall"
)

// processGroup is the id of a process group that holds the app and its children.
type processGroup int

func startInGroup(command *exec.Cmd) (processGroup, error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	if err := command.Start(); err != nil {
		return 0, err
	}

	return processGroup(command.Process.Pid), nil
}

func (g processGroup) kill() error {
	if err := syscall.Kill(-int(g), syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		return err
	}

	return nil
}
