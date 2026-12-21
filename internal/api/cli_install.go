// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// The server hands out its own command-line client (decision 243). The running binary is offered under
// /cli/selfcloud_linux_<GOARCH>, and cli.dir may add the other Linux arch. A one-line script at /install.sh
// downloads the right one and checks it against /cli/SHA256SUMS.
//
// A cli.dir that holds SHA256SUMS.sig holds a signed client release (decision 281): the server then serves that
// release's two binaries, SHA256SUMS and SHA256SUMS.sig as they are, and never its own binary.
//
// The script is built from public_url, never from the request's Host or forwarded headers: it is run by a
// shell, so a request-derived value would be a shell-injection and cache-poisoning hole.

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	"github.com/shukiv/selfcloud/internal/release"
	"github.com/shukiv/selfcloud/internal/version"
)

// cliBinary is one client binary the server offers: its open file, the metadata it was hashed with and its hash.
type cliBinary struct {
	name string
	arch string
	own  bool
	file *os.File
	info os.FileInfo
	sum  string
}

// cliCatalog serializes checks and reloads. Each request keeps one set of handles and sums while it writes the
// response; only an in-place write to an open file can change the bytes under it.
type cliCatalog struct {
	dir     string
	mu      sync.Mutex
	current *cliSet
	files   cliFiles // inputs to the last attempt, including a failed one
	err     error
	retryAt time.Time // a failed attempt with no inputs to watch is not repeated before this
	loads   atomic.Uint64
}

// cliRetryDelay bounds how often anonymous requests make the server read and hash a set again after a failure that
// leaves no file to watch, such as an unreadable binary.
const cliRetryDelay = 5 * time.Second

type cliSet struct {
	dir      string
	files    cliFiles
	binaries map[string]*cliBinary
	byArch   map[string]*cliBinary
	arches   []string
	sums     string
	sig      string // the release's signature; "" when the set is not signed
}

type cliFiles map[string]os.FileInfo

func sameCLIFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func (files cliFiles) unchanged() bool {
	for path, old := range files {
		if old == nil {
			if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
				return false
			}
			continue
		}
		info, err := os.Stat(path)
		if err != nil || !sameCLIFile(old, info) {
			return false
		}
	}
	return true
}

// offersOwnCLI reports whether a server running on goos offers its own binary as the Linux client. A
// server on another OS is not a Linux client, so it offers only what cli.dir holds.
func offersOwnCLI(goos string) bool { return goos == "linux" }

// On Linux this path always names the running executable, even after an upgrade replaces it on disk.
const runningCLI = "/proc/self/exe"

var (
	ownCLIMu  sync.Mutex
	ownCLIBin *cliBinary
)

// ownCLIBinary shares the running executable across servers. Linux prevents in-place writes while it runs.
func ownCLIBinary() (*cliBinary, error) {
	if !offersOwnCLI(runtime.GOOS) {
		return nil, nil
	}
	ownCLIMu.Lock()
	defer ownCLIMu.Unlock()
	if ownCLIBin != nil {
		info, err := os.Stat(runningCLI)
		if err != nil {
			return nil, err
		}
		if sameCLIFile(ownCLIBin.info, info) {
			return ownCLIBin, nil
		}
	}
	f, err := os.Open(runningCLI)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		_ = f.Close()
		return nil, err
	}
	ownCLIBin = &cliBinary{name: "selfcloud_linux_" + runtime.GOARCH, arch: runtime.GOARCH, own: true,
		file: f, info: info, sum: hex.EncodeToString(h.Sum(nil))}
	return ownCLIBin, nil
}

// archList is the offered arches as the install script prints them.
func (c *cliSet) archList() string { return strings.Join(c.arches, ", ") }

func (c *cliSet) add(b *cliBinary) {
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

func newCLICatalog(dir string) *cliCatalog { return &cliCatalog{dir: dir} }

// load publishes a whole set or returns the cause for the request log. A broken set stays unavailable
// until its inputs change, so concurrent requests do not repeatedly hash the same bad binary.
func (c *cliCatalog) load() (*cliSet, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.files != nil && c.files.unchanged() {
		if c.err != nil {
			return nil, c.err
		}
		return c.current, nil
	}
	if c.files == nil && c.err != nil && time.Now().Before(c.retryAt) {
		return nil, c.err
	}
	c.loads.Add(1)
	next := &cliSet{dir: c.dir, files: cliFiles{}, binaries: map[string]*cliBinary{}, byArch: map[string]*cliBinary{}}
	// Losing the signature during a deploy must not turn a signed catalog into an unsigned one.
	c.err = next.load(c.current != nil && c.current.sig != "")
	c.files = next.files
	if c.err != nil {
		next.close()
		// Retry I/O failures after cliRetryDelay. For a missing file, wait until it reappears.
		var pathErr *os.PathError
		if errors.As(c.err, &pathErr) {
			if errors.Is(pathErr, fs.ErrNotExist) {
				c.files[pathErr.Path] = nil
			} else {
				c.files, c.retryAt = nil, time.Now().Add(cliRetryDelay)
			}
		}
		return nil, c.err
	}
	if !next.files.unchanged() {
		next.close()
		c.err = errors.New("client files changed while loading")
		c.files, c.retryAt = nil, time.Now().Add(cliRetryDelay)
		return nil, c.err
	}
	// shortcut: a replaced set's files close only when the GC collects it, since a download may still read them;
	// count references if reloads ever become frequent.
	c.current = next
	return next, nil
}

// close closes the files of a set that is never published. The running binary stays open for the process.
func (c *cliSet) close() {
	for _, b := range c.binaries {
		if !b.own {
			_ = b.file.Close()
		}
	}
}

func (c *cliSet) load(requireRelease bool) error {
	if c.dir != "" {
		sigPath := filepath.Join(c.dir, "SHA256SUMS.sig")
		if _, err := os.Lstat(sigPath); !requireRelease && errors.Is(err, fs.ErrNotExist) {
			c.files[sigPath] = nil
		} else {
			if err := c.loadRelease(); err != nil {
				return fmt.Errorf("cli.dir %q: signed release: %w", c.dir, err)
			}
		}
	}
	if c.sig == "" {
		if err := c.loadOwn(); err != nil {
			return err
		}
	}
	for arch := range c.byArch {
		c.arches = append(c.arches, arch)
	}
	sort.Strings(c.arches)
	if c.sig == "" {
		var sums strings.Builder
		for _, arch := range c.arches {
			b := c.byArch[arch]
			fmt.Fprintf(&sums, "%s  %s\n", b.sum, b.name)
		}
		c.sums = sums.String()
	}
	return nil
}

// loadOwn offers the running binary, and from cli.dir the other Linux arch, with sums the server computes.
func (c *cliSet) loadOwn() error {
	own, err := ownCLIBinary()
	if err != nil {
		return fmt.Errorf("the server's own binary: %w", err)
	}
	if own != nil {
		c.files[runningCLI] = own.info
		c.add(own)
	}
	if c.dir == "" {
		return nil
	}
	// A new binary for another architecture changes the directory itself.
	info, err := os.Stat(c.dir)
	if err != nil {
		return fmt.Errorf("cli.dir %q: %w", c.dir, err)
	}
	c.files[c.dir] = info
	ents, err := os.ReadDir(c.dir)
	if err != nil {
		return fmt.Errorf("cli.dir %q: %w", c.dir, err)
	}
	for _, ent := range ents {
		arch, ok := cliNameArch(ent.Name())
		if !ok || arch == runtime.GOARCH {
			continue
		}
		info, err := ent.Info()
		if err != nil {
			return fmt.Errorf("cli.dir %q: %w", c.dir, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		b, err := c.readBinary(ent.Name(), arch)
		if err != nil {
			return fmt.Errorf("cli.dir %q: %w", c.dir, err)
		}
		c.add(b)
	}
	return nil
}

// loadRelease checks the form of the sums and both binaries. Clients check the signature itself.
func (c *cliSet) loadRelease() error {
	sig, err := c.readFile("SHA256SUMS.sig", release.MaxSig)
	if err != nil {
		return fmt.Errorf("SHA256SUMS.sig: %w", err)
	}
	if len(sig) == 0 {
		return errors.New("SHA256SUMS.sig: empty")
	}
	sums, err := c.readFile("SHA256SUMS", release.MaxSums)
	if err != nil {
		return fmt.Errorf("SHA256SUMS: %w", err)
	}
	_, hashes, err := release.ParseSums(sums)
	if err != nil {
		return err
	}
	for _, name := range release.ClientNames {
		arch, _ := cliNameArch(name)
		b, err := c.readBinary(name, arch)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		c.add(b) // added before the check, so a failed load closes it
		if b.sum != hashes[name] {
			return fmt.Errorf("%s does not match its line in SHA256SUMS", name)
		}
	}
	c.sums, c.sig = string(sums), string(sig)
	return nil
}

// readBinary hashes a binary once and keeps its file open for serving.
func (c *cliSet) readBinary(name, arch string) (*cliBinary, error) {
	f, info, err := c.open(name)
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(f, 0, info.Size())); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &cliBinary{name: name, arch: arch, file: f, info: info, sum: hex.EncodeToString(h.Sum(nil))}, nil
}

// open opens a regular file of cli.dir and records its metadata, which every later request compares.
func (c *cliSet) open(name string) (*os.File, os.FileInfo, error) {
	path := filepath.Join(c.dir, name)
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	c.files[path] = info
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, nil, errors.New("not a regular file")
	}
	return f, info, nil
}

func (c *cliSet) readFile(name string, limit int64) ([]byte, error) {
	f, info, err := c.open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info.Size() > limit {
		return nil, fmt.Errorf("longer than %d bytes", limit)
	}
	b := make([]byte, info.Size())
	if _, err := io.ReadFull(f, b); err != nil {
		return nil, &os.PathError{Op: "read", Path: f.Name(), Err: err}
	}
	return b, nil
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

# check_key refuses a SELFCLOUD_RELEASE_KEY that is not one ssh-ed25519 public key line, so nothing but a key reaches
# the allowed-signers file: no option such as cert-authority, and no second line.
check_key() {
	case "$1" in
		*"
"*) fail "SELFCLOUD_RELEASE_KEY must be one line: ssh-ed25519 AAAA... [comment]" ;;
	esac
	printf '%s\n' "$1" | grep -Eq '^ssh-ed25519 [A-Za-z0-9+/]+={0,2}( .*)?$' ||
		fail "SELFCLOUD_RELEASE_KEY must be one line: ssh-ed25519 AAAA... [comment]"
}

# release_number prints N from the release header "# selfcloud client release N commit ..." of SHA256SUMS, or nothing.
release_number() {
	first=
	IFS= read -r first < "$1" || true
	case "$first" in
		"# selfcloud client release "*) n=${first#"# selfcloud client release "}; n=${n%% *} ;;
		*) n= ;;
	esac
	case "$n" in
		''|*[!0-9]*) ;;
		*) printf '%s' "$n" ;;
	esac
}

main() {
	key=
	if [ -n "${SELFCLOUD_RELEASE_KEY+x}" ]; then
		need grep
		check_key "$SELFCLOUD_RELEASE_KEY"
		need ssh-keygen
		key=$SELFCLOUD_RELEASE_KEY
	fi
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
	number=$(release_number "$tmp/SHA256SUMS")
	if [ -n "$key" ]; then
		curl -fsSL "$BASE/cli/SHA256SUMS.sig" -o "$tmp/SHA256SUMS.sig" ||
			fail "Could not download SHA256SUMS.sig: this server's client is not signed, so it cannot be checked."
		printf 'selfcloud-release %s\n' "$key" > "$tmp/allowed_signers" || fail "Could not write $tmp/allowed_signers."
		ssh-keygen -Y verify -f "$tmp/allowed_signers" -I selfcloud-release -n selfcloud-release \
			-s "$tmp/SHA256SUMS.sig" < "$tmp/SHA256SUMS" >/dev/null 2>&1 ||
			fail "The release signature does not check with SELFCLOUD_RELEASE_KEY. Nothing was installed."
		printf 'Signed release%s checked with SELFCLOUD_RELEASE_KEY.\n' "${number:+ $number}"
	elif [ -n "$number" ] && curl -fsSL "$BASE/cli/SHA256SUMS.sig" -o "$tmp/SHA256SUMS.sig" 2>/dev/null; then
		printf 'signed release %s, not checked: set SELFCLOUD_RELEASE_KEY to check it\n' "$number"
	else
		printf 'unsigned\n'
	fi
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
func (s *Server) installScript(set *cliSet) string {
	var b strings.Builder
	b.WriteString("#!/bin/sh\nset -eu\n\n")
	fmt.Fprintf(&b, "BASE=%s\n", shellQuote(s.cfg.PublicURL))
	fmt.Fprintf(&b, "ARCHES=%s\n", shellQuote(set.archList()))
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
	set, err := s.cli.load()
	if err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	return writeScript(w, r, "text/x-shellscript; charset=utf-8", s.installScript(set))
}

// handleCLISums answers GET and HEAD /cli/SHA256SUMS.
func (s *Server) handleCLISums(w http.ResponseWriter, r *http.Request) error {
	set, err := s.cli.load()
	if err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	return writeScript(w, r, "text/plain; charset=utf-8", set.sums)
}

// handleCLISig answers GET and HEAD /cli/SHA256SUMS.sig: the signed release's signature, or not_found when the set the
// server offers is not signed.
func (s *Server) handleCLISig(w http.ResponseWriter, r *http.Request) error {
	set, err := s.cli.load()
	if err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	if set.sig == "" {
		return apierr.New(apierr.NotFound, "the client this server offers is not signed")
	}
	return writeScript(w, r, "text/plain; charset=utf-8", set.sig)
}

// handleCLIBinary answers GET and HEAD /cli/selfcloud_linux_<arch>.
func (s *Server) handleCLIBinary(w http.ResponseWriter, r *http.Request) error {
	set, err := s.cli.load()
	if err != nil {
		return fmt.Errorf("client files: %w", err)
	}
	name := r.PathValue("file")
	b := set.binaries[name]
	if b == nil {
		return apierr.New(apierr.NotFound, "no such endpoint")
	}
	if err := s.rateLimit("cli.ip", addressKey(r)); err != nil {
		return err
	}
	// The file is served from the handle that was hashed. A request after an in-place write reloads the set, but a
	// download already under way can send the new bytes under the old ETag: every client checks the hash and refuses
	// them, and its retry gets the reloaded set. Deploys ship a new image, so such writes are rare.
	var content io.ReadSeeker = io.NewSectionReader(b.file, 0, b.info.Size())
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

// cliGuard keeps the /cli and /desktop subtrees to their clean file names, so nothing else reaches the web fallback and
// a path traversal never leaves either subtree.
func (s *Server) cliGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if unsafeCLIPath(r) || unsafeDesktopPath(r) {
			s.writeError(w, r, apierr.New(apierr.NotFound, "no such endpoint"))
			return
		}
		next.ServeHTTP(w, r)
	})
}
