// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
	"github.com/shukiv/selfcloud/desktop/internal/secret"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/cli/signin"
	"github.com/wailsapp/wails/v3/pkg/application"
)

type Status struct {
	SignedIn            bool
	Server, Name, Email string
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
}

func NewAuth(app *application.App, path string, s *secret.Store) *AuthService {
	a := &AuthService{path: path, secrets: s, waitFlow: signin.Wait}
	if app != nil {
		a.emitEvent = func(name string, data any) { app.Event.Emit(name, data) }
	}
	return a
}

func (a *AuthService) emit(name string, data any) {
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
	if e = OpenURL(st.VerificationURL); e != nil {
		return BeginResult{}, fmt.Errorf("open verification page: %w", e)
	}
	f, e := config.Load(a.path)
	if e != nil {
		return BeginResult{}, e
	}
	f.Server = normalized
	if e = config.Save(a.path, f); e != nil {
		return BeginResult{}, e
	}
	a.mu.Lock()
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
				if ctx.Err() == nil {
					err = a.secrets.Set(key, token)
				} else {
					err = ctx.Err()
				}
				a.mu.Unlock()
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
func (a *AuthService) discardToken(server, key, token string) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = signin.Revoke(ctx, mustClient(server, token))
	if key != "" {
		_ = a.secrets.Delete(key)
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
	return OpenURL(target)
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
}
func (a *AuthService) setStatusForContext(ctx context.Context, s Status) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil {
		return false
	}
	a.status = s
	a.emit("auth", s)
	return true
}
func (a *AuthService) failForContext(ctx context.Context) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	a.status = Status{}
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
func (a *AuthService) SignOut() error {
	a.mu.Lock()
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
			if e = signin.Revoke(context.Background(), cl); e != nil {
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
		a.server = f.Server
		a.setStatus(Status{Server: f.Server})
		return nil
	}
	cl, e := client.New(client.Options{BaseURL: f.Server, Credential: token})
	if e != nil {
		return e
	}
	info, _, e := files.Whoami(context.Background(), &conn.Conn{Client: cl, URL: f.Server, Kind: profile.KindDevice})
	if e != nil {
		return e
	}
	st := Status{SignedIn: true, Server: f.Server}
	if info != nil {
		st.Name = info.DisplayName()
	}
	a.server = f.Server
	a.setStatus(st)
	return nil
}

type MountService struct {
	path    string
	engine  engine.Engine
	secrets *secret.Store
	auth    *AuthService
	app     *application.App
}

func NewMounts(path string, e engine.Engine, s *secret.Store, a *AuthService, wailsApp *application.App) *MountService {
	return &MountService{path: path, engine: e, secrets: s, auth: a, app: wailsApp}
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
	for _, c := range "RDEFGHIJKLMNOPQSTUVWXYZ" {
		letter := string(c) + ":"
		used := false
		for _, mount := range m.List() {
			if strings.EqualFold(mount.Letter, letter) {
				used = true
			}
		}
		if !used && !driveInUse(letter) {
			out = append(out, letter)
		}
	}
	return out
}
func (m *MountService) PickFolder() string {
	if m.app == nil {
		return ""
	}
	p, err := m.app.Dialog.OpenFile().CanChooseFiles(false).CanChooseDirectories(true).SetTitle("Choose mount folder").PromptForSingleSelection()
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
func (m *MountService) Add(v config.Mount) error     { return m.mutate("add", v, "", "") }
func (m *MountService) Update(v config.Mount) error  { return m.mutate("update", v, "", "") }
func (m *MountService) Remove(id string) error       { return m.mutate("remove", config.Mount{}, id, "") }
func (m *MountService) mutate(op string, v config.Mount, id, _ string) error {
	f, e := config.Load(m.path)
	if e != nil {
		return e
	}
	switch op {
	case "add":
		if v.ID == "" {
			v.ID, e = config.NewID()
			if e != nil {
				return e
			}
		}
		f.Mounts = append(f.Mounts, v)
	case "update":
		found := false
		for i := range f.Mounts {
			if f.Mounts[i].ID == v.ID {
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
	if e = config.Validate(f); e != nil {
		return e
	}
	return config.Save(m.path, f)
}

type SettingsService struct{ path string }

func NewSettings(path string) *SettingsService { return &SettingsService{path: path} }
func (s *SettingsService) Get() config.File {
	f, e := config.Load(s.path)
	if e != nil {
		return config.File{Version: 1, Language: "en", Theme: "system", Mounts: []config.Mount{}}
	}
	return f
}
func (s *SettingsService) Set(language, theme string) error {
	f, e := config.Load(s.path)
	if e != nil {
		return e
	}
	f.Language = language
	f.Theme = theme
	if e = config.Validate(f); e != nil {
		return e
	}
	return config.Save(s.path, f)
}
func DefaultConfigPath() string {
	p, e := config.DefaultPath()
	if e != nil {
		return filepath.Join(os.TempDir(), "Selfcloud", "desktop.json")
	}
	return p
}
