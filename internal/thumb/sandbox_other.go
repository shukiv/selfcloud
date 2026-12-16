// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !linux

package thumb

import "errors"
import "syscall"

var errNoLandlock = errors.New("landlock is not available")

// LandlockABI is 0 off Linux: there is no Landlock.
func LandlockABI() int { return 0 }

// setNoNewPrivs and restrictFiles refuse off Linux. The decoder runs only where applyLimits enforces its limits, which
// is Linux only, so these are not reached.
func setNoNewPrivs() error             { return errors.New("the decoder sandbox is Linux only") }
func setDumpable(bool) error           { return errors.New("the decoder sandbox is Linux only") }
func isNamespaceStartError(error) bool { return false }

func restrictFiles() (int, error)               { return 0, errors.New("the decoder sandbox is Linux only") }
func restrictVideoFiles(...string) (int, error) { return 0, errNoLandlock }
func lowerNice() error                          { return errors.New("the decoder sandbox is Linux only") }
func lowerMediaPriority() error                 { return errors.New("the decoder sandbox is Linux only") }
func closeVideoFDsOnExec() error                { return nil }
func installVideoSeccomp() error                { return errNoLandlock }
func videoChildAttr(bool) *syscall.SysProcAttr  { return &syscall.SysProcAttr{} }
