//go:build !linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import "errors"

// Server is a mounted read-only tree. Other than Linux cannot mount FUSE here, but the commands still build.
type Server struct{}

// MountFUSE reports that mounting needs Linux.
func MountFUSE(*FS, string) (*Server, error) {
	return nil, errors.New("selfcloud mount needs Linux")
}

// Wait waits for the mount to end.
func (*Server) Wait() {}

// Unmount unmounts the tree.
func (*Server) Unmount() error { return nil }
