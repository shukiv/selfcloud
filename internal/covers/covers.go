// SPDX-License-Identifier: AGPL-3.0-or-later

// Package covers finds the front cover of an album online: MusicBrainz's release-group search names the release group,
// and the Cover Art Archive serves its front image (decision 257, slice ac1).
package covers

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/text/unicode/norm"
	"golang.org/x/time/rate"

	"github.com/shukiv/selfcloud/internal/version"
	"github.com/shukiv/selfcloud/internal/webhook"
)

// ErrNotFound means there is no match, or no front image for it.
var ErrNotFound = errors.New("covers: not found")

// ErrUnusable means the image fetched cannot be stored or served.
var ErrUnusable = errors.New("covers: unusable image")

// Lookup is the outside world; tests replace it.
type Lookup interface {
	Find(ctx context.Context, artist, album string) (mbid string, err error) // ErrNotFound: no match
	Front(ctx context.Context, mbid string) ([]byte, error)                  // ErrNotFound: no front image
}

// Key normalises a pair: NFC, lower-case, trim, inner runs of white space to one space, joined by 0x1f. It returns ""
// when either side is empty after that.
func Key(artist, album string) string {
	a, b := normalisePart(artist), normalisePart(album)
	if a == "" || b == "" {
		return ""
	}
	return a + "\x1f" + b
}

// normalisePart is one side of Key. strings.Fields trims the ends and collapses every run of Unicode white space to a
// single ASCII space.
func normalisePart(s string) string {
	return strings.Join(strings.Fields(strings.ToLower(norm.NFC.String(s))), " ")
}

// Options configure a Client.
type Options struct {
	MusicBrainzURL string
	CoverArtURL    string
	UserAgent      string
	AllowHTTP      bool
	Allow          []netip.Prefix
	// Every is the least time between two outbound requests. Zero means 1100 ms, the MusicBrainz limit of one request
	// a second with a little room.
	Every time.Duration
}

// DefaultUserAgent is what every request says about the installation.
var DefaultUserAgent = "Selfcloud/" + version.Version + " ( https://github.com/shukiv/selfcloud )"

// maxRedirects is how many redirects a request may follow.
const maxRedirects = 5

// requestTimeout bounds one request, redirects and reading the answer included.
const requestTimeout = 15 * time.Second

// DefaultEvery is the least time between two outbound requests.
const DefaultEvery = 1100 * time.Millisecond

// Size limits of the answers.
const (
	maxSearchBytes = 1 << 20
	maxImageBytes  = 5 << 20
)

// mbidPattern is the shape of a release-group MBID.
var mbidPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// Client implements Lookup over HTTP. One Client holds the limiter for every request the process makes.
type Client struct {
	o     Options
	mb    string
	caa   string
	allow []netip.Prefix
	lim   *rate.Limiter
	http  *http.Client
}

// NewClient builds a client. The caller is responsible for the URLs being valid; the config checks them.
func NewClient(o Options) *Client {
	if o.Every <= 0 {
		o.Every = DefaultEvery
	}
	if o.UserAgent == "" {
		o.UserAgent = DefaultUserAgent
	}
	c := &Client{o: o, mb: strings.TrimRight(o.MusicBrainzURL, "/"), caa: strings.TrimRight(o.CoverArtURL, "/"),
		allow: o.Allow, lim: rate.NewLimiter(rate.Every(o.Every), 1)}
	dialer := &net.Dialer{Timeout: requestTimeout, Control: c.control}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   requestTimeout,
		ResponseHeaderTimeout: requestTimeout,
	}
	c.http = &http.Client{
		Transport:     &cleanTransport{base: transport},
		Timeout:       requestTimeout,
		CheckRedirect: c.checkRedirect,
	}
	return c
}

// control refuses every dialled address the webhook deny table refuses. It runs after the address is resolved and
// before any byte is sent, so a name that resolves to a private address cannot reach it.
func (c *Client) control(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("covers: cannot read the dialled address %q: %w", address, err)
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("covers: cannot read the dialled address %q: %w", address, err)
	}
	if webhook.Refused(addr, c.allow) {
		return fmt.Errorf("covers: address %s is refused", addr)
	}
	return nil
}

// checkRedirect follows a redirect only within the services the client may speak to, and waits on the limiter before
// each hop.
func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > maxRedirects {
		return fmt.Errorf("covers: more than %d redirects", maxRedirects)
	}
	if err := c.lim.Wait(req.Context()); err != nil {
		return err
	}
	if req.URL.Scheme != "https" && !(c.o.AllowHTTP && req.URL.Scheme == "http") {
		return errors.New("covers: redirect scheme is not allowed")
	}
	if !c.allowedHost(req.URL.Hostname()) {
		return errors.New("covers: redirect host is not allowed")
	}
	return nil
}

// allowedHost reports whether host is one of the configured services, archive.org or a subdomain of it.
func (c *Client) allowedHost(host string) bool {
	h := strings.ToLower(host)
	mbHost, caaHost := c.hostOf(c.mb), c.hostOf(c.caa)
	return h == mbHost || h == caaHost || h == "archive.org" || strings.HasSuffix(h, ".archive.org")
}

func (c *Client) hostOf(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}

// cleanTransport removes everything about the installation that a redirect would otherwise add.
type cleanTransport struct{ base http.RoundTripper }

func (t *cleanTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	req.Header.Del("Referer")
	req.Header.Del("Cookie")
	return t.base.RoundTrip(req)
}

// do waits on the limiter and sends one request.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", c.o.UserAgent)
	if err := c.lim.Wait(req.Context()); err != nil {
		return nil, err
	}
	return c.http.Do(req)
}

// Find searches MusicBrainz for the release group of artist and album. The first result with a score of at least 90 and
// a well-formed ID wins; none is ErrNotFound.
func (c *Client) Find(ctx context.Context, artist, album string) (string, error) {
	q := `releasegroup:"` + lucene(album) + `" AND artist:"` + lucene(artist) + `"`
	u := c.mb + "/ws/2/release-group?" + url.Values{
		"query": {q}, "fmt": {"json"}, "limit": {"5"},
	}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", fmt.Errorf("covers: search request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.do(req)
	if err != nil {
		return "", fmt.Errorf("covers: search: %w", withoutRequestURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("covers: search answered %s", resp.Status)
	}
	var out struct {
		ReleaseGroups []struct {
			ID    string          `json:"id"`
			Score json.RawMessage `json:"score"`
		} `json:"release-groups"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxSearchBytes)).Decode(&out); err != nil {
		return "", fmt.Errorf("covers: search answer: %w", err)
	}
	for _, rg := range out.ReleaseGroups {
		if scoreOf(rg.Score) < 90 || !mbidPattern.MatchString(rg.ID) {
			continue
		}
		return rg.ID, nil
	}
	return "", ErrNotFound
}

// scoreOf reads a score that may be a number or a string. A value it cannot read scores zero.
func scoreOf(raw json.RawMessage) float64 {
	if len(raw) == 0 {
		return 0
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if v, err := strconv.ParseFloat(strings.TrimSpace(s), 64); err == nil {
			return v
		}
	}
	return 0
}

// lucene escapes the two characters MusicBrainz's query language gives a meaning to inside a quoted value.
func lucene(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// Front fetches the front image of a release group. A 404 is ErrNotFound; a body that is not a JPEG or PNG, or is over 5 MiB,
// is ErrUnusable.
func (c *Client) Front(ctx context.Context, mbid string) ([]byte, error) {
	if !mbidPattern.MatchString(mbid) {
		return nil, ErrNotFound
	}
	u := c.caa + "/release-group/" + url.PathEscape(mbid) + "/front-500"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("covers: front request: %w", err)
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, fmt.Errorf("covers: front: %w", withoutRequestURL(err))
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrNotFound
	default:
		return nil, fmt.Errorf("covers: front answered %s", resp.Status)
	}
	mediaType, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (!strings.EqualFold(mediaType, "image/jpeg") && !strings.EqualFold(mediaType, "image/png")) {
		return nil, ErrUnusable
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxImageBytes+1))
	if err != nil {
		return nil, fmt.Errorf("covers: front body: %w", err)
	}
	if len(b) > maxImageBytes {
		return nil, ErrUnusable
	}
	return b, nil
}

// withoutRequestURL removes net/http's request URL from a failed request before it reaches a caller or a log. Search
// URLs include artist and album tags, while front-image URLs include an MBID.
func withoutRequestURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}
