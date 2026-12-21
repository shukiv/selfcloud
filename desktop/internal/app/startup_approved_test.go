// SPDX-License-Identifier: AGPL-3.0-or-later

package app

import "testing"

func TestApprovedDisabled(t *testing.T) {
	tests := []struct {
		name string
		data []byte
		want bool
	}{
		{"nil", nil, false},
		{"empty", []byte{}, false},
		{"enabled", []byte{0x02, 0x00, 0x00, 0x00}, false},
		{"disabled", []byte{0x03, 0x00, 0x00, 0x00}, true},
		{"bit one only", []byte{0x06}, false},
		{"low and bit one", []byte{0x07}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := approvedDisabled(tt.data); got != tt.want {
				t.Errorf("approvedDisabled(%v) = %v; want %v", tt.data, got, tt.want)
			}
		})
	}
}
