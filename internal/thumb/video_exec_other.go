// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package thumb

import (
	"os/exec"
)

func runVideoCommand(cmd *exec.Cmd, _ int64, _ string) error { return cmd.Run() }
func isCodecStartError(error) bool                           { return false }
