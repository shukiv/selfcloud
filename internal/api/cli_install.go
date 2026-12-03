// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// The server hands out its own command-line client (decision 243). The running binary is offered under
// /cli/selfcloud_linux_<GOARCH>, and cli.dir may add the other Linux arch. A one-line script at /install.sh
// downloads the right one and checks it against /cli/SHA256SUMS.
//
// The script is built from public_url, never from the request's Host or forwarded headers: it is run by a
// shell, so a request-derived value would be a shell-injection and cache-poisoning hole.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/version"
)

// cliBinary is one client binary the server offers: its open file, its size and the hash of its bytes.
type cliBinary struct {
	name string
	arch string
	own  bool
	file *os.File
	size int64
	sum  string
}

// cliCatalog is the set a server offers. It reads nothing at New: the running binary is opened and
// hashed once per process, and cli.dir once per server, at the first request to a client route. The
// running binary's file stays open for the process's life, so an upgrade that replaces it on disk
// cannot change what is served.
type cliCatalog struct {
	dir      string
	once     sync.Once
	loaded   atomic.Bool
	binaries map[string]*cliBinary
	byArch   map[string]*cliBinary
	arches   []string
	sums     string
	err      error
}

// ownCLIOnce is process-wide: every Server shares the one running binary and the one open file.
var (
	ownCLIOnce sync.Once
	ownCLIBin  *cliBinary
	ownCLIErr  error
)

// offersOwnCLI reports whether a server running on goos offers its own binary as the Linux client. A
// server on another OS is not a Linux client, so it offers only what cli.dir holds.
func offersOwnCLI(goos string) bool { return goos == "linux" }

// ownCLIBinary opens and hashes the running binary at most once per process. A failure is kept so
// every later client request answers 500 instead of retrying.
func ownCLIBinary() (*cliBinary, error) {
	ownCLIOnce.Do(func() {
		if !offersOwnCLI(runtime.GOOS) {
			return
		}
		exe, err := os.Executable()
		if err != nil {
			ownCLIErr = fmt.Errorf("the server's own binary: %w", err)
			return
		}
		ownCLIBin, ownCLIErr = openCLI(exe, "selfcloud_linux_"+runtime.GOARCH, runtime.GOARCH, true)
		if ownCLIErr != nil {
			ownCLIErr = fmt.Errorf("the server's own binary: %w", ownCLIErr)
		}
	})
	return ownCLIBin, ownCLIErr
}

// archList is the offered arches as the install script prints them.
func (c *cliCatalog) archList() string { return strings.Join(c.arches, ", ") }

func (c *cliCatalog) add(b *cliBinary) {
	c.binaries[b.name] = b
	c.byArch[b.arch] = b
}

// cliNameArch reads one of the two names the server offers.
func cliNameArch(name string) (string, bool) {
	switch name {
	case "selfcloud_linux_amd64":
		return "amd64", true
	case "selfcloud_linux_arm64":
		return "arm64", true
	}
	return "", false
}

// openCLI opens path, checks it is a regular file and hashes it once.
func openCLI(path, name, arch string, own bool) (*cliBinary, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	sum, err := hashCLI(f, info.Size())
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &cliBinary{name: name, arch: arch, own: own, file: f, size: info.Size(), sum: sum}, nil
}

// hashCLI is the quoted ETag's hex, without the hash function changing the file's offset for serving.
func hashCLI(f *os.File, size int64) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, size)); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func newCLICatalog(dir string) *cliCatalog { return &cliCatalog{dir: dir} }

// load reads the catalog on the first client request. The running binary is shared process-wide; a
// cli.dir is read once per server. The handlers return load's error as a 500, and the request log
// carries its cause.
func (c *cliCatalog) load() error {
	c.once.Do(func() {
		c.binaries = map[string]*cliBinary{}
		c.byArch = map[string]*cliBinary{}
		own, err := ownCLIBinary()
		if err != nil {
			c.err = err
			return
		}
		if own != nil {
			c.add(own)
		}
		if c.dir != "" {
			ents, err := os.ReadDir(c.dir)
			if err != nil {
				c.err = fmt.Errorf("cli.dir %q: %w", c.dir, err)
				return
			}
			for _, ent := range ents {
				arch, ok := cliNameArch(ent.Name())
				if !ok || arch == runtime.GOARCH {
					continue
				}
				info, err := ent.Info()
				if err != nil {
					c.err = fmt.Errorf("cli.dir %q: %w", c.dir, err)
					return
				}
				if !info.Mode().IsRegular() {
					continue
				}
				b, err := openCLI(filepath.Join(c.dir, ent.Name()), ent.Name(), arch, false)
				if err != nil {
					c.err = fmt.Errorf("cli.dir %q: %w", c.dir, err)
					return
				}
				c.add(b)
			}
		}
		c.arches = make([]string, 0, len(c.byArch))
		for arch := range c.byArch {
			c.arches = append(c.arches, arch)
		}
		sort.Strings(c.arches)
		var sums strings.Builder
		for _, arch := range c.arches {
			b := c.byArch[arch]
			fmt.Fprintf(&sums, "%s  %s\n", b.sum, b.name)
		}
		c.sums = sums.String()
		c.loaded.Store(true)
	})
	return c.err
}

// shellQuote writes s as one single-quoted shell literal. It is the only quoting helper the script uses.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// cliScriptBody is the script's logic. The values it reads, BASE and ARCHES, are written above it by the server.
const cliScriptBody = `
fail() {
	printf '%s\n' "$*" >&2
	exit 1
}

need() {
	command -v "$1" >/dev/null 2>&1 || fail "This installer needs $1."
}

cleanup() {
	if [ -n "${tmp:-}" ]; then
		rm -rf "$tmp"
	fi
	rm -f "${staged:-}"
}

main() {
	if [ "$(uname -s)" != "Linux" ]; then
		fail "This installer supports Linux only."
	fi
	need curl
	need sha256sum
	machine=$(uname -m)
	case "$machine" in
		x86_64|amd64) arch=amd64 ;;
		aarch64|arm64) arch=arm64 ;;
		*) fail "This server offers the client for Linux on: $ARCHES. This machine is $machine." ;;
	esac
	case ", $ARCHES," in
		*", $arch,"*) ;;
		*) fail "This server offers the client for Linux on: $ARCHES. This machine is $machine." ;;
	esac
	file="selfcloud_linux_$arch"
	tmp=$(mktemp -d)
	trap cleanup EXIT INT TERM
	curl -fsSL "$BASE/cli/$file" -o "$tmp/$file" || fail "Could not download $file."
	curl -fsSL "$BASE/cli/SHA256SUMS" -o "$tmp/SHA256SUMS" || fail "Could not download SHA256SUMS."
	want=
	while read -r hash name rest; do
		if [ "$name" = "$file" ]; then
			want=$hash
			break
		fi
	done < "$tmp/SHA256SUMS"
	[ -n "$want" ] || fail "The server offers no checksum for $file."
	got=$(sha256sum "$tmp/$file")
	got=${got%% *}
	[ "$want" = "$got" ] || fail "The downloaded file is corrupt: its checksum does not match."
	if [ "$(id -u)" = "0" ]; then
		dest=/usr/local/bin
	else
		dest=$HOME/.local/bin
	fi
	mkdir -p "$dest" || fail "Could not create $dest."
	staged="$dest/.selfcloud.$$"
	cp "$tmp/$file" "$staged" || fail "Could not install to $dest."
	chmod 755 "$staged"
	ver=$("$staged" version 2>&1) || fail "The downloaded client does not run on this machine."
	mv -f "$staged" "$dest/selfcloud" || fail "Could not install to $dest."
	printf 'Installed %s (%s)\n' "$dest/selfcloud" "$ver"
	case ":${PATH:-}:" in
		*":$dest:"*) ;;
		*) printf 'Add %s to PATH to run selfcloud.\n' "$dest" >&2 ;;
	esac
	printf 'Sign in with: selfcloud login --url '\''%s'\''\n' "$BASE"
}

main "$@"
`

// installScript is the script for this installation. Both baked values go through shellQuote.
func (s *Server) installScript() string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -eu\n\n")
	fmt.Fprintf(&b, "BASE=%s\n", shellQuote(s.cfg.PublicURL))
	fmt.Fprintf(&b, "ARCHES=%s\n", shellQuote(s.cli.archList()))
	b.WriteString(cliScriptBody)
	return b.String()
}

func writeScript(w http.ResponseWriter, r *http.Request, contentType, body string) error {
	h := w.Header()
	h.Set("Content-Type", contentType)
	h.Set("Cache-Control", "no-cache")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Length", fmt.Sprint(len(body)))
	if r.Method == http.MethodHead {
		return nil
	}
	_, err := io.WriteString(w, body)
	return err
}

// handleInstallScript answers GET and HEAD /install.sh.
func (s *Server) handleInstallScript(w http.ResponseWriter, r *http.Request) error {
	if err := s.cli.load(); err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	return writeScript(w, r, "text/x-shellscript; charset=utf-8", s.installScript())
}

// handleCLISums answers GET and HEAD /cli/SHA256SUMS.
func (s *Server) handleCLISums(w http.ResponseWriter, r *http.Request) error {
	if err := s.cli.load(); err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	return writeScript(w, r, "text/plain; charset=utf-8", s.cli.sums)
}

// handleCLIBinary answers GET and HEAD /cli/selfcloud_linux_<arch>.
func (s *Server) handleCLIBinary(w http.ResponseWriter, r *http.Request) error {
	if err := s.cli.load(); err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	name := r.PathValue("file")
	b := s.cli.binaries[name]
	if b == nil {
		return apierr.New(apierr.NotFound, "no such endpoint")
	}
	if err := s.rateLimit("cli.ip", addressKey(r)); err != nil {
		return err
	}
	var content io.ReadSeeker = io.NewSectionReader(b.file, 0, b.size)
	if s.cliServeBytes != nil {
		if raw, ok := s.cliServeBytes(name); ok {
			content = bytes.NewReader(raw)
		}
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="selfcloud"`)
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", `"`+b.sum+`"`)
	if b.own {
		h.Set("X-Selfcloud-Version", version.Version)
	}
	http.ServeContent(w, r, "selfcloud", time.Time{}, content)
	return nil
}

// unsafeCLIPath reports whether a request under /cli is not one the routes may see: the bare name, an
// empty or nested path, a dot segment, a backslash or an escape, decoded or as sent. Such a request gets
// the JSON not_found answer instead of a redirect to the cleaned path or the web app's page.
func unsafeCLIPath(r *http.Request) bool {
	p := r.URL.Path
	if p != "/cli" && !strings.HasPrefix(p, "/cli/") {
		return false
	}
	if p == "/cli" {
		return true
	}
	rest := strings.TrimPrefix(p, "/cli/")
	if rest == "" || strings.Contains(rest, "/") || strings.ContainsAny(p, `\%`) || strings.Contains(p, "//") ||
		path.Clean(p) != p {
		return true
	}
	raw := r.URL.EscapedPath()
	return path.Clean(raw) != raw
}

// cliGuard keeps the /cli subtree to its clean file names, so nothing else reaches the web fallback and a
// path traversal never leaves it.
func (s *Server) cliGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unsafeCLIPath(r) {
			s.writeError(w, r, apierr.New(apierr.NotFound, "no such endpoint"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
