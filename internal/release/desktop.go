// SPDX-License-Identifier: AGPL-3.0-or-later

package release

import (
	"bytes"
	"errors"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"
)

// DesktopNamespace is the SSHSIG namespace of a desktop release's SHA256SUMS. It is distinct from ClientNamespace, so a
// client signature never passes as a desktop one or the reverse.
const DesktopNamespace = "selfcloud-desktop-release"

// DesktopRelease is what a signed desktop SHA256SUMS states in its first line.
type DesktopRelease struct {
	Version string
	Commit  string
}

// DesktopNames are the four packages a desktop release lists, each once: the names desktop/scripts/package-*.sh write.
func DesktopNames(version string) []string {
	prefix := "selfcloud-desktop_" + version + "_"
	return []string{
		prefix + "linux_amd64.AppImage",
		prefix + "linux_amd64.deb",
		prefix + "windows_amd64.exe",
		prefix + "windows_amd64_setup.exe",
	}
}

var (
	desktopHeader = regexp.MustCompile(`^# selfcloud desktop release ((?:0|[1-9][0-9]{0,4})\.(?:0|[1-9][0-9]{0,4})\.(?:0|[1-9][0-9]{0,4})) commit ([0-9a-f]{40})$`)
	desktopSum    = regexp.MustCompile(`^([0-9a-f]{64})  (\S+)$`)
)

// ParseDesktopSums reads a desktop release's SHA256SUMS: the header line, then one line for each of the four package
// names of that version, in any order. It returns the release and each name's hash. Any other shape is refused.
func ParseDesktopSums(sums []byte) (DesktopRelease, map[string]string, error) {
	if len(sums) > MaxSums {
		return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS is too long")
	}
	if bytes.ContainsRune(sums, '\r') {
		return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS has a carriage return")
	}
	if !bytes.HasSuffix(sums, []byte("\n")) {
		return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS does not end with a newline")
	}
	lines := strings.Split(strings.TrimSuffix(string(sums), "\n"), "\n")
	if len(lines) != 1+len(DesktopNames("0.0.0")) {
		return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS does not have exactly five lines")
	}
	m := desktopHeader.FindStringSubmatch(lines[0])
	if m == nil {
		return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS does not start with a desktop release header")
	}
	version, commit := m[1], m[2]
	// Windows version fields are 16-bit.
	for _, part := range strings.Split(version, ".") {
		n, err := strconv.Atoi(part)
		if err != nil || n > 65535 {
			return DesktopRelease{}, nil, errors.New("the desktop release's version has a number above 65535")
		}
	}
	names := map[string]bool{}
	for _, name := range DesktopNames(version) {
		names[name] = true
	}
	hashes := map[string]string{}
	for _, line := range lines[1:] {
		f := desktopSum.FindStringSubmatch(line)
		if f == nil {
			return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS has a line that is not a desktop checksum")
		}
		if !names[f[2]] {
			return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS lists a name that is not one of this version's packages")
		}
		if _, dup := hashes[f[2]]; dup {
			return DesktopRelease{}, nil, errors.New("the desktop release's SHA256SUMS lists a package twice")
		}
		hashes[f[2]] = f[1]
	}
	return DesktopRelease{Version: version, Commit: commit}, hashes, nil
}

// VerifyDesktop checks a desktop release: the signature must be a valid SSHSIG under DesktopNamespace by one of keys, and
// sums must have the release's exact shape. It never reads a package: the server hosts only the two files.
func VerifyDesktop(sums, sig []byte, keys []ssh.PublicKey) (DesktopRelease, error) {
	if len(sums) > MaxSums {
		return DesktopRelease{}, errors.New("the release's SHA256SUMS is too long")
	}
	if len(sig) > MaxSig {
		return DesktopRelease{}, errors.New("the release's signature is too long")
	}
	if _, err := VerifySSHSIG(sums, sig, DesktopNamespace, keys); err != nil {
		return DesktopRelease{}, err
	}
	rel, _, err := ParseDesktopSums(sums)
	return rel, err
}
