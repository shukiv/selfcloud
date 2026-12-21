// SPDX-License-Identifier: AGPL-3.0-or-later

package api

// A desktop.dir that holds a signed desktop release (decision 282) makes the server serve that release's SHA256SUMS and
// SHA256SUMS.sig at /desktop/. It never hosts the packages. The desktop namespace differs from the client one, so a
// client signature never passes as a desktop one or the reverse.

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/release"
)

// The server does not verify the signature, on purpose: it embeds no release keys. The image build (ssh-keygen and
// release verify) and the app verify it. Never add an unsigned fallback here.

// readDesktopFile reads one of the release's two files: it must be a regular file of at most limit bytes. Lstat is used
// so a symbolic link is refused.
func readDesktopFile(path string, limit int) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	if info.Size() > int64(limit) {
		return nil, fmt.Errorf("longer than %d bytes", limit)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || !os.SameFile(info, st) {
		return nil, errors.New("not a regular file")
	}
	b, err := io.ReadAll(io.LimitReader(f, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(b) > limit {
		return nil, fmt.Errorf("longer than %d bytes", limit)
	}
	return b, nil
}

// desktopRelease reads a whole, well-formed release, or reports that this server has none. A missing or broken file,
// an empty signature and bad sums all mean no release, so the two routes answer the same answer.
//
// shortcut: both files are read on each request (they are at most 12 KiB); cache them like cliCatalog if traffic grows.
func (s *Server) desktopRelease() (sums, sig []byte, ok bool) {
	dir := s.cfg.Desktop.Dir
	if dir == "" {
		return nil, nil, false
	}
	sig, err := readDesktopFile(filepath.Join(dir, "SHA256SUMS.sig"), release.MaxSig)
	if err != nil || len(sig) == 0 {
		return nil, nil, false
	}
	sums, err = readDesktopFile(filepath.Join(dir, "SHA256SUMS"), release.MaxSums)
	if err != nil {
		return nil, nil, false
	}
	if _, _, err := release.ParseDesktopSums(sums); err != nil {
		return nil, nil, false
	}
	return sums, sig, true
}

// serveDesktopFile answers one of /desktop/SHA256SUMS and /desktop/SHA256SUMS.sig. Both are rate limited per client
// address with the same limiter the /cli binary route uses.
func (s *Server) serveDesktopFile(w http.ResponseWriter, r *http.Request, wantSig bool) error {
	if err := s.rateLimit("cli.ip", addressKey(r)); err != nil {
		return err
	}
	sums, sig, ok := s.desktopRelease()
	if !ok {
		return apierr.New(apierr.NotFound, "this server offers no desktop release")
	}
	body := sums
	if wantSig {
		body = sig
	}
	return writeScript(w, r, "text/plain; charset=utf-8", string(body))
}

// handleDesktopSums answers GET and HEAD /desktop/SHA256SUMS.
func (s *Server) handleDesktopSums(w http.ResponseWriter, r *http.Request) error {
	return s.serveDesktopFile(w, r, false)
}

// handleDesktopSig answers GET and HEAD /desktop/SHA256SUMS.sig.
func (s *Server) handleDesktopSig(w http.ResponseWriter, r *http.Request) error {
	return s.serveDesktopFile(w, r, true)
}

// unsafeDesktopPath reports whether a request under /desktop is not one the routes may see: the bare name, an empty or
// nested path, a dot segment, a backslash or an escape, decoded or as sent, and any name other than the two files. Such
// a request gets the JSON not_found answer instead of a redirect to the cleaned path or the web app's page.
func unsafeDesktopPath(r *http.Request) bool {
	p := r.URL.Path
	if p != "/desktop" && !strings.HasPrefix(p, "/desktop/") {
		return false
	}
	if strings.Contains(p, "//") || strings.ContainsAny(p, `\%`) || path.Clean(p) != p {
		return true
	}
	// The escaped path is compared too, so a percent-encoded name is refused rather than served through a route.
	raw := r.URL.EscapedPath()
	if raw != p || path.Clean(raw) != raw {
		return true
	}
	switch p {
	case "/desktop/SHA256SUMS", "/desktop/SHA256SUMS.sig":
		return false
	}
	return true
}
