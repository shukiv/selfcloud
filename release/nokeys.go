// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build !releasekeys

package releasekeys

import "golang.org/x/crypto/ssh"

// Keys are the release keys this program trusts: none, because it was built without the tag releasekeys.
func Keys() []ssh.PublicKey { return nil }
