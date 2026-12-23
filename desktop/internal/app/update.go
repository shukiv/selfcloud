// SPDX-License-Identifier: AGPL-3.0-or-later

package app

// The update check (decision 282): the desktop app asks the server it is signed in to, once a day, whether a newer
// signed desktop release exists. It reads only the public SHA256SUMS and SHA256SUMS.sig, verifies the signature with its
// embedded keys under the desktop namespace, and compares the version with its own. It never downloads or runs a
// package, sends no credential, cookie, user, device or install id, and talks only to the configured server.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/release"
	releasekeys "github.com/shukiv/selfcloud/release"
	"github.com/wailsapp/wails/v3/pkg/application"
	"golang.org/x/crypto/ssh"
)

const (
	updateInterval = 24 * time.Hour
	updateMaxDelay = 60 * time.Minute
	updatePoll     = time.Minute
	updateInfoMax  = 64 << 10
	updateTimeout  = 30 * time.Second
	updateUA       = "Selfcloud-Desktop"
	githubRelease  = "https://github.com/shukiv/selfcloud/releases/tag/v"
)

// Semver is a package version of the form X.Y.Z or X.Y.Z-dev.N, ordered as the dpkg versions version.sh writes are:
// X.Y.Z < X.Y.Z-dev.N < X.Y.Z-dev.M (N < M) < X.Y.(Z+1). Dev is -1 for a release.
type Semver struct {
	Major, Minor, Patch, Dev int
}

var versionPattern = regexp.MustCompile(`^(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})(?:-dev\.(0|[1-9][0-9]{0,4}))?$`)

// ParseVersion reads X.Y.Z or X.Y.Z-dev.N. Every other string, including "dev", is refused.
func ParseVersion(s string) (Semver, error) {
	m := versionPattern.FindStringSubmatch(s)
	if m == nil {
		return Semver{}, fmt.Errorf("%q is not a version of the form X.Y.Z or X.Y.Z-dev.N", s)
	}
	var v Semver
	var err error
	if v.Major, err = strconv.Atoi(m[1]); err != nil {
		return Semver{}, err
	}
	if v.Minor, err = strconv.Atoi(m[2]); err != nil {
		return Semver{}, err
	}
	if v.Patch, err = strconv.Atoi(m[3]); err != nil {
		return Semver{}, err
	}
	v.Dev = -1
	if m[4] != "" {
		if v.Dev, err = strconv.Atoi(m[4]); err != nil {
			return Semver{}, err
		}
	}
	return v, nil
}

// String is the version in the form ParseVersion reads.
func (v Semver) String() string {
	if v.Dev < 0 {
		return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) + "." + strconv.Itoa(v.Patch)
	}
	return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) + "." + strconv.Itoa(v.Patch) + "-dev." + strconv.Itoa(v.Dev)
}

// Compare returns -1, 0 or 1 as v is older than, the same as, or newer than o.
func (v Semver) Compare(o Semver) int {
	if c := compareInt(v.Major, o.Major); c != 0 {
		return c
	}
	if c := compareInt(v.Minor, o.Minor); c != 0 {
		return c
	}
	if c := compareInt(v.Patch, o.Patch); c != 0 {
		return c
	}
	return compareInt(v.Dev, o.Dev)
}

func compareInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	default:
		return 0
	}
}

// UpdateNotice is the UI's news of a newer signed release.
type UpdateNotice struct {
	Version string
	URL     string
}

// UpdateChecker performs one check against one server.
type UpdateChecker struct {
	Server  string
	Running Semver
	Keys    []ssh.PublicKey
	Client  *http.Client
	Logf    func(string, ...any)
}

// Check fetches and verifies the server's release, and returns a notice only when its version is strictly newer than
// Running. Every failure is quiet: an error means nothing is shown. A signature that does not verify is also logged.
func (c *UpdateChecker) Check(ctx context.Context) (*UpdateNotice, error) {
	if len(c.Keys) == 0 {
		return nil, nil
	}
	base, err := client.ParseBaseURL(c.Server, false)
	if err != nil {
		return nil, err
	}
	sums, err := c.get(ctx, base, "/desktop/SHA256SUMS", release.MaxSums)
	if err != nil {
		return nil, err
	}
	sig, err := c.get(ctx, base, "/desktop/SHA256SUMS.sig", release.MaxSig)
	if err != nil {
		return nil, err
	}
	rel, err := release.VerifyDesktop(sums, sig, c.Keys)
	if err != nil {
		c.logf("desktop update: %v", err)
		return nil, err
	}
	candidate, err := ParseVersion(rel.Version)
	if err != nil {
		return nil, err
	}
	if candidate.Compare(c.Running) <= 0 {
		return nil, nil
	}
	return &UpdateNotice{Version: rel.Version, URL: c.link(ctx, base, rel.Version)}, nil
}

func (c *UpdateChecker) logf(format string, args ...any) {
	if c.Logf != nil {
		c.Logf(format, args...)
		return
	}
	log.Printf(format, args...)
}

// link is the server's configured download URL when it is https, carries no userinfo and sits on the server's own host
// and port, else the GitHub release page for version. The signature proves only the version, so the link is not trusted
// to point anywhere else.
func (c *UpdateChecker) link(ctx context.Context, base *url.URL, version string) string {
	fallback := githubRelease + version
	body, err := c.get(ctx, base, "/api/v1/info", updateInfoMax)
	if err != nil {
		return fallback
	}
	var info struct {
		DesktopDownloadURL string `json:"desktop_download_url"`
	}
	if err := json.Unmarshal(body, &info); err != nil {
		return fallback
	}
	u, err := url.Parse(info.DesktopDownloadURL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return fallback
	}
	if !strings.EqualFold(u.Hostname(), base.Hostname()) || effectivePort(u) != effectivePort(base) {
		return fallback
	}
	return u.String()
}

func (c *UpdateChecker) get(ctx context.Context, base *url.URL, path string, limit int) ([]byte, error) {
	u := *base
	u.Path = base.Path + path
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", updateUA)
	resp, err := c.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: status %d", path, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, fmt.Errorf("GET %s: the response is longer than %d bytes", path, limit)
	}
	return body, nil
}

func (c *UpdateChecker) client() *http.Client {
	if c.Client != nil {
		return c.Client
	}
	return newUpdateClient()
}

// newUpdateClient is the checker's own client: no cookie jar, no credential, no redirect, a 30 s timeout.
func newUpdateClient() *http.Client {
	return &http.Client{
		Timeout: updateTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

// UpdateService schedules the checks and carries the notice to the UI.
type UpdateService struct {
	path     string
	app      *application.App
	version  string
	keys     func() ([]ssh.PublicKey, error)
	client   *http.Client
	interval time.Duration
	poll     time.Duration
	jitter   func() time.Duration
	sleep    func(context.Context, time.Duration) bool
	signedIn func(server string) bool

	wake chan struct{}

	mu     sync.Mutex
	notice *UpdateNotice
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

// NewUpdates builds the service and connects it to the settings page, which wakes it when the setting changes.
func NewUpdates(path string, settings *SettingsService, apps ...*application.App) *UpdateService {
	s := &UpdateService{
		path:     path,
		version:  Version,
		keys:     releasekeys.DesktopKeys,
		client:   newUpdateClient(),
		interval: updateInterval,
		poll:     updatePoll,
		jitter:   randomJitter,
		wake:     make(chan struct{}, 1),
	}
	s.sleep = s.sleepOrWake
	if len(apps) > 0 {
		s.app = apps[0]
	}
	if settings != nil {
		settings.updates = s
	}
	return s
}

// Start begins the schedule after start. An app whose version is not X.Y.Z or X.Y.Z-dev.N never checks, and Start does
// nothing at all.
func (s *UpdateService) Start() {
	if _, err := ParseVersion(s.version); err != nil {
		return
	}
	s.mu.Lock()
	if s.cancel != nil {
		s.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.mu.Unlock()
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		s.run(ctx)
	}()
}

// Stop ends the schedule and waits for the check in flight to return.
func (s *UpdateService) Stop() {
	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.wg.Wait()
}

// UseAuth ties the schedule to the sign-in: it checks only the server the user is signed in to, and looks again as soon
// as the sign-in changes.
func (s *UpdateService) UseAuth(a *AuthService) {
	s.signedIn = func(server string) bool {
		st := a.Status()
		return st.SignedIn && st.Server == server
	}
	a.onStatus = s.Wake
}

// Wake makes the schedule look at the setting and the server again: turning the check on starts it, turning it off stops
// the next request.
func (s *UpdateService) Wake() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Notice is the current notice, or nil when no newer signed release is known.
func (s *UpdateService) Notice() *UpdateNotice {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notice == nil {
		return nil
	}
	notice := *s.notice
	return &notice
}

// OpenNotice opens the notice's link in the system browser. The app never downloads anything itself.
func (s *UpdateService) OpenNotice() error {
	notice := s.Notice()
	if notice == nil {
		return errors.New("no update is available")
	}
	u, err := url.Parse(notice.URL)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return errors.New("the update link is not an https URL")
	}
	return OpenURL(notice.URL)
}

// noticeSet reports whether a notice is currently shown.
func (s *UpdateService) noticeSet() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.notice != nil
}

func (s *UpdateService) setNotice(notice *UpdateNotice) {
	s.mu.Lock()
	s.notice = notice
	s.mu.Unlock()
	if s.app != nil {
		s.app.Event.Emit("update", notice)
	}
}

func (s *UpdateService) run(ctx context.Context) {
	last := "" // the server the shown notice, if any, came from
	for {
		if ctx.Err() != nil {
			return
		}
		file, err := config.Load(s.path)
		enabled := err == nil && (file.UpdateCheck == nil || *file.UpdateCheck)
		// A server the user only typed in is not a source: the check needs a completed sign-in to that very server.
		ready := enabled && file.Server != "" && s.signedIn != nil && s.signedIn(file.Server)
		if !ready || file.Server != last {
			if s.noticeSet() {
				s.setNotice(nil)
			}
			last = ""
		}
		if !ready {
			if !s.sleep(ctx, s.poll) {
				return
			}
			continue
		}
		last = file.Server
		if checker := s.checker(file.Server); checker != nil {
			if notice, err := checker.Check(ctx); err == nil && notice != nil {
				s.setNotice(notice)
			}
		}
		if !s.sleep(ctx, s.interval+s.jitter()) {
			return
		}
	}
}

func (s *UpdateService) checker(server string) *UpdateChecker {
	running, err := ParseVersion(s.version)
	if err != nil {
		return nil
	}
	keys, err := s.keys()
	if err != nil {
		log.Printf("desktop update: %v", err)
		keys = nil
	}
	return &UpdateChecker{Server: server, Running: running, Keys: keys, Client: s.client}
}

// sleepOrWake waits for d, the setting to change, or a stop.
func (s *UpdateService) sleepOrWake(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.wake:
		return true
	case <-timer.C:
		return true
	}
}

// randomJitter is 0 to 60 minutes, so many apps do not ask at the same minute.
func randomJitter() time.Duration {
	return time.Duration(rand.Int63n(int64(updateMaxDelay)))
}
