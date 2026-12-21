// SPDX-License-Identifier: AGPL-3.0-or-later

package releasekeys

import (
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/release/releasetest"
)

func TestDesktopKeysEmptyFile(t *testing.T) {
	keys, err := desktopKeys([]byte("# no desktop key yet\n"))
	if err != nil || keys != nil {
		t.Fatalf("desktopKeys = %v, %v; want nil, nil", keys, err)
	}
	got, err := DesktopKeys()
	if err != nil || got != nil {
		t.Fatalf("DesktopKeys = %v, %v; want nil, nil for the committed empty keys.pub", got, err)
	}
}

func TestDesktopKeysOneKey(t *testing.T) {
	k := releasetest.NewKey(t)
	keys, err := desktopKeys([]byte("# a desktop key\n" + k.Line()))
	if err != nil {
		t.Fatal(err)
	}
	if len(keys) != 1 {
		t.Fatalf("desktopKeys returned %d keys, want 1", len(keys))
	}
}

func TestDesktopKeysRefusesAnInvalidLine(t *testing.T) {
	if _, err := desktopKeys([]byte("ssh-rsa AAAA\n")); err == nil {
		t.Fatal("desktopKeys accepted an invalid key line")
	} else if !strings.Contains(err.Error(), "release/keys.pub") {
		t.Errorf("error = %q, want it to name release/keys.pub", err)
	}
}
