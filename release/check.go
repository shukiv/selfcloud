// SPDX-License-Identifier: AGPL-3.0-or-later

// Package releasekeys holds the public keys a release build trusts for signed client releases (decision 281). The keys
// are in keys.pub and are compiled in only with the build tag releasekeys; a build without it carries none.
package releasekeys

import (
	"errors"
	"fmt"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/release"
)

// parse reads keys.pub for a release build. No key, or any line that is not a valid key, is an error: a release build
// must not run without a way to check what it installs.
func parse(b []byte) ([]ssh.PublicKey, error) {
	keys, err := release.ParseKeys(b)
	if err != nil {
		return nil, fmt.Errorf("release/keys.pub: %w", err)
	}
	if len(keys) == 0 {
		return nil, errors.New("no release key: release/keys.pub holds no key, so this release build cannot check updates")
	}
	return keys, nil
}
