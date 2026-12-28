// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"errors"
	"fmt"

	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

// ErrServerNotAnswering fails a mount start while the server gives no usable answer to the identity lookup
// (unreachable, 429 or 5xx). The service retries the mount when the server answers; nothing mounts read-only.
var ErrServerNotAnswering = errors.New("serverNotAnswering")

// identityMode decides how a mount starts after the identity lookup. A definite "the server did not identify this
// account" answer mounts read-only; a lookup that got no answer fails the start instead, so a drive never stays
// read-only for a whole session because the network was not up yet.
func identityMode(err error) (readOnly bool, startErr error) {
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return false, err
	case errors.Is(err, climount.ErrServerNotAnswering):
		return false, fmt.Errorf("%w: %v", ErrServerNotAnswering, err)
	}
	return true, nil
}
