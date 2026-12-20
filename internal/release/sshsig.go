// SPDX-License-Identifier: AGPL-3.0-or-later

// Package release checks signed client releases (decision 281): a SHA256SUMS file signed with `ssh-keygen -Y sign`,
// whose signing key must be one of the keys this program was built with.
package release

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"strings"

	"golang.org/x/crypto/ssh"
)

const (
	armorBegin = "-----BEGIN SSH SIGNATURE-----\n"
	armorEnd   = "-----END SSH SIGNATURE-----"
	sigMagic   = "SSHSIG"
	sigVersion = 1
)

// reader takes the fields of an SSH wire-format blob, each length checked against what is left.
type reader struct {
	b   []byte
	bad bool
}

func (r *reader) uint32() uint32 {
	if r.bad || len(r.b) < 4 {
		r.bad = true
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *reader) string() []byte {
	n := r.uint32()
	if r.bad || uint64(n) > uint64(len(r.b)) {
		r.bad = true
		return nil
	}
	s := r.b[:n]
	r.b = r.b[n:]
	return s
}

// done reports whether every field was read and nothing is left over.
func (r *reader) done() bool { return !r.bad && len(r.b) == 0 }

// sshString is s in the SSH wire format: its length, then its bytes.
func sshString(s []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(s)))
	return append(out, s...)
}

// dearmor returns the SSHSIG blob of an armored signature as `ssh-keygen -Y sign` writes it: the BEGIN line, base64 lines,
// the END line and an optional final newline. Anything else is refused.
func dearmor(armored []byte) ([]byte, error) {
	text := string(armored)
	if !strings.HasPrefix(text, armorBegin) {
		return nil, errors.New("the signature is not an armored SSH signature")
	}
	text = strings.TrimPrefix(text, armorBegin)
	text = strings.TrimSuffix(text, "\n")
	if !strings.HasSuffix(text, "\n"+armorEnd) {
		return nil, errors.New("the signature's armor is not closed")
	}
	body := strings.TrimSuffix(text, "\n"+armorEnd)
	if strings.Contains(body, "\r") || strings.Contains(body, "\n\n") {
		return nil, errors.New("the signature's armor is malformed")
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(strings.ReplaceAll(body, "\n", ""))
	if err != nil || len(blob) == 0 {
		return nil, errors.New("the signature is not valid base64")
	}
	return blob, nil
}

// VerifySSHSIG checks an armored OpenSSH signature (PROTOCOL.sshsig) of message under namespace. The signing key must be
// ssh-ed25519 and equal one of keys; that key is returned.
func VerifySSHSIG(message, armored []byte, namespace string, keys []ssh.PublicKey) (ssh.PublicKey, error) {
	if len(keys) == 0 {
		return nil, errors.New("no release key to check the signature with")
	}
	blob, err := dearmor(armored)
	if err != nil {
		return nil, err
	}
	if !bytes.HasPrefix(blob, []byte(sigMagic)) {
		return nil, errors.New("the signature is not an SSHSIG signature")
	}
	r := &reader{b: blob[len(sigMagic):]}
	version := r.uint32()
	pubBlob := r.string()
	ns := r.string()
	reserved := r.string()
	hashAlg := r.string()
	sigBlob := r.string()
	if !r.done() {
		return nil, errors.New("the signature is malformed")
	}
	if version != sigVersion {
		return nil, errors.New("the signature's version is not 1")
	}
	if string(ns) != namespace {
		return nil, errors.New("the signature is for another purpose (namespace)")
	}
	if len(reserved) != 0 {
		return nil, errors.New("the signature's reserved field is not empty")
	}
	var digest []byte
	switch string(hashAlg) {
	case "sha512":
		h := sha512.Sum512(message)
		digest = h[:]
	case "sha256":
		h := sha256.Sum256(message)
		digest = h[:]
	default:
		return nil, errors.New("the signature uses a hash other than sha512 or sha256")
	}
	pub, err := ssh.ParsePublicKey(pubBlob)
	if err != nil {
		return nil, errors.New("the signature's key is malformed")
	}
	if pub.Type() != ssh.KeyAlgoED25519 {
		return nil, errors.New("the signature's key is not ssh-ed25519")
	}
	var trusted ssh.PublicKey
	for _, k := range keys {
		if k != nil && k.Type() == ssh.KeyAlgoED25519 && bytes.Equal(k.Marshal(), pubBlob) {
			trusted = k
			break
		}
	}
	if trusted == nil {
		return nil, errors.New("the signature is by a key this program does not trust")
	}
	sr := &reader{b: sigBlob}
	format := sr.string()
	raw := sr.string()
	if !sr.done() {
		return nil, errors.New("the signature is malformed")
	}
	if string(format) != ssh.KeyAlgoED25519 || len(raw) != ed25519.SignatureSize {
		return nil, errors.New("the signature is not an ssh-ed25519 signature")
	}
	ck, ok := trusted.(ssh.CryptoPublicKey)
	if !ok {
		return nil, errors.New("the release key cannot check signatures")
	}
	edKey, ok := ck.CryptoPublicKey().(ed25519.PublicKey)
	if !ok || len(edKey) != ed25519.PublicKeySize {
		return nil, errors.New("the release key cannot check signatures")
	}
	signed := []byte(sigMagic)
	signed = append(signed, sshString([]byte(namespace))...)
	signed = append(signed, sshString(reserved)...)
	signed = append(signed, sshString(hashAlg)...)
	signed = append(signed, sshString(digest)...)
	if !ed25519.Verify(edKey, signed, raw) {
		return nil, errors.New("the signature does not match the file")
	}
	return trusted, nil
}
