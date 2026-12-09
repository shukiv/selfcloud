// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package derived

import (
	"os/exec"
	"testing"

	"golang.org/x/sys/unix"
)

func setChildSubreaper(t *testing.T) {
	t.Helper()
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Skipf("cannot become a child subreaper: %v", err)
	}
	t.Cleanup(func() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0) })
}

func TestReapChildGroupReapsOrphanedGrandchild(t *testing.T) {
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		t.Skipf("cannot become a child subreaper: %v", err)
	}
	defer func() { _ = unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 0, 0, 0, 0) }()
	cmd := exec.Command("/bin/sh", "-c", "/bin/sleep 30 >/dev/null 2>&1 & exit 0")
	cmd.SysProcAttr = childAttr()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pgid := cmd.Process.Pid
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	_ = killChildGroup(cmd)
	reapChildGroup(pgid)
	var status unix.WaitStatus
	if pid, err := unix.Wait4(-pgid, &status, unix.WNOHANG, nil); err != unix.ECHILD {
		t.Fatalf("Wait4 after reaping returned pid %d, err %v; want ECHILD", pid, err)
	}
}
