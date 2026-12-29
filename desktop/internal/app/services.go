// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
	"github.com/shukiv/selfcloud/desktop/internal/secret"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/files"
	climount "github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/cli/signin"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type Status struct {
	SignedIn            bool
	Server, Name, Email string
	// Waiting means the server is not answering yet: the account stays signed in, nothing mounts, and the app asks
	// again with a growing pause until the server answers.
	Waiting bool
}
type BeginResult struct {
	UserCode        string
	VerificationURL string
	ExpiresIn       int
}
type AuthService struct {
	mu           sync.Mutex
	wg           sync.WaitGroup
	path         string
	secrets      *secret.Store
	cancel       context.CancelFunc
	status       Status
	server       string
	verification string
	emitEvent    func(string, any)
	waitFlow     func(context.Context, *client.Client, signin.Started) (string, time.Time, error)
	startupError string
	mounts       *MountService
	onStatus     func() // runs when the sign-in status changes; the update schedule wakes on it
	waiter       *waiter
	staleServers []string // origins a sign-in left behind; retired when a sign-in finishes
	closed       bool
	// retryFirst and retryMax set the pause of the waiting retry; tests shorten them.
	retryFirst, retryMax time.Duration
}

// waiter is the one background retry that runs while the server does not answer.
type waiter struct{ cancel context.CancelFunc }

const (
	waitFirst = 30 * time.Second
	waitMax   = 5 * time.Minute
)

func NewAuth(app *application.App, path string, s *secret.Store) *AuthService {
	a := &AuthService{path: path, secrets: s, waitFlow: signin.Wait}
	if app != nil {
		a.emitEvent = func(name string, data any) { app.Event.Emit(name, data) }
	}
	return a
}
func (a *AuthService) SetStartupError(err string) { a.startupError = err }
func (a *AuthService) StartupError() string       { return a.startupError }

func (a *AuthService) emit(name string, data any) {
	if name == "auth" && a.onStatus != nil {
		a.onStatus()
	}
	if a.emitEvent != nil {
		a.emitEvent(name, data)
	}
}

var OpenURL = func(raw string) error { return application.Get().Browser.OpenURL(raw) }

func (a *AuthService) Status() Status { a.mu.Lock(); defer a.mu.Unlock(); return a.status }
func (a *AuthService) Begin(server string) (BeginResult, error) {
	u, e := client.ParseBaseURL(strings.TrimSpace(server), false)
	if e != nil {
		return BeginResult{}, e
	}
	normalized := u.String()
	cl, e := client.New(client.Options{BaseURL: normalized})
	if e != nil {
		return BeginResult{}, e
	}
	st, e := signin.Begin(context.Background(), cl, "Selfcloud desktop on "+runtime.GOOS)
	if e != nil {
		return BeginResult{}, e
	}
	if e = validateVerification(normalized, st.VerificationURL); e != nil {
		return BeginResult{}, e
	}
	if e = OpenURL(stURLString(st.VerificationURL)); e != nil {
		return BeginResult{}, fmt.Errorf("open verification page: %w", e)
	}
	oldServers := a.rememberServers()
	if e = config.Change(a.path, func(f *config.File) error { f.Server = normalized; return nil }); e != nil {
		return BeginResult{}, e
	}
	a.mu.Lock()
	a.stopWaitingLocked()
	if a.cancel != nil {
		a.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.server = normalized
	a.verification = st.VerificationURL
	a.mu.Unlock()
	a.wg.Add(1)
	go func() {
		defer a.wg.Done()
		token, _, err := a.waitFlow(ctx, cl, st)
		key := ""
		if err == nil {
			key, err = secret.NormalizeServerOrigin(normalized)
			if err == nil {
				a.mu.Lock()
				active := ctx.Err() == nil
				oldToken, getErr := a.secrets.Get(key)
				a.mu.Unlock()
				if getErr != nil {
					err = getErr
				}
				if err == nil && active && oldToken != "" && oldToken != token {
					_, err = signin.Revoke(ctx, mustClient(normalized, oldToken))
				}
				if err == nil && active {
					err = a.secrets.Set(key, token)
					if err == nil {
						a.retireOldOrigins(oldServers, key)
					}
				} else {
					if !active {
						err = ctx.Err()
					}
				}
			}
		}
		if err == nil {
			info, _, whoErr := files.Whoami(ctx, &conn.Conn{Client: mustClient(normalized, token), URL: normalized, Kind: profile.KindDevice})
			s := Status{SignedIn: true, Server: normalized}
			if whoErr == nil && info != nil {
				s.Name = info.DisplayName()
			}
			if !a.setStatusForContext(ctx, s) {
				a.discardToken(normalized, key, token)
				return
			}
		}
		if err != nil {
			if token != "" {
				a.discardToken(normalized, key, token)
			}
			if ctx.Err() != nil {
				return
			}
			a.failForContext(ctx)
		}
	}()
	return BeginResult{UserCode: st.UserCode, VerificationURL: st.VerificationURL, ExpiresIn: st.ExpiresIn}, nil
}

// rememberServers adds the saved server and the signed-in one to the origins a finished sign-in must retire, and
// returns them all. A sign-in that was cancelled or failed has already moved the saved server, so the origins are kept
// until one sign-in works. They are kept in memory only: after a restart the old token stays in the keychain.
func (a *AuthService) rememberServers() []string {
	servers := []string{}
	if f, err := config.Load(a.path); err == nil && f.Server != "" {
		servers = append(servers, f.Server)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.status.Server != "" {
		servers = append(servers, a.status.Server)
	}
	for _, s := range servers {
		known := false
		for _, have := range a.staleServers {
			known = known || have == s
		}
		if !known {
			a.staleServers = append(a.staleServers, s)
		}
	}
	return append([]string(nil), a.staleServers...)
}

// retireOldOrigins runs after a sign-in to another origin worked. The old origin's drives stop, its token is revoked
// where that server answers within a short time, and the token always leaves the keychain.
func (a *AuthService) retireOldOrigins(servers []string, newKey string) {
	seen := map[string]bool{newKey: true}
	type origin struct{ server, key string }
	var old []origin
	for _, server := range servers {
		key, err := secret.NormalizeServerOrigin(server)
		if err != nil || seen[key] {
			continue
		}
		seen[key] = true
		old = append(old, origin{server, key})
	}
	if len(old) > 0 && a.mounts != nil {
		_ = a.mounts.unmountAll() // best effort: a drive that will not stop is rebuilt by the next mount anyway
	}
	for _, o := range old {
		server, key := o.server, o.key
		a.mu.Lock()
		token, getErr := a.secrets.Get(key)
		a.mu.Unlock()
		if getErr == nil && token != "" {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			if cl, err := client.New(client.Options{BaseURL: server, Credential: token}); err == nil {
				_, _ = signin.Revoke(ctx, cl) // best effort: an unreachable old server must not block the new sign-in
			}
			cancel()
		}
		a.mu.Lock()
		_ = a.secrets.Delete(key) // nothing more can be done when the keychain refuses; the new sign-in still stands
		a.mu.Unlock()
	}
	a.mu.Lock()
	a.staleServers = nil
	a.mu.Unlock()
}

func (a *AuthService) discardToken(server, key, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _ = signin.Revoke(ctx, mustClient(server, token))
	if key != "" {
		a.mu.Lock()
		stored, err := a.secrets.Get(key)
		if err == nil && stored == token {
			_ = a.secrets.Delete(key)
		}
		a.mu.Unlock()
	}
}
func (a *AuthService) OpenVerificationPage() error {
	a.mu.Lock()
	server, target := a.server, a.verification
	a.mu.Unlock()
	if server == "" || target == "" {
		return errors.New("no verification page is active")
	}
	if e := validateVerification(server, target); e != nil {
		return e
	}
	return OpenURL(stURLString(target))
}
func stURLString(raw string) string {
	parsed, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return parsed.String()
}
func (a *AuthService) KeychainAvailable() bool { return a.secrets.Available() }
func (a *AuthService) OpenSource() error       { return OpenURL("https://github.com/shukiv/selfcloud") }
func (a *AuthService) OpenWinFSP() error       { return OpenURL("https://github.com/winfsp/winfsp") }
func validateVerification(server, raw string) error {
	s, e := url.Parse(server)
	if e != nil {
		return errors.New("invalid server address")
	}
	v, e := url.Parse(raw)
	if e != nil || v.Hostname() == "" || v.User != nil {
		return errors.New("verification URL is invalid")
	}
	if v.Scheme != "https" && !(v.Scheme == "http" && client.IsLoopback(v.Hostname())) {
		return errors.New("verification URL must use https or loopback http")
	}
	if !strings.EqualFold(v.Hostname(), s.Hostname()) || effectivePort(v) != effectivePort(s) {
		return errors.New("verification URL must use the same host as the server")
	}
	return nil
}
func effectivePort(u *url.URL) string {
	if u.Port() != "" {
		return u.Port()
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}
func mustClient(server, token string) *client.Client {
	c, _ := client.New(client.Options{BaseURL: server, Credential: token})
	return c
}
func (a *AuthService) setStatus(s Status) {
	a.mu.Lock()
	a.status = s
	a.mu.Unlock()
	a.emit("auth", s)
	if s.SignedIn && a.mounts != nil {
		a.mounts.autoMount()
	}
}
func (a *AuthService) setStatusForContext(ctx context.Context, s Status) bool {
	a.mu.Lock()
	if ctx.Err() != nil {
		a.mu.Unlock()
		return false
	}
	a.status = s
	a.mu.Unlock()
	a.emit("auth", s)
	if s.SignedIn && a.mounts != nil {
		a.mounts.autoMount()
	}
	return true
}
func (a *AuthService) failForContext(ctx context.Context) {
	a.mu.Lock()
	if ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	a.status = Status{}
	a.mu.Unlock()
	a.emit("auth", Status{})
	a.emit("authError", "This sign-in expired or was denied. Start again.")
}
func (a *AuthService) Cancel() {
	a.mu.Lock()
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.verification = ""
	a.mu.Unlock()
}
func (a *AuthService) Shutdown() {
	a.mu.Lock()
	a.closed = true
	a.stopWaitingLocked()
	a.mu.Unlock()
	a.Cancel()
	a.wg.Wait()
}
func (a *AuthService) SignOut() (err error) {
	if a.mounts != nil {
		if err := a.mounts.unmountAll(); err != nil {
			return err
		}
	}
	a.mu.Lock()
	wasWaiting := a.status.Waiting
	a.stopWaitingLocked()
	srv := a.server
	if srv == "" {
		srv = a.status.Server
	}
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.verification = ""
	a.mu.Unlock()
	defer func() {
		if err != nil && wasWaiting {
			a.beginWaiting() // still signed in and the server is still silent: keep asking
		}
	}()
	if srv != "" {
		key, e := secret.NormalizeServerOrigin(srv)
		if e != nil {
			return e
		}
		token, e := a.secrets.Get(key)
		if e != nil {
			return e
		}
		if token != "" {
			cl, e := client.New(client.Options{BaseURL: srv, Credential: token})
			if e != nil {
				return e
			}
			if _, e = signin.Revoke(context.Background(), cl); e != nil {
				return fmt.Errorf("revoke device token: %w", e)
			}
		}
		if e := a.secrets.Delete(key); e != nil {
			return e
		}
	}
	a.setStatus(Status{})
	a.mu.Lock()
	a.server = ""
	a.verification = ""
	a.mu.Unlock()
	return nil
}
func (a *AuthService) SignOutLocalOnly() (err error) {
	if a.mounts != nil {
		if err := a.mounts.unmountAll(); err != nil {
			return err
		}
	}
	a.mu.Lock()
	wasWaiting := a.status.Waiting
	a.stopWaitingLocked()
	srv := a.server
	if srv == "" {
		srv = a.status.Server
	}
	if a.cancel != nil {
		a.cancel()
		a.cancel = nil
	}
	a.mu.Unlock()
	defer func() {
		if err != nil && wasWaiting {
			a.beginWaiting()
		}
	}()
	if srv != "" {
		key, err := secret.NormalizeServerOrigin(srv)
		if err != nil {
			return err
		}
		if err := a.secrets.Delete(key); err != nil {
			return err
		}
	}
	a.mu.Lock()
	a.server = ""
	a.status = Status{}
	a.verification = ""
	a.mu.Unlock()
	a.emit("auth", Status{})
	a.emit("authMessage", "The server token remains valid until it expires or is revoked from the web.")
	return nil
}
func (a *AuthService) Restore() error {
	f, e := config.Load(a.path)
	if e != nil {
		return e
	}
	if f.Server == "" {
		return nil
	}
	key, e := secret.NormalizeServerOrigin(f.Server)
	if e != nil {
		return e
	}
	token, e := a.secrets.Get(key)
	if e != nil {
		return e
	}
	if token == "" {
		a.mu.Lock()
		a.server = f.Server
		a.mu.Unlock()
		a.setStatus(Status{Server: f.Server})
		return nil
	}
	cl, e := client.New(client.Options{BaseURL: f.Server, Credential: token})
	if e != nil {
		return e
	}
	info, _, e := files.Whoami(context.Background(), &conn.Conn{Client: cl, URL: f.Server, Kind: profile.KindDevice})
	if e != nil {
		if serverRefusedToken(e) {
			if deleteErr := a.secrets.Delete(key); deleteErr != nil {
				return deleteErr
			}
			a.mu.Lock()
			a.server = f.Server
			a.mu.Unlock()
			a.setStatus(Status{Server: f.Server})
			return nil
		}
		if serverNotAnswering(e) {
			// The server gave no definite answer: stay signed in, mount nothing yet, ask again later.
			a.mu.Lock()
			a.server = f.Server
			a.status = Status{SignedIn: true, Server: f.Server}
			a.mu.Unlock()
			a.beginWaiting()
			return nil
		}
		return e
	}
	st := Status{SignedIn: true, Server: f.Server}
	if info != nil {
		st.Name = info.DisplayName()
	}
	a.mu.Lock()
	a.server = f.Server
	a.mu.Unlock()
	a.setStatus(st)
	return nil
}

// stopWaitingLocked ends the waiting retry; the caller holds a.mu.
func (a *AuthService) stopWaitingLocked() {
	if a.waiter != nil {
		a.waiter.cancel()
		a.waiter = nil
	}
}

// beginWaiting marks the signed-in account as waiting for the server and starts the retry. One retry runs at a time.
func (a *AuthService) beginWaiting() {
	a.mu.Lock()
	if !a.status.SignedIn || a.waiter != nil || a.closed {
		a.mu.Unlock()
		return
	}
	a.status.Waiting = true
	st := a.status
	ctx, cancel := context.WithCancel(context.Background())
	w := &waiter{cancel: cancel}
	a.waiter = w
	a.wg.Add(1)
	a.mu.Unlock()
	a.emit("auth", st)
	if a.mounts != nil {
		a.mounts.markWaiting()
	}
	go a.waitLoop(ctx, w)
}

func (a *AuthService) waitLoop(ctx context.Context, w *waiter) {
	defer a.wg.Done()
	defer w.cancel()
	defer func() {
		a.mu.Lock()
		if a.waiter == w {
			a.waiter = nil
		}
		a.mu.Unlock()
	}()
	delay, limit := a.retryFirst, a.retryMax
	if delay <= 0 {
		delay = waitFirst
	}
	if limit <= 0 {
		limit = waitMax
	}
	for {
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		if a.probe(ctx) {
			return
		}
		if delay *= 2; delay > limit {
			delay = limit
		}
	}
}

// probe asks the server who the token belongs to once. It returns true when the wait is over.
func (a *AuthService) probe(ctx context.Context) bool {
	a.mu.Lock()
	server := a.status.Server
	a.mu.Unlock()
	key, err := secret.NormalizeServerOrigin(server)
	if err != nil {
		return true
	}
	token, err := a.secrets.Get(key)
	if err != nil {
		return false
	}
	if token == "" {
		return a.leaveWaiting(ctx, Status{Server: server})
	}
	cl, err := client.New(client.Options{BaseURL: server, Credential: token})
	if err != nil {
		return true
	}
	info, _, err := files.Whoami(ctx, &conn.Conn{Client: cl, URL: server, Kind: profile.KindDevice})
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		if serverRefusedToken(err) {
			_ = a.secrets.Delete(key) // the server refused this token for good
			return a.leaveWaiting(ctx, Status{Server: server})
		}
		if !serverNotAnswering(err) {
			// A definite answer that is not a refusal of the token (400, 409 ...): stop asking, token stays.
			return a.leaveWaiting(ctx, Status{Server: server})
		}
		return false
	}
	st := Status{SignedIn: true, Server: server}
	if info != nil {
		st.Name = info.DisplayName()
	}
	return a.leaveWaiting(ctx, st)
}

// serverRefusedToken: a 401/403 with the server's own error envelope (it has a code). One without it comes from a
// proxy, firewall or CDN in front of the server, so it says nothing about the token.
func serverRefusedToken(err error) bool {
	var apiErr *client.APIError
	return errors.As(err, &apiErr) && apiErr.Code != "" &&
		(apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden)
}

// serverNotAnswering adds the envelope-less 401/403 (a middlebox's answer) to the mount's notion of silence.
func serverNotAnswering(err error) bool {
	var apiErr *client.APIError
	if errors.As(err, &apiErr) && apiErr.Code == "" &&
		(apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden) {
		return true
	}
	return climount.ServerNotAnswering(err)
}

// leaveWaiting ends the wait with a new status; a signed-in one mounts the auto-mount drives. It returns true.
func (a *AuthService) leaveWaiting(ctx context.Context, st Status) bool {
	a.mu.Lock()
	if ctx.Err() != nil {
		a.mu.Unlock()
		return true
	}
	a.waiter = nil
	a.status = st
	a.mu.Unlock()
	if !st.SignedIn && a.mounts != nil {
		_ = a.mounts.unmountAll() // the token is gone, so the drives that did mount cannot work
	}
	a.emit("auth", st)
	if st.SignedIn && a.mounts != nil {
		a.mounts.resume()
	}
	return true
}

type MountService struct {
	path    string
	engine  engine.Engine
	secrets *secret.Store
	auth    *AuthService
	app     *application.App
	mu      sync.Mutex
	running map[string]engine.Running
	errors  map[string]string
	// emit sends an event to the window and the tray; tests replace it.
	emit      func(string, any)
	stopWatch context.CancelFunc
	tick      func() (<-chan time.Time, func())
}

type mountSaveFieldError struct {
	field string
	err   error
}

func (e *mountSaveFieldError) Error() string { return e.err.Error() }

func (e *mountSaveFieldError) Unwrap() error { return e.err }

func (e *mountSaveFieldError) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Field   string `json:"field"`
		Message string `json:"message"`
	}{Field: e.field, Message: e.err.Error()})
}

func NewMounts(path string, e engine.Engine, s *secret.Store, a *AuthService, wailsApp *application.App) *MountService {
	m := &MountService{path: path, engine: e, secrets: s, auth: a, app: wailsApp, running: map[string]engine.Running{}, errors: map[string]string{}}
	if wailsApp != nil {
		m.emit = func(name string, data any) { wailsApp.Event.Emit(name, data) }
	}
	if a != nil {
		a.mounts = m
	}
	return m
}

const pendingWatchEvery = 2 * time.Second

// ServiceStartup starts the watcher that tells the window and the tray when waiting files or notes change.
func (m *MountService) ServiceStartup(ctx context.Context, _ application.ServiceOptions) error {
	ctx, cancel := context.WithCancel(ctx)
	m.mu.Lock()
	m.stopWatch = cancel
	m.mu.Unlock()
	tick := m.tick
	if tick == nil {
		tick = func() (<-chan time.Time, func()) {
			t := time.NewTicker(pendingWatchEvery)
			return t.C, t.Stop
		}
	}
	c, stop := tick()
	go func() {
		defer stop()
		m.watchPending(ctx, c)
	}()
	return nil
}

func (m *MountService) ServiceShutdown() error {
	m.mu.Lock()
	cancel := m.stopWatch
	m.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

// pendingSummary reduces every mount state to what the window and the tray show about waiting files.
func (m *MountService) pendingSummary() string {
	states := m.summaries()
	ids := make([]string, 0, len(states))
	for id := range states {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var b strings.Builder
	for _, id := range ids {
		st := states[id]
		last := ""
		if len(st.Notes) > 0 {
			last = st.Notes[len(st.Notes)-1]
		}
		fmt.Fprintf(&b, "%s|%d|%d|%d|%q\n", id, st.Pending, st.Blocked, len(st.Notes), last)
	}
	return b.String()
}

// watchPending emits "mounts" on each tick whose summary differs from the last one seen.
func (m *MountService) watchPending(ctx context.Context, tick <-chan time.Time) {
	prev := m.pendingSummary()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick:
			if cur := m.pendingSummary(); cur != prev {
				prev = cur
				m.emitStates()
			}
		}
	}
}

// PendingTotal is the number of spooled files that wait to be sent, over all running mounts.
func (m *MountService) PendingTotal() int {
	total := 0
	for _, st := range m.summaries() {
		total += st.Pending
	}
	return total
}

// QuitAnyway unmounts every drive and quits, after the user confirmed that waiting files stay spooled.
func (m *MountService) QuitAnyway() error {
	if err := m.unmountAll(); err != nil {
		return err
	}
	if m.app != nil {
		m.app.Quit()
	}
	return nil
}
func (m *MountService) List() []config.Mount {
	f, e := config.Load(m.path)
	if e != nil {
		return []config.Mount{}
	}
	return f.Mounts
}
func (m *MountService) Spaces() ([]files.FolderEntry, error) {
	st := m.auth.Status()
	key, e := secret.NormalizeServerOrigin(st.Server)
	if e != nil {
		return nil, e
	}
	tok, e := m.secrets.Get(key)
	if e != nil {
		return nil, e
	}
	cl, e := client.New(client.Options{BaseURL: st.Server, Credential: tok})
	if e != nil {
		return nil, e
	}
	return files.Folders(context.Background(), &conn.Conn{Client: cl, URL: st.Server, Kind: profile.KindDevice})
}
func (m *MountService) FreeLetters() []string {
	if runtime.GOOS != "windows" {
		return []string{}
	}
	out := []string{}
	configured := map[string]bool{}
	for _, mount := range m.List() {
		configured[strings.ToUpper(mount.Letter)] = true
	}
	for _, c := range "RDEFGHIJKLMNOPQSTUVWXYZ" {
		letter := string(c) + ":"
		if !configured[letter] && !driveInUse(letter) {
			out = append(out, letter)
		}
	}
	return out
}
func (m *MountService) PickFolder(title string) string {
	if m.app == nil {
		return ""
	}
	p, err := m.app.Dialog.OpenFile().CanChooseFiles(false).CanChooseDirectories(true).SetTitle(title).PromptForSingleSelection()
	if err != nil {
		return ""
	}
	return p
}
func (m *MountService) DefaultMountPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, "Selfcloud")
}
func (m *MountService) Platform() string             { return runtime.GOOS }
func (m *MountService) Availability() (bool, string) { return m.engine.Available() }
func (m *MountService) emitStates() {
	if m.emit != nil {
		m.emit("mounts", m.States())
	}
}
func (m *MountService) States() map[string]engine.State {
	return m.states(engine.Running.State)
}

// summaries is States without the file lists: the watcher and the quit checks need counts, not paths.
func (m *MountService) summaries() map[string]engine.State {
	return m.states(engine.Running.Summary)
}

func (m *MountService) states(get func(engine.Running) engine.State) map[string]engine.State {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[string]engine.State, len(m.running)+len(m.errors))
	for id, run := range m.running {
		state := get(run)
		if err, ok := m.errors[id]; ok {
			state.Err = err
		}
		out[id] = state
	}
	for id, err := range m.errors {
		if _, ok := out[id]; !ok {
			out[id] = engine.State{Err: err}
		}
	}
	return out
}
func (m *MountService) Mount(id string) error {
	m.mu.Lock()
	if active, ok := m.running[id]; ok {
		if active.State().Mounted {
			m.mu.Unlock()
			return nil
		}
		delete(m.running, id)
	}
	var target config.Mount
	for _, v := range m.List() {
		if v.ID == id {
			target = v
			break
		}
	}
	if target.ID == "" {
		m.mu.Unlock()
		return errors.New("mount not found")
	}
	if available, reason := m.engine.Available(); !available {
		m.errors[id] = reason
		m.mu.Unlock()
		m.emitStates()
		return errors.New(reason)
	}
	status := m.auth.Status()
	if !status.SignedIn {
		m.errors[id] = "signInToMount"
		m.mu.Unlock()
		m.emitStates()
		return errors.New("signInToMount")
	}
	if status.Waiting {
		// The account's retry mounts this drive when the server answers; asking the engine now would only wait.
		m.errors[id] = "serverNotAnswering"
		m.mu.Unlock()
		m.emitStates()
		return errors.New("serverNotAnswering")
	}
	key, err := secret.NormalizeServerOrigin(status.Server)
	if err != nil {
		m.errors[id] = err.Error()
		m.mu.Unlock()
		m.emitStates()
		return err
	}
	token, err := m.secrets.Get(key)
	if err == nil && token == "" {
		err = errors.New("device token is unavailable")
	}
	var run engine.Running
	notAnswering := false
	if err == nil {
		run, err = m.engine.Start(context.Background(), target, status.Server, token)
	}
	if err != nil {
		if errors.Is(err, engine.ErrStaleMount) {
			m.errors[id] = "staleMount"
		} else if errors.Is(err, engine.ErrServerNotAnswering) {
			m.errors[id] = "serverNotAnswering"
			err = errors.New("serverNotAnswering")
			notAnswering = true
		} else {
			m.errors[id] = err.Error()
		}
	} else {
		m.running[id] = run
		delete(m.errors, id)
		if done, ok := run.(interface{ Done() <-chan struct{} }); ok {
			go func() {
				<-done.Done()
				m.mu.Lock()
				active := m.running[id] != nil
				m.mu.Unlock()
				if active {
					m.emitStates()
				}
			}()
		}
	}
	m.mu.Unlock()
	m.emitStates()
	if notAnswering && m.auth != nil {
		m.auth.beginWaiting() // the one retry also mounts this drive again when the server answers
	}
	return err
}

// CleanupStale removes a stale mountpoint and starts the mount after the user
// explicitly requests cleanup from the mounts table.
func (m *MountService) CleanupStale(id string) error {
	m.mu.Lock()
	if m.errors[id] != "staleMount" {
		m.mu.Unlock()
		return errors.New("mount is not stale")
	}
	var target config.Mount
	for _, mount := range m.List() {
		if mount.ID == id {
			target = mount
			break
		}
	}
	if target.ID == "" {
		m.mu.Unlock()
		return errors.New("mount not found")
	}
	cleaner, ok := m.engine.(interface{ CleanupStale(string) error })
	if !ok {
		m.mu.Unlock()
		return errors.New("stale mount cleanup is unavailable")
	}
	if err := cleaner.CleanupStale(target.Path); err != nil {
		m.mu.Unlock()
		return fmt.Errorf("clean up stale mount: %w", err)
	}
	delete(m.errors, id)
	m.mu.Unlock()
	return m.Mount(id)
}
func (m *MountService) Unmount(id string) error {
	m.mu.Lock()
	run := m.running[id]
	if run == nil {
		delete(m.errors, id)
		m.mu.Unlock()
		m.emitStates()
		return nil
	}
	err := run.Stop(context.Background())
	if err == nil {
		delete(m.running, id)
		delete(m.errors, id)
	} else {
		m.errors[id] = err.Error()
	}
	m.mu.Unlock()
	m.emitStates()
	return err
}
func (m *MountService) unmountAll() error {
	m.mu.Lock()
	var errs []error
	for id, run := range m.running {
		if err := run.Stop(context.Background()); err != nil {
			m.errors[id] = err.Error()
			errs = append(errs, fmt.Errorf("unmount %s: %w", id, err))
		} else {
			delete(m.running, id)
			delete(m.errors, id)
		}
	}
	for id, e := range m.errors {
		if e == "serverNotAnswering" {
			delete(m.errors, id) // nothing waits for the server any more
		}
	}
	states := m.statesLocked()
	m.mu.Unlock()
	if m.app != nil {
		m.app.Event.Emit("mounts", states)
	}
	return errors.Join(errs...)
}
func (m *MountService) statesLocked() map[string]engine.State {
	out := make(map[string]engine.State, len(m.running)+len(m.errors))
	for id, r := range m.running {
		state := r.State()
		if err, ok := m.errors[id]; ok {
			state.Err = err
		}
		out[id] = state
	}
	for id, e := range m.errors {
		if _, ok := out[id]; !ok {
			out[id] = engine.State{Err: e}
		}
	}
	return out
}

// markWaiting shows "waiting for the server" on the auto-mount rows that are not mounted while the account waits.
func (m *MountService) markWaiting() {
	m.mu.Lock()
	for _, mount := range m.List() {
		if _, running := m.running[mount.ID]; mount.AutoMount && !running {
			m.errors[mount.ID] = "serverNotAnswering"
		}
	}
	m.mu.Unlock()
	m.emitStates()
}

// resume mounts the auto-mount drives and every drive that waited for the server, once the server answers.
func (m *MountService) resume() {
	m.mu.Lock()
	waited := map[string]bool{}
	for id, e := range m.errors {
		waited[id] = e == "serverNotAnswering"
	}
	m.mu.Unlock()
	for _, mount := range m.List() {
		if mount.AutoMount || waited[mount.ID] {
			_ = m.Mount(mount.ID) // the error is shown on the row
		}
	}
}

func (m *MountService) autoMount() {
	for _, mount := range m.List() {
		if mount.AutoMount {
			if err := m.Mount(mount.ID); err != nil { /* error is exposed per row */
			}
		}
	}
}
func (m *MountService) Add(v config.Mount) error    { return m.mutate("add", v, "", "") }
func (m *MountService) Update(v config.Mount) error { return m.mutate("update", v, "", "") }
func (m *MountService) Remove(id string) error      { return m.mutate("remove", config.Mount{}, id, "") }
func (m *MountService) mutate(op string, v config.Mount, id, _ string) error {
	if op == "remove" {
		n, err := m.engine.Spooled(id)
		if err != nil {
			return fmt.Errorf("check waiting uploads: %w", err)
		}
		if n > 0 {
			return fmt.Errorf("pendingUploads:%d", n)
		}
		if err := m.Unmount(id); err != nil {
			return err
		}
		// A write can land between the first count and the unmount; the mount stays configured so it resumes.
		n, err = m.engine.Spooled(id)
		if err != nil {
			return fmt.Errorf("check waiting uploads: %w", err)
		}
		if n > 0 {
			return fmt.Errorf("pendingUploads:%d", n)
		}
	}
	if op == "update" {
		if err := m.Unmount(v.ID); err != nil {
			return err
		}
	}
	err := config.Change(m.path, func(f *config.File) error {
		checkLocation := op == "add"
		switch op {
		case "add":
			newID, err := config.NewID()
			if err != nil {
				return err
			}
			v.ID = newID
			f.Mounts = append(f.Mounts, v)
		case "update":
			found := false
			for i := range f.Mounts {
				if f.Mounts[i].ID == v.ID {
					old := f.Mounts[i]
					checkLocation = old.Letter != v.Letter || old.Path != v.Path
					f.Mounts[i] = v
					found = true
				}
			}
			if !found {
				return errors.New("mount not found")
			}
		case "remove":
			out := f.Mounts[:0]
			for _, x := range f.Mounts {
				if x.ID != id {
					out = append(out, x)
				}
			}
			if len(out) == len(f.Mounts) {
				return errors.New("mount not found")
			}
			f.Mounts = out
		}
		if checkLocation {
			if err := config.ValidateTarget(*f, v, ""); err != nil {
				return err
			}
		}
		return config.Validate(*f)
	})
	if err != nil {
		var fieldErr *config.FieldError
		if errors.As(err, &fieldErr) {
			err = &mountSaveFieldError{field: fieldErr.Field, err: err}
		}
	}
	if err == nil && m.app != nil {
		m.app.Event.Emit("mountsChanged", nil)
	}
	if err == nil && op == "update" {
		m.mu.Lock()
		delete(m.errors, v.ID)
		m.mu.Unlock()
	}
	return err
}

type SettingsService struct {
	path    string
	app     *application.App
	updates *UpdateService
}

func NewSettings(path string, apps ...*application.App) *SettingsService {
	s := &SettingsService{path: path}
	if len(apps) > 0 {
		s.app = apps[0]
	}
	return s
}

// UpdateCheck reports the daily update check; an unset setting means on.
func (s *SettingsService) UpdateCheck() bool {
	f, err := config.Load(s.path)
	if err != nil {
		return true
	}
	return f.UpdateCheck == nil || *f.UpdateCheck
}

func (s *SettingsService) SetUpdateCheck(enabled bool) error {
	err := config.Change(s.path, func(f *config.File) error {
		f.UpdateCheck = &enabled
		return config.Validate(*f)
	})
	if err == nil {
		if s.app != nil {
			s.app.Event.Emit("settingsChanged", nil)
		}
		if s.updates != nil {
			s.updates.Wake()
		}
	}
	return err
}

// Version is the running desktop package version, shown on the About tab.
func (s *SettingsService) Version() string { return Version }
func (s *SettingsService) Get() config.File {
	f, e := config.Load(s.path)
	if e != nil {
		return config.File{Version: 1, Language: "en", Theme: "system", Mounts: []config.Mount{}}
	}
	return f
}
func (s *SettingsService) Set(language, theme string) error {
	err := config.Change(s.path, func(f *config.File) error { f.Language = language; f.Theme = theme; return config.Validate(*f) })
	if err == nil && s.app != nil {
		s.app.Event.Emit("settingsChanged", nil)
	}
	return err
}

func (s *SettingsService) StartAtLogin() (bool, error) {
	return startAtLogin()
}

func (s *SettingsService) SetStartAtLogin(enabled bool) error {
	return setStartAtLogin(enabled)
}

var defaultConfigPath = config.DefaultPath

func DefaultConfigPath() (string, error) { return defaultConfigPath() }
