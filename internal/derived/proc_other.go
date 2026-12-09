// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux && !windows

package derived

import "syscall"

import "os/exec"

// childAttr is how the child is started. Only Linux has Pdeathsig; elsewhere the child is in its own process group.
func childAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

func JobChildAttr() *syscall.SysProcAttr      { return childAttr() }
func KillJobProcessGroup(cmd *exec.Cmd) error { return killChildGroup(cmd) }
func ReapJobProcessGroup(pgid int)            { reapChildGroup(pgid) }

func killChildGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }
func reapChildGroup(int)                 {}
