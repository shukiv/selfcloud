// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build windows

package derived

import "syscall"

import "os/exec"

// childAttr is how the child is started. Windows has no process groups in this sense, and its thumbnails are refused
// anyway (thumb.Supported is false there), so the attributes are empty.
func childAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{}
}

func JobChildAttr() *syscall.SysProcAttr      { return childAttr() }
func KillJobProcessGroup(cmd *exec.Cmd) error { return killChildGroup(cmd) }
func ReapJobProcessGroup(pgid int)            { reapChildGroup(pgid) }

func killChildGroup(cmd *exec.Cmd) error { return cmd.Process.Kill() }
func reapChildGroup(int)                 {}
