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
}
type Running interface {
	Stop(context.Context) error
	State() State
}
type State struct {
	Mounted bool
	Err     string
}
type Unavailable struct{}

func (Unavailable) Available() (bool, string) { return false, "mounting" }
func (Unavailable) Start(context.Context, config.Mount, string, string) (Running, error) {
	return nil, errors.New("mounting comes in a later version")
}
