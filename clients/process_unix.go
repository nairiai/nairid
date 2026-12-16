//go:build !windows

package clients

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

// A cancelled run gets the same treatment as a Ctrl-C in a terminal: SIGINT lets
// the CLI end its turn and save its session, and only a CLI that ignores that is
// terminated, then killed. Variables so tests can shorten the waits.
var (
	stopGraceAfterInterrupt = 10 * time.Second
	stopGraceAfterTerm      = 20 * time.Second
)

// The command gets its own process group so signals reach every child (sudo → bash → node → cli).
func configureProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return stopProcessGroup(cmd.Process.Pid)
	}
	cmd.WaitDelay = WaitDelayAfterCancel
}

func stopProcessGroup(pid int) error {
	if err := syscall.Kill(-pid, syscall.SIGINT); err != nil {
		return err
	}
	graceAfterInterrupt, graceAfterTerm := stopGraceAfterInterrupt, stopGraceAfterTerm
	go func() {
		time.Sleep(graceAfterInterrupt)
		if !groupAlive(pid) {
			return
		}
		_ = syscall.Kill(-pid, syscall.SIGTERM)
		time.Sleep(graceAfterTerm)
		if !groupAlive(pid) {
			return
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}()
	return nil
}

func groupAlive(pid int) bool {
	return syscall.Kill(-pid, 0) == nil
}

func terminateProcessTree(process *os.Process) error {
	return signalProcessTree(process, syscall.SIGTERM)
}

func killProcessTree(process *os.Process) error {
	return signalProcessTree(process, syscall.SIGKILL)
}

// Agent CLIs lead their own process group; a command started without one gets the signal alone.
func signalProcessTree(process *os.Process, sig syscall.Signal) error {
	if err := syscall.Kill(-process.Pid, sig); err == nil {
		return nil
	}
	return process.Signal(sig)
}

// A hung fetch has no state to save, so cancel kills its whole group immediately. WaitDelay
// bounds how long a descendant can hold the output pipes open before Go closes them itself.
func configureFetchProcessGroup(cmd *exec.Cmd, waitDelay time.Duration) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = waitDelay
}
