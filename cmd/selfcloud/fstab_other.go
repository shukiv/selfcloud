//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"fmt"
	"io"
)

func fstabMount(_ []string, _ io.Writer, stderr io.Writer) int {
	fmt.Fprintln(stderr, "selfcloud: fstab mounts are supported on Linux only")
	return 1
}

func mountReadyAndLog() error { return fmt.Errorf("detached FUSE mounts are supported on Linux only") }

func appendMountLogLine(string) error {
	return fmt.Errorf("detached FUSE mounts are supported on Linux only")
}
