// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/release"
	releasekeys "github.com/shukiv/selfcloud/release"
)

const releaseHelp = `Usage of selfcloud release:

  release verify DIR [--keys FILE] [--number N]
                                 check a signed client release set in DIR: SHA256SUMS, SHA256SUMS.sig and both
                                 clients, with the keys built into this program or the keys in FILE; with --number,
                                 the set must be release N. It prints "release N commit COMMIT", or the reason and
                                 exits 5. It reads only DIR: no server, no sign-in.
  release verify DIR [--keys FILE] --desktop X.Y.Z
                                 check a signed desktop release set in DIR: SHA256SUMS and SHA256SUMS.sig only,
                                 with the same keys; the set must be desktop release X.Y.Z. It prints
                                 "desktop release X.Y.Z commit COMMIT", or the reason and exits 5.
`

// maxKeysFile bounds a --keys file.
const maxKeysFile = 64 << 10

var (
	releaseNumberArg  = regexp.MustCompile(`^[1-9][0-9]{0,5}$`)
	desktopVersionArg = regexp.MustCompile(`^(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})$`)
)

// releaseCommand is `selfcloud release verify DIR`, a local check of a signed client release set (decision 281).
func releaseCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		if len(args) == 0 {
			fmt.Fprint(stderr, releaseHelp)
			return exitcode.Usage
		}
		fmt.Fprint(stdout, releaseHelp)
		return exitcode.OK
	}
	if args[0] != "verify" {
		fmt.Fprintln(stderr, "selfcloud release: the only form is release verify DIR [--keys FILE] [--number N] [--desktop X.Y.Z]")
		return exitcode.Usage
	}
	fs := conn.NewFlagSet("release verify")
	keysFile := fs.String("keys", "", "check with the ssh-ed25519 keys in `FILE` instead of the built-in keys")
	number := fs.String("number", "", "require the set to be release `N`")
	desktop := fs.String("desktop", "", "check the set as desktop release `X.Y.Z`")
	pos, err := conn.Parse(fs, args[1:], stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitcode.OK
		}
		fmt.Fprintf(stderr, "selfcloud %s\n", output.Clean(err.Error()))
		return exitcode.Usage
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "selfcloud release verify: give one directory: release verify DIR")
		return exitcode.Usage
	}
	if *desktop != "" && *number != "" {
		fmt.Fprintln(stderr, "selfcloud release verify: --desktop and --number cannot be used together")
		return exitcode.Usage
	}
	if *desktop != "" {
		if !desktopVersionArg.MatchString(*desktop) {
			fmt.Fprintln(stderr, "selfcloud release verify: --desktop must be a version X.Y.Z, such as 1.2.3")
			return exitcode.Usage
		}
		rel, err := verifyDesktopDir(pos[0], *keysFile, *desktop)
		if err != nil {
			fmt.Fprintf(stderr, "selfcloud release verify: %s\n", output.Clean(err.Error()))
			return exitcode.CheckFailed
		}
		fmt.Fprintf(stdout, "desktop release %s commit %s\n", rel.Version, rel.Commit)
		return exitcode.OK
	}
	want := 0
	if *number != "" {
		if !releaseNumberArg.MatchString(*number) {
			fmt.Fprintln(stderr, "selfcloud release verify: --number must be a release number from 1 to 999999")
			return exitcode.Usage
		}
		want, _ = strconv.Atoi(*number)
	}
	rel, err := verifyReleaseDir(pos[0], *keysFile, want)
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud release verify: %s\n", output.Clean(err.Error()))
		return exitcode.CheckFailed
	}
	fmt.Fprintf(stdout, "release %d commit %s\n", rel.Number, rel.Commit)
	return exitcode.OK
}

// releaseKeys reads the keys file, or returns the keys built into this program. A program with no built-in key and no
// file is refused, so a keyless build never passes a set.
func releaseKeys(keysFile string) ([]ssh.PublicKey, error) {
	if keysFile == "" {
		keys := releasekeys.Keys()
		if len(keys) == 0 {
			return nil, errors.New("this program has no release key built in: give --keys FILE")
		}
		return keys, nil
	}
	b, err := readBounded(keysFile, maxKeysFile)
	if err != nil {
		return nil, fmt.Errorf("the keys file: %w", err)
	}
	keys, err := release.ParseKeys(b)
	if err != nil {
		return nil, err
	}
	if len(keys) == 0 {
		return nil, errors.New("the keys file holds no key")
	}
	return keys, nil
}

// verifyDesktopDir checks a desktop release set with the keys in keysFile, or the built-in keys when it is "", and that
// it is version want. It reads only SHA256SUMS and SHA256SUMS.sig: a desktop release hosts no package.
func verifyDesktopDir(dir, keysFile, want string) (release.DesktopRelease, error) {
	keys, err := releaseKeys(keysFile)
	if err != nil {
		return release.DesktopRelease{}, err
	}
	sums, err := readBounded(filepath.Join(dir, "SHA256SUMS"), release.MaxSums)
	if err != nil {
		return release.DesktopRelease{}, fmt.Errorf("SHA256SUMS: %w", err)
	}
	sig, err := readBounded(filepath.Join(dir, "SHA256SUMS.sig"), release.MaxSig)
	if err != nil {
		return release.DesktopRelease{}, fmt.Errorf("SHA256SUMS.sig: %w", err)
	}
	rel, err := release.VerifyDesktop(sums, sig, keys)
	if err != nil {
		return release.DesktopRelease{}, err
	}
	if rel.Version != want {
		return release.DesktopRelease{}, fmt.Errorf("the set is desktop release %s, not desktop release %s", rel.Version, want)
	}
	return rel, nil
}

// verifyReleaseDir checks the set in dir with the keys in keysFile, or the built-in keys when it is "", and, when want
// is not 0, that it is release want.
func verifyReleaseDir(dir, keysFile string, want int) (release.Release, error) {
	keys, err := releaseKeys(keysFile)
	if err != nil {
		return release.Release{}, err
	}
	sums, err := readBounded(filepath.Join(dir, "SHA256SUMS"), release.MaxSums)
	if err != nil {
		return release.Release{}, fmt.Errorf("SHA256SUMS: %w", err)
	}
	sig, err := readBounded(filepath.Join(dir, "SHA256SUMS.sig"), release.MaxSig)
	if err != nil {
		return release.Release{}, fmt.Errorf("SHA256SUMS.sig: %w", err)
	}
	rel, err := release.Verify(sums, sig, keys)
	if err != nil {
		return release.Release{}, err
	}
	_, hashes, err := release.ParseSums(sums)
	if err != nil {
		return release.Release{}, err
	}
	for _, name := range release.ClientNames {
		got, err := hashRegular(filepath.Join(dir, name))
		if err != nil {
			return release.Release{}, fmt.Errorf("%s: %w", name, err)
		}
		if got != hashes[name] {
			return release.Release{}, fmt.Errorf("%s does not match its line in SHA256SUMS", name)
		}
	}
	if want != 0 && rel.Number != want {
		return release.Release{}, fmt.Errorf("the set is release %d, not release %d", rel.Number, want)
	}
	return rel, nil
}

// openRegular opens path and refuses anything but a regular file. It uses Lstat, so a symbolic link is refused even
// when it names a regular file.
func openRegular(path string) (*os.File, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() || !os.SameFile(info, st) {
		f.Close()
		return nil, errors.New("not a regular file")
	}
	return f, nil
}

// readBounded reads a regular file of at most limit bytes.
func readBounded(path string, limit int64) ([]byte, error) {
	f, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("longer than %d bytes", limit)
	}
	return b, nil
}

// hashRegular is the SHA-256 hex of a regular file.
func hashRegular(path string) (string, error) {
	f, err := openRegular(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
