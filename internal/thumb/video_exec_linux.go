// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"errors"
	"fmt"
	"os/exec"

	"golang.org/x/sys/unix"
)

// runVideoCommand installs the address-space cap immediately after exec. shortcut: the limit lands just after start, before ffmpeg has done real work; a re-exec step would close the gap.
func runVideoCommand(cmd *exec.Cmd, memory int64) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	limit := &unix.Rlimit{Cur: uint64(memory), Max: uint64(memory)}
	if err := unix.Prlimit(cmd.Process.Pid, unix.RLIMIT_AS, limit, nil); err != nil && !errors.Is(err, unix.ESRCH) {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fmt.Errorf("set codec address-space limit: %w", err)
	}
	return cmd.Wait()
}
