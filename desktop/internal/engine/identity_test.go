// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"context"
	"errors"
	"fmt"
	"testing"

	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

func TestIdentityModeDecision(t *testing.T) {
	notIdentified := errors.New("the server did not identify this account")
	for _, tc := range []struct {
		name         string
		err          error
		readOnly     bool
		startFails   bool
		wantNotReady bool
	}{
		{"identified", nil, false, false, false},
		{"server did not identify", notIdentified, true, false, false},
		{"server not answering", fmt.Errorf("%w: boom", climount.ErrServerNotAnswering), false, true, true},
		{"cancelled", context.Canceled, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			readOnly, startErr := identityMode(tc.err)
			if readOnly != tc.readOnly || (startErr != nil) != tc.startFails || errors.Is(startErr, ErrServerNotAnswering) != tc.wantNotReady {
				t.Fatalf("readOnly=%v startErr=%v", readOnly, startErr)
			}
		})
	}
}
