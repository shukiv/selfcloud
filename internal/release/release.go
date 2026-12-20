// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

const (
	// ClientNamespace is the SSHSIG namespace of a client release's SHA256SUMS.
	ClientNamespace = "selfcloud-release"
	// MaxSums bounds a release's SHA256SUMS.
	MaxSums = 4 << 10
	// MaxSig bounds a release's SHA256SUMS.sig.
	MaxSig = 8 << 10
	// maxKeys bounds the keys one program trusts.
	maxKeys = 16
)

// ClientNames are the two files a client release lists, each once.
var ClientNames = []string{"selfcloud_linux_amd64", "selfcloud_linux_arm64"}

// Release is what a signed SHA256SUMS states in its first line.
type Release struct {
	Number int
	Commit string
}

var (
	headerLine = regexp.MustCompile(`^# selfcloud client release ([1-9][0-9]{0,5}) commit ([0-9a-f]{40})$`)
	sumLine    = regexp.MustCompile(`^([0-9a-f]{64})  (selfcloud_linux_amd64|selfcloud_linux_arm64)$`)
)

// ParseSums reads a release's SHA256SUMS: the header line, then one line for each of the two client names. It returns
// the release and each name's hash. Any other shape is refused.
func ParseSums(sums []byte) (Release, map[string]string, error) {
	if len(sums) > MaxSums {
		return Release{}, nil, errors.New("the release's SHA256SUMS is too long")
	}
	if bytes.ContainsRune(sums, '\r') {
		return Release{}, nil, errors.New("the release's SHA256SUMS has a carriage return")
	}
	if !bytes.HasSuffix(sums, []byte("\n")) {
		return Release{}, nil, errors.New("the release's SHA256SUMS does not end with a newline")
	}
	lines := strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n")
	if len(lines) != 1+len(ClientNames) {
		return Release{}, nil, errors.New("the release's SHA256SUMS does not have exactly three lines")
	}
	m := headerLine.FindStringSubmatch(lines[0])
	if m == nil {
		return Release{}, nil, errors.New("the release's SHA256SUMS does not start with a release header")
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return Release{}, nil, errors.New("the release's number is not valid")
	}
	hashes := map[string]string{}
	for _, line := range lines[1:] {
		f := sumLine.FindStringSubmatch(line)
		if f == nil {
			return Release{}, nil, errors.New("the release's SHA256SUMS has a line that is not a client checksum")
		}
		if _, dup := hashes[f[2]]; dup {
			return Release{}, nil, errors.New("the release's SHA256SUMS lists a client twice")
		}
		hashes[f[2]] = f[1]
	}
	return Release{Number: n, Commit: m[2]}, hashes, nil
}

// Verify checks a client release: the signature must be a valid SSHSIG under ClientNamespace by one of keys, and sums
// must have the release's exact shape.
func Verify(sums, sig []byte, keys []ssh.PublicKey) (Release, error) {
	if len(sums) > MaxSums {
		return Release{}, errors.New("the release's SHA256SUMS is too long")
	}
	if len(sig) > MaxSig {
		return Release{}, errors.New("the release's signature is too long")
	}
	if _, err := VerifySSHSIG(sums, sig, ClientNamespace, keys); err != nil {
		return Release{}, err
	}
	rel, _, err := ParseSums(sums)
	return rel, err
}

// ParseKeys reads release public keys in the authorized_keys form: one "ssh-ed25519 BASE64 [comment]" a line, with
// blank lines and "#" comments skipped. Options, any other key type and more than 16 keys are refused.
func ParseKeys(b []byte) ([]ssh.PublicKey, error) {
	var keys []ssh.PublicKey
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if !strings.HasPrefix(line, ssh.KeyAlgoED25519+" ") {
			return nil, fmt.Errorf("release keys, line %d: not an ssh-ed25519 key", i+1)
		}
		k, _, options, rest, err := ssh.ParseAuthorizedKey([]byte(line))
		if err != nil || len(options) != 0 || len(rest) != 0 || k.Type() != ssh.KeyAlgoED25519 {
			return nil, fmt.Errorf("release keys, line %d: not a valid ssh-ed25519 key", i+1)
		}
		if len(keys) == maxKeys {
			return nil, fmt.Errorf("release keys: more than %d keys", maxKeys)
		}
		keys = append(keys, k)
	}
	return keys, nil
}
