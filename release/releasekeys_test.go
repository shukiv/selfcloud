// SPDX-License-Identifier: AGPL-3.0-or-later

package releasekeys

import (
	"os"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/release"
	"github.com/shukiv/selfcloud/internal/release/releasetest"
)

func TestKeysPubIsWellFormed(t *testing.T) {
	b, err := os.ReadFile("keys.pub")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := release.ParseKeys(b); err != nil {
		t.Fatalf("keys.pub: %v", err)
	}
}

func TestParseFailsClosed(t *testing.T) {
	if _, err := parse([]byte("# no key yet\n")); err == nil || !strings.Contains(err.Error(), "no release key") {
		t.Errorf("no key: err = %v, want a no release key error", err)
	}
	if _, err := parse([]byte("ssh-rsa AAAA\n")); err == nil {
		t.Error("an invalid line was accepted")
	}
	k := releasetest.NewKey(t)
	keys, err := parse([]byte("# key 1\n" + k.Line()))
	if err != nil || len(keys) != 1 {
		t.Errorf("one key: %v, %v", keys, err)
	}
}
