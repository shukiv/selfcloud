// SPDX-License-Identifier: AGPL-3.0-or-later

// Package releasetest makes signed client releases for tests: keys made in memory at run time, SSHSIG signatures in the
// form `ssh-keygen -Y sign` writes, and release SHA256SUMS files. No private key is ever written to disk.
package releasetest

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

// Commit is a commit id for test releases.
const Commit = "0123456789abcdef0123456789abcdef01234567"

// Key is a release key made in memory.
type Key struct {
	Signer ssh.Signer
	Public ssh.PublicKey
}

// NewKey makes an ssh-ed25519 key.
func NewKey(t testing.TB) Key {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return Key{Signer: s, Public: s.PublicKey()}
}

// Line is the key as one authorized_keys line, with its newline.
func (k Key) Line() string { return string(ssh.MarshalAuthorizedKey(k.Public)) }

// Options change one part of a signature, for the tests that must see it refused. The zero value signs normally under
// the client namespace with sha512.
type Options struct {
	Namespace    string // "" is the client namespace
	Reserved     string
	Hash         string // "" is sha512
	Version      uint32 // 0 is 1
	Trailing     []byte // bytes after the SSHSIG fields
	SigTrailing  []byte // bytes after the fields of the inner signature
	BadSignature bool   // one bit of the signature flipped
}

func sshString(s []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(s)))
	return append(out, s...)
}

// Sign signs message with signer as `ssh-keygen -Y sign` does and returns the armored signature.
func Sign(t testing.TB, signer ssh.Signer, message []byte, o Options) []byte {
	t.Helper()
	ns := o.Namespace
	if ns == "" {
		ns = "selfcloud-release"
	}
	hash := o.Hash
	if hash == "" {
		hash = "sha512"
	}
	version := o.Version
	if version == 0 {
		version = 1
	}
	var digest []byte
	if hash == "sha256" {
		h := sha256.Sum256(message)
		digest = h[:]
	} else {
		h := sha512.Sum512(message)
		digest = h[:]
	}
	signed := []byte("SSHSIG")
	signed = append(signed, sshString([]byte(ns))...)
	signed = append(signed, sshString([]byte(o.Reserved))...)
	signed = append(signed, sshString([]byte(hash))...)
	signed = append(signed, sshString(digest)...)
	sig, err := signer.Sign(rand.Reader, signed)
	if err != nil {
		t.Fatal(err)
	}
	raw := append([]byte{}, sig.Blob...)
	if o.BadSignature {
		raw[0] ^= 1
	}
	inner := append(sshString([]byte(sig.Format)), sshString(raw)...)
	inner = append(inner, o.SigTrailing...)

	blob := []byte("SSHSIG")
	blob = binary.BigEndian.AppendUint32(blob, version)
	blob = append(blob, sshString(signer.PublicKey().Marshal())...)
	blob = append(blob, sshString([]byte(ns))...)
	blob = append(blob, sshString([]byte(o.Reserved))...)
	blob = append(blob, sshString([]byte(hash))...)
	blob = append(blob, sshString(inner)...)
	blob = append(blob, o.Trailing...)
	return Armor(blob)
}

// Armor wraps an SSHSIG blob in the armor `ssh-keygen` writes, 70 base64 characters a line.
func Armor(blob []byte) []byte {
	enc := base64.StdEncoding.EncodeToString(blob)
	var b strings.Builder
	b.WriteString("-----BEGIN SSH SIGNATURE-----\n")
	for len(enc) > 70 {
		b.WriteString(enc[:70] + "\n")
		enc = enc[70:]
	}
	b.WriteString(enc + "\n")
	b.WriteString("-----END SSH SIGNATURE-----\n")
	return []byte(b.String())
}

// Hash is the SHA-256 hex of b.
func Hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// Sums is a release's SHA256SUMS for release n of the two clients.
func Sums(n int, amd64, arm64 []byte) []byte {
	return []byte(fmt.Sprintf("# selfcloud client release %d commit %s\n%s  selfcloud_linux_amd64\n%s  selfcloud_linux_arm64\n",
		n, Commit, Hash(amd64), Hash(arm64)))
}
