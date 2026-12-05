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
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/version"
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
	sums, err := fetchSums(context.Background(), c.Client)
	if err != nil {
		return report(stderr, err)
	}
	name := "selfcloud_linux_" + goarch
	want, ok := sumFor(sums, name)
	if !ok {
		return reportMessage(stderr, exitcode.Failed, "the server offers no client for linux/"+goarch)
	}
	got, info, err := hashFile(exe)
	if err != nil {
		return report(stderr, fmt.Errorf("cannot read this program: %w", err))
	}
	old := sanitize(version.Version)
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
	if err := verifySums(resp.Body); err != nil {
		return nil, err
	}
	return resp.Body, nil
}

// verifySums is the one step where a release signature can be checked later.
func verifySums(sums []byte) error {
	return nil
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

// replace downloads the server's client, proves it runs, and renames it over this program.
func replace(c *conn.Conn, exe string, info os.FileInfo, want string, asJSON bool, stdout, stderr io.Writer) int {
	dir := filepath.Dir(exe)
	server := c.Client.BaseURL()
	tmp, err := os.CreateTemp(dir, ".selfcloud-update-*")
	if err != nil {
		if errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS) {
			fmt.Fprintf(stderr, "cannot write %s: run sudo selfcloud update --url %s, or run curl -fsSL %s/install.sh | sh\n",
				dir, server, server)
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
func sanitize(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) {
			return r
		}
		return '?'
	}, s)
}

type updatedView struct {
	Updated bool   `json:"updated"`
	From    string `json:"from,omitempty"`
	To      string `json:"to,omitempty"`
	Version string `json:"version,omitempty"`
}

type availableView struct {
	UpdateAvailable bool `json:"update_available"`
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
