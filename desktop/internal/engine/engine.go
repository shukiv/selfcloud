// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"errors"
	"github.com/shukiv/selfcloud/desktop/internal/config"
)

// ErrStaleMount reports a mountpoint left behind by a process that ended.
// The user must explicitly clean it up before another mount can start.
var ErrStaleMount = errors.New("staleMount")

type Engine interface {
	Available() (bool, string)
	Start(context.Context, config.Mount, string, string) (Running, error)
	// Spooled counts the spooled files of a mount that still wait to be sent, running or not.
	Spooled(mountID string) (int, error)
}
type Running interface {
	Stop(context.Context) error
	State() State
	// Summary is State without the file list: counts only, no path building.
	Summary() State
}
type State struct {
	Mounted bool
	Err     string
	// ReadOnly is set when the server gave a definite answer that it does not identify the account: the drive mounted
	// read-only and keeps no spool.
	ReadOnly bool
	// Pending counts spooled files the server has not confirmed; Blocked is the part that needs the user.
	Pending int
	Blocked int
	// Files lists at most maxPendingFiles of them, blocked first, then by path.
	Files []PendingFile
	// Notes holds the last few note lines (conflict copies, failures), newest last.
	Notes []string
}

// PendingFile is one spooled file that has not reached the server.
type PendingFile struct {
	Path       string
	Size, Sent int64
	Reason     string
	Blocked    bool
}
type Unavailable struct{}

func (Unavailable) Available() (bool, string)   { return false, "mounting" }
func (Unavailable) Spooled(string) (int, error) { return 0, nil }
func (Unavailable) Start(context.Context, config.Mount, string, string) (Running, error) {
	return nil, errors.New("mounting comes in a later version")
}
