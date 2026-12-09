// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package derived

import (
	"errors"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// childAttr is how the child is started. Pdeathsig kills the child when the server's thread that started it
// dies, so a child cannot outlive a server that crashed. Setpgid puts it in its own process group, so a Ctrl-C or
// a group signal sent to the server's terminal does not reach it first; the server stops it, not the terminal.
func childAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL, Setpgid: true}
}

// JobChildAttr returns the process attributes used for a derived child.
func JobChildAttr() *syscall.SysProcAttr { return childAttr() }

// KillJobProcessGroup stops a derived child and its same-group descendants.
func KillJobProcessGroup(cmd *exec.Cmd) error { return killChildGroup(cmd) }

// ReapJobProcessGroup reaps dead descendants left by a derived child.
func ReapJobProcessGroup(pgid int) { reapChildGroup(pgid) }

func reapChildGroup(pgid int) {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		var status unix.WaitStatus
		_, err := unix.Wait4(-pgid, &status, unix.WNOHANG, nil)
		if errors.Is(err, unix.ECHILD) {
			return
		}
		if err != nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func killChildGroup(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}
