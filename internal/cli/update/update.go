// SPDX-License-Identifier: AGPL-3.0-or-later

// Package update is `selfcloud update`: it replaces this program with the client the server offers at /cli. It also
// runs the daily notice that says when a newer client is available.
package update

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/release"
	"github.com/shukiv/selfcloud/internal/version"
	releasekeys "github.com/shukiv/selfcloud/release"
)

const (
	// maxSumsBytes bounds the server's checksum list.
	maxSumsBytes = 64 << 10
	// maxClientBytes bounds the downloaded client.
	maxClientBytes = 512 << 20
	// downloadStall is the longest a client download may go without a byte moving.
	downloadStall = 30 * time.Second
	// trialLimit bounds the run that shows the downloaded client works.
	trialLimit = 10 * time.Second
)

// goos and goarch are the platform the command runs on. Tests replace them.
var (
	goos   = runtime.GOOS
	goarch = runtime.GOARCH
)

// executable returns the path of this program. Tests replace it.
var executable = os.Executable

// releaseKeys are the release keys this program trusts (decision 281). With none, this is a keyless client: it checks a
// new client against the server's checksums only. Tests replace it.
var releaseKeys = releasekeys.Keys()

// thisRelease is this program's release number, 0 when it is not a numbered release. Tests replace it.
var thisRelease = version.ReleaseNumber()

// keylessNote is the line a keyless client adds to every update.
const keylessNote = "this program has no release key: the update is checked against the server's checksums only"

var (
	// errNoClient is a server that offers no client for this platform.
	errNoClient = errors.New("the server offers no client for this platform")
	// errNotSigned is a keyed client meeting a server whose client set has no signature.
	errNotSigned = &exitcode.Error{Exit: exitcode.CheckFailed, Name: "not_signed",
		Message: "this server's client is not signed, and this program installs only signed releases. " +
			"The server's administrator must serve a signed release; this program stays as it is"}
)

// Run is `selfcloud update [--check] [flags]`.
func Run(args []string, stdout, stderr io.Writer) int {
	fs := conn.NewFlagSet("update")
	var g conn.Global
	g.Register(fs)
	check := fs.Bool("check", false, "only say whether a newer client is available")
	pos, err := conn.Parse(fs, args, stdout)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitcode.OK
		}
		return report(stderr, err)
	}
	if len(pos) != 0 {
		return report(stderr, exitcode.Usagef("update takes no arguments"))
	}
	if !supported() {
		return reportMessage(stderr, exitcode.Usage, "this client updates itself on Linux amd64 and arm64 only")
	}
	if g.InsecureHTTP || g.InsecureSkipVerify {
		return reportMessage(stderr, exitcode.Usage, "a client is only replaced over a checked https connection")
	}
	c, err := conn.Connect(g, stderr, false)
	if err != nil {
		return report(stderr, err)
	}
	return exchange(c, *check, g.JSON, stdout, stderr)
}

// supported reports whether this platform has a client the server offers.
func supported() bool {
	return goos == "linux" && (goarch == "amd64" || goarch == "arm64")
}

// exchange asks the server for its sums and either says what it found or replaces this program.
func exchange(c *conn.Conn, check, asJSON bool, stdout, stderr io.Writer) int {
	exe, err := resolveExecutable()
	if err != nil {
		return report(stderr, fmt.Errorf("cannot find this program: %w", err))
	}
	keys, mine := releaseKeys, thisRelease
	if len(keys) == 0 {
		fmt.Fprintln(stderr, keylessNote)
	}
	o, err := fetchOffer(context.Background(), c.Client, "selfcloud_linux_"+goarch, keys, mine)
	if errors.Is(err, errNoClient) {
		return reportMessage(stderr, exitcode.Failed, "the server offers no client for linux/"+goarch)
	}
	if err != nil {
		return report(stderr, err)
	}
	want := o.want
	got, info, err := hashFile(exe)
	if err != nil {
		return report(stderr, fmt.Errorf("cannot read this program: %w", err))
	}
	old := sanitize(version.Version)
	if o.signed && o.release < mine {
		// A server rolled back to an older release: this program is kept, and that is not a failure.
		msg := fmt.Sprintf("the server offers an older release (%d); this program is release %d", o.release, mine)
		switch {
		case check && asJSON:
			_ = output.JSON(stdout, availableView{UpdateAvailable: false, OlderRelease: o.release})
		case check:
			fmt.Fprintln(stdout, msg)
		case asJSON:
			_ = output.JSON(stdout, updatedView{Updated: false, Version: old, OlderRelease: o.release})
		default:
			fmt.Fprintln(stdout, msg+": kept")
		}
		return exitcode.OK
	}
	if strings.EqualFold(got, want) {
		if check {
			if asJSON {
				_ = output.JSON(stdout, availableView{UpdateAvailable: false})
			} else {
				fmt.Fprintf(stdout, "up to date (%s)\n", old)
			}
			return exitcode.OK
		}
		if asJSON {
			_ = output.JSON(stdout, updatedView{Updated: false, Version: old})
		} else {
			fmt.Fprintf(stdout, "already up to date (%s)\n", old)
		}
		return exitcode.OK
	}
	if o.signed && o.release == mine {
		return reportMessage(stderr, exitcode.CheckFailed, fmt.Sprintf(
			"the server offers release %d, which this program is, with another checksum: refused", mine))
	}
	if check {
		if asJSON {
			_ = output.JSON(stdout, availableView{UpdateAvailable: true})
		} else {
			fmt.Fprintln(stdout, "an update is available: selfcloud update")
		}
		return exitcode.UpdateAvailable
	}
	return replace(c, exe, info, want, asJSON, stdout, stderr)
}

// fetchSums reads /cli/SHA256SUMS with no credential and refuses an answer that is longer than a checksum list.
func fetchSums(ctx context.Context, cl *client.Client) ([]byte, error) {
	resp, err := cl.WithCredential("").Do(ctx, client.Request{Method: "GET", Path: "/cli/SHA256SUMS"})
	if err != nil {
		return nil, err
	}
	if len(resp.Body) > maxSumsBytes {
		return nil, errors.New("the server's list of checksums is too long")
	}
	return resp.Body, nil
}

// offer is the client the server offers this platform: its hash and, from a signed set, the release number.
type offer struct {
	want    string
	signed  bool
	release int
}

// fetchOffer reads the server's checksums for name. A keyless client (no keys) takes them as they are. A keyed client
// also reads /cli/SHA256SUMS.sig and takes the hash only from a set that one of keys signed.
func fetchOffer(ctx context.Context, cl *client.Client, name string, keys []ssh.PublicKey, mine int) (offer, error) {
	if len(keys) > 0 && mine == 0 {
		return offer{}, &exitcode.Error{Exit: exitcode.CheckFailed, Name: "no_release_number",
			Message: noReleaseMessage(cl.BaseURL(), keys)}
	}
	sums, err := fetchSums(ctx, cl)
	if err != nil {
		return offer{}, err
	}
	if len(keys) == 0 {
		want, ok := sumFor(sums, name)
		if !ok {
			return offer{}, errNoClient
		}
		return offer{want: want}, nil
	}
	resp, err := cl.WithCredential("").Do(ctx, client.Request{Method: "GET", Path: "/cli/SHA256SUMS.sig"})
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
			return offer{}, errNotSigned
		}
		return offer{}, err
	}
	rel, err := release.Verify(sums, resp.Body, keys)
	if err != nil {
		return offer{}, refused(err)
	}
	_, hashes, err := release.ParseSums(sums)
	if err != nil {
		return offer{}, refused(err)
	}
	want, ok := hashes[name]
	if !ok {
		return offer{}, errNoClient
	}
	return offer{want: want, signed: true, release: rel.Number}, nil
}

// refused is a signed set this program will not install. The reason comes from package release, which never echoes
// the server's bytes.
func refused(err error) error {
	return &exitcode.Error{Exit: exitcode.CheckFailed, Name: "release_refused",
		Message: "the server's client release is refused: " + err.Error()}
}

// sumFor finds the hash for name in a checksum list of "HEX  NAME" lines.
func sumFor(sums []byte, name string) (string, bool) {
	for _, line := range strings.Split(string(sums), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && fields[1] == name {
			return strings.ToLower(fields[0]), true
		}
	}
	return "", false
}

// resolveExecutable finds the file this program is running from, with symbolic links followed.
func resolveExecutable() (string, error) {
	p, err := executable()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

// hashFile returns the SHA-256 of path and its file information.
func hashFile(path string) (string, os.FileInfo, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(h.Sum(nil)), info, nil
}

// shellQuote writes s as one single-quoted shell literal.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// installCommand is the install.sh one-liner for base. A keyed program pins its first key, so the advice never names
// the unpinned script.
func installCommand(base string, keys []ssh.PublicKey) string {
	cmd := "curl -fsSL " + shellQuote(base+"/install.sh") + " | "
	if len(keys) > 0 {
		cmd += "SELFCLOUD_RELEASE_KEY=" + shellQuote(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(keys[0])))) + " "
	}
	return cmd + "sh"
}

// noReleaseMessage is the refusal of a keyed program with no release number: it names the pinned install.
func noReleaseMessage(base string, keys []ssh.PublicKey) string {
	return "this program has no release number, so it cannot tell a newer release from an older one. " +
		"Reinstall it with its own key: " + installCommand(base, keys)
}

// cannotWriteMessage is the advice when this program's directory is not writable; dir is shown as text only.
func cannotWriteMessage(dir, server string, keys []ssh.PublicKey) string {
	return "cannot write " + dir + ": run sudo selfcloud update --url " + shellQuote(server) + ", or run " +
		installCommand(server, keys)
}

// replace downloads the server's client, proves it runs, and renames it over this program.
func replace(c *conn.Conn, exe string, info os.FileInfo, want string, asJSON bool, stdout, stderr io.Writer) int {
	dir := filepath.Dir(exe)
	server := c.Client.BaseURL()
	tmp, err := os.CreateTemp(dir, ".selfcloud-update-*")
	if err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			fmt.Fprintln(stderr, cannotWriteMessage(dir, server, releaseKeys))
			return exitcode.Usage
		}
		return report(stderr, fmt.Errorf("cannot make a temporary file in %s: %w", dir, err))
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	resp, err := c.Client.WithCredential("").Stream(context.Background(), client.Request{
		Method: "GET",
		Path:   "/cli/selfcloud_linux_" + goarch,
	}, downloadStall)
	if err != nil {
		_ = tmp.Close()
		return report(stderr, err)
	}
	h := sha256.New()
	n, copyErr := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, maxClientBytes+1))
	closeErr := resp.Body.Close()
	if copyErr != nil {
		_ = tmp.Close()
		return report(stderr, copyErr)
	}
	if closeErr != nil {
		_ = tmp.Close()
		return report(stderr, closeErr)
	}
	if n > maxClientBytes {
		_ = tmp.Close()
		return report(stderr, errors.New("the downloaded client is larger than this client accepts"))
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return report(stderr, fmt.Errorf("cannot save the downloaded client: %w", err))
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), want) {
		_ = tmp.Close()
		return reportMessage(stderr, exitcode.CheckFailed, "the downloaded client does not match the server's checksum")
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return report(stderr, fmt.Errorf("cannot set the client's permissions: %w", err))
	}
	if err := tmp.Close(); err != nil {
		return report(stderr, fmt.Errorf("cannot save the downloaded client: %w", err))
	}
	// Only the same user can swap the checked file before trial, and that user can replace the installed program anyway.
	newVersion, err := trial(tmpName)
	if err != nil {
		return reportMessage(stderr, exitcode.Failed, "the downloaded client does not run on this machine")
	}
	if err := os.Rename(tmpName, exe); err != nil {
		return report(stderr, fmt.Errorf("cannot replace %s: %w", exe, err))
	}
	old := sanitize(version.Version)
	newVersion = sanitize(newVersion)
	if asJSON {
		_ = output.JSON(stdout, updatedView{Updated: true, From: old, To: newVersion})
	} else {
		fmt.Fprintf(stdout, "updated %s → %s\n", old, newVersion)
	}
	return exitcode.OK
}

// trial runs the downloaded file once as "TMP version" and returns the version it prints.
func trial(path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), trialLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "version")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line, nil
		}
	}
	return "", errors.New("the downloaded client printed no version")
}

// sanitize turns a rune a terminal cannot print into "?".
func sanitize(s string) string { return progress.Sanitize(s) }

type updatedView struct {
	Updated      bool   `json:"updated"`
	From         string `json:"from,omitempty"`
	To           string `json:"to,omitempty"`
	Version      string `json:"version,omitempty"`
	OlderRelease int    `json:"older_release,omitempty"`
}

type availableView struct {
	UpdateAvailable bool `json:"update_available"`
	OlderRelease    int  `json:"older_release,omitempty"`
}

// report prints an error in this command's own form and returns its exit code.
func report(stderr io.Writer, err error) int {
	code, _, msg := exitcode.Of(err)
	msg = output.Clean(msg)
	if strings.HasPrefix(msg, "update: ") {
		fmt.Fprintln(stderr, msg)
	} else {
		fmt.Fprintf(stderr, "update: %s\n", msg)
	}
	return code
}

// reportMessage prints msg with the command's prefix and returns code.
func reportMessage(stderr io.Writer, code int, msg string) int {
	fmt.Fprintf(stderr, "update: %s\n", msg)
	return code
}
