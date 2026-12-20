// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build releasekeys

package releasekeys

import (
	_ "embed"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/version"
)

//go:embed keys.pub
var keysPub []byte

var keys []ssh.PublicKey

// init refuses to start a release build without a valid key and release number.
func init() {
	k, err := parse(keysPub)
	if err != nil {
		panic("selfcloud: " + err.Error())
	}
	if version.ReleaseNumber() == 0 {
		panic("selfcloud: missing or invalid release number: set version.Release to a number from 1 to 999999 with -X")
	}
	keys = k
}

// Keys are the release keys this program trusts.
func Keys() []ssh.PublicKey { return keys }
