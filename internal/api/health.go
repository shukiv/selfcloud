// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"time"

	apispec "github.com/shukiv/selfcloud/api"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/fsutil"
	"github.com/shukiv/selfcloud/internal/version"
	"github.com/shukiv/selfcloud/internal/web"
)

type readiness struct {
	Status string            `json:"status"` // "ready" or "not_ready"
	Checks map[string]string `json:"checks"` // "ok", "failed" or "unknown"
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	return nil
}

// handleReadyz checks the database, that the data directory is writable, and free disk. The
// answer is unauthenticated, so failures are reported as "failed" and their causes only logged.
func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) error {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	checks := map[string]string{}
	ready := true
	check := func(name string, err error) {
		if err != nil {
			s.log.Warn("readiness check failed", "check", name, "error", err)
			checks[name] = "failed"
			ready = false
			return
		}
		checks[name] = "ok"
	}

	check("database", s.store.Ping(ctx))
	check("data_dir", probeWritable(s.cfg.DataDir))

	free, err := s.freeBytes(s.cfg.DataDir)
	switch {
	case errors.Is(err, fsutil.ErrUnsupported):
		checks["disk_free"] = "unknown"
	case err == nil && free < uint64(s.settings().Storage.MinFree):
		check("disk_free", errors.New("free disk is below storage.min_free"))
	default:
		check("disk_free", err)
	}

	if !ready {
		writeJSON(w, http.StatusServiceUnavailable, readiness{Status: "not_ready", Checks: checks})
		return nil
	}
	writeJSON(w, http.StatusOK, readiness{Status: "ready", Checks: checks})
	return nil
}

func probeWritable(dir string) error {
	f, err := os.CreateTemp(dir, ".readyz-*")
	if err != nil {
		return err
	}
	name := f.Name()
	err = f.Close()
	return errors.Join(err, os.Remove(name))
}

type infoResponse struct {
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	PublicURL    string    `json:"public_url"`
	ReaderOrigin string    `json:"reader_origin,omitempty"`
	WebInterface bool      `json:"web_interface"`
	Brand        infoBrand `json:"brand"`
	// PasswordMinLength is the shortest password the server accepts. Clients check against it.
	PasswordMinLength int        `json:"password_min_length"`
	Limits            infoLimits `json:"limits"`
	// SharingMaxExpiryDays is the longest a share may run, in whole days, rounded up; 0 means no cap.
	SharingMaxExpiryDays int      `json:"sharing_max_expiry_days"`
	Features             []string `json:"features"`
	// OfflineMaxDays is offline.max_days, given only while "offline" is listed (decision 280); it is never 0 then.
	OfflineMaxDays int        `json:"offline_max_days,omitempty"`
	SignIn         infoSignIn `json:"sign_in"`
	// DesktopDownloadURL is where the app's "available" notice links (decision 282); empty means the release page.
	DesktopDownloadURL string `json:"desktop_download_url,omitempty"`
}

type infoSignIn struct {
	ExternalURL  string `json:"external_url"`
	SignedOutURL string `json:"signed_out_url"`
	Password     bool   `json:"password"`
}

type infoLimits struct {
	MaxFileSize  int64 `json:"max_file_size"`
	MaxChunkSize int64 `json:"max_chunk_size"`
}

// infoBrand is the installation's look. The logo and the icon are URLs, never the file's path on the host.
// Palette and Sidebar carry only the tokens the installation sets; the rest are the defaults.
type infoBrand struct {
	Name    string  `json:"name"`
	Accent  string  `json:"accent"`
	LogoURL *string `json:"logo_url"`
	// IconURL is the favicon's path when the installation has an icon picture, the config file's or an upload's, which the
	// favicon is drawn from (decisions 119 and 225); null otherwise. The app icon never sets it (decision 220).
	IconURL *string `json:"icon_url"`
	// Artwork is true when the installation shows the SelfCloud artwork, which is whenever it has no logo, from the file or an
	// upload (decisions 109, 126 and 141).
	Artwork bool         `json:"artwork"`
	Palette *infoPalette `json:"palette,omitempty"`
	Sidebar *infoSidebar `json:"sidebar,omitempty"`
}

// infoPalette holds the set tokens for each theme; a theme with none set is omitted.
type infoPalette struct {
	Light *infoTokens `json:"light,omitempty"`
	Dark  *infoTokens `json:"dark,omitempty"`
}

type infoTokens struct {
	Accent           string `json:"accent,omitempty"`
	AccentFill       string `json:"accent_fill,omitempty"`
	AccentFillHover  string `json:"accent_fill_hover,omitempty"`
	AccentFillActive string `json:"accent_fill_active,omitempty"`
	AccentText       string `json:"accent_text,omitempty"`
	AccentSoft       string `json:"accent_soft,omitempty"`
	AccentBorder     string `json:"accent_border,omitempty"`
}

type infoSidebar struct {
	Bg       string `json:"bg,omitempty"`
	Text     string `json:"text,omitempty"`
	Caption  string `json:"caption,omitempty"`
	Active   string `json:"active,omitempty"`
	OnActive string `json:"on_active,omitempty"`
}

func (s *Server) handleInfo(w http.ResponseWriter, r *http.Request) error {
	set := s.settings()
	features := s.features()
	readerOrigin := ""
	if slices.Contains(features, featureEbookReader) {
		readerOrigin = s.readerOrigin()
	}
	offlineMaxDays := 0
	if slices.Contains(features, featureOffline) {
		offlineMaxDays = set.Offline.MaxDays
	}
	writeJSON(w, http.StatusOK, infoResponse{
		Name:              config.DefaultBrandName,
		Version:           version.Version,
		PublicURL:         s.cfg.PublicURL,
		ReaderOrigin:      readerOrigin,
		WebInterface:      s.cfg.UI.Enabled,
		Brand:             s.brandInfo(),
		PasswordMinLength: auth.MinPasswordLen,
		Limits: infoLimits{
			MaxFileSize:  int64(set.Upload.MaxFileSize),
			MaxChunkSize: int64(set.Upload.MaxChunkSize),
		},
		SharingMaxExpiryDays: maxExpiryDays(set.Sharing.MaxExpiry.D()),
		Features:             features,
		OfflineMaxDays:       offlineMaxDays,
		SignIn: infoSignIn{
			ExternalURL:  set.Users.ExternalSignInURL,
			SignedOutURL: set.Users.ExternalSignedOutURL,
			Password:     set.Users.PasswordSignIn,
		},
		DesktopDownloadURL: set.Desktop.DownloadURL,
	})
	return nil
}

// readerOrigin is the origin the web reader uses for its frame: content_url when it is configured, else public_url.
func (s *Server) readerOrigin() string {
	base := s.cfg.PublicURL
	if s.cfg.ContentURL != "" {
		base = s.cfg.ContentURL
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// featureConvert names the document previews and exports of decision 37. The page shows its buttons only when the list holds it.
const featureConvert = "office_convert"

// featureEdit names the office editor (decision 72): the page offers "Open in editor" and "Open in viewer" only when the
// list holds it.
const featureEdit = "office_edit"

// featureAlbumCovers names the online album-cover lookup (decision 257); the page asks for covers only when this is listed.
const featureAlbumCovers = "album_covers"

// featureBrowserDecoder names the in-browser decoder (decision 269); the page plays a video the browser cannot through the
// sandboxed player frame only when this is listed.
const featureBrowserDecoder = "browser_decoder"

// featureChromecast names the isolated Google Cast sender under /cast/ (media.chromecast, decision 283).
const featureChromecast = "chromecast"

// featureEbookReader names the ebook reader (decision 275), offered when public_url is configured for its frame policy.
const featureEbookReader = "ebook_reader"

// featureOffline names keeping files offline in the installed web app (decision 280), while offline.enabled is on; the
// answer then carries offline_max_days.
const featureOffline = "offline"

// featureUploadNodeETag means completing upload answers include the new node's ETag.
const featureUploadNodeETag = "upload_node_etag"

// features lists the capabilities this server offers, by name. It says what the server is set to do, not whether a
// converter is up at this moment: a converter that is down answers unavailable, with a retry time, to the routes that need it.
func (s *Server) features() []string {
	out := []string{featureUploadNodeETag}
	if s.officeOn() {
		out = append(out, featureConvert, featureEdit)
	}
	if s.settings().AlbumCovers.Enabled {
		out = append(out, featureAlbumCovers)
	}
	if s.settings().Media.Chromecast {
		out = append(out, featureChromecast)
	}
	if s.settings().BrowserDecoder.Enabled {
		out = append(out, featureBrowserDecoder)
	}
	if s.cfg.PublicURL != "" {
		out = append(out, featureEbookReader)
	}
	if s.settings().Offline.Enabled {
		out = append(out, featureOffline)
	}
	return out
}

// brandInfo describes the brand in use (decision 141). The logo URL is set only for a logo of the installation's own, the file's
// or an upload, so a client that reads it as "has a custom logo" is right; the artwork, which shows when there is none, is named
// by artwork instead (decisions 109 and 126). The icon URL is the favicon's path when an icon picture is in use, which the
// favicon is drawn from (decisions 119 and 225); the app icon never sets it (decision 220).
func (s *Server) brandInfo() infoBrand {
	brand := s.settings().UI.Brand
	pics := s.pics.Load()
	logo := pics.logo.img
	b := infoBrand{
		Name:    brand.Name,
		Accent:  brand.Accent,
		Artwork: logo == nil,
		Palette: infoPaletteOf(brand.Palette),
		Sidebar: infoSidebarOf(brand.Sidebar),
	}
	if logo != nil {
		u := logoPath
		b.LogoURL = &u
	}
	if pics.icon.img != nil {
		u := web.FaviconPath
		b.IconURL = &u
	}
	return b
}

// infoPaletteOf returns the palette's set tokens, or nil when neither theme sets one.
func infoPaletteOf(p config.BrandPalette) *infoPalette {
	light, dark := infoTokensOf(p.Light), infoTokensOf(p.Dark)
	if light == nil && dark == nil {
		return nil
	}
	return &infoPalette{Light: light, Dark: dark}
}

// infoTokensOf returns the set tokens of one theme, or nil when it sets none.
func infoTokensOf(t config.BrandTokens) *infoTokens {
	out := infoTokens{
		Accent:           t.Accent,
		AccentFill:       t.AccentFill,
		AccentFillHover:  t.AccentFillHover,
		AccentFillActive: t.AccentFillActive,
		AccentText:       t.AccentText,
		AccentSoft:       t.AccentSoft,
		AccentBorder:     t.AccentBorder,
	}
	if out == (infoTokens{}) {
		return nil
	}
	return &out
}

// infoSidebarOf returns the sidebar's set colours, or nil when it sets none.
func infoSidebarOf(sb config.BrandSidebar) *infoSidebar {
	out := infoSidebar{Bg: sb.Bg, Text: sb.Text, Caption: sb.Caption, Active: sb.Active, OnActive: sb.OnActive}
	if out == (infoSidebar{}) {
		return nil
	}
	return &out
}

// logoPath is the URL of the logo. It is served whether or not the web interface is.
const logoPath = "/brand/logo"

// handleLogo serves the installation's logo, the file's or an upload (decision 141). With neither, the logo is the SelfCloud
// artwork, whatever the name (decisions 109 and 126).
func (s *Server) handleLogo(w http.ResponseWriter, r *http.Request) error {
	if l := s.pics.Load().logo.img; l != nil {
		l.ServeHTTP(w, r)
		return nil
	}
	web.ArtworkLogo().ServeHTTP(w, r)
	return nil
}

func (s *Server) handleSpec(w http.ResponseWriter, r *http.Request) error {
	w.Header().Set("Content-Type", "application/yaml")
	_, err := w.Write(apispec.Spec)
	return err
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) error {
	s.metrics.handler().ServeHTTP(w, r)
	return nil
}

// maxExpiryDays is a share's longest run in whole days, rounded up, so a cap of an hour reads as one
// day and never as 0, which means no cap.
func maxExpiryDays(d time.Duration) int {
	if d <= 0 {
		return 0
	}
	const day = 24 * time.Hour
	return int((d + day - 1) / day)
}
