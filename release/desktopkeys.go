// SPDX-License-Identifier: AGPL-3.0-or-later

package releasekeys

import (
	_ "embed"
	"fmt"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/release"
)

//go:embed keys.pub
var desktopKeysPub []byte

// DesktopKeys are the public keys the desktop app trusts for a signed desktop release. Unlike Keys it carries no build
// tag: the desktop app checks updates in every build, and an empty file means it checks nothing. It is untagged on
// purpose, so the client's tagged code and its panics stay as they are.
func DesktopKeys() ([]ssh.PublicKey, error) {
	return desktopKeys(desktopKeysPub)
}

// desktopKeys parses a keys file for DesktopKeys; a file with no key gives nil, nil.
func desktopKeys(b []byte) ([]ssh.PublicKey, error) {
	keys, err := release.ParseKeys(b)
	if err != nil {
		return nil, fmt.Errorf("release/keys.pub: %w", err)
	}
	return keys, nil
}
