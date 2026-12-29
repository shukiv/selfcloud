// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
	"github.com/shukiv/selfcloud/desktop/internal/secret"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/signin"
	"github.com/zalando/go-keyring"
)

const (
	serverDrop = iota // closes the connection: a transport error
	server503
	server429
	serverOK
	server401
	server409
	server403
	server403HTML
	server401HTML
)

const mountID = "0123456789ab"

// modalServer answers whoami as its mode says; the mode changes while a test runs.
type modalServer struct {
	mode   atomic.Int32
	whoami atomic.Int32
}

func (s *modalServer) handler(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/api/v1/whoami" {
		http.NotFound(w, r)
		return
	}
	s.whoami.Add(1)
	switch s.mode.Load() {
	case serverDrop:
		if hj, ok := w.(http.Hijacker); ok {
			if conn, _, err := hj.Hijack(); err == nil {
				_ = conn.Close()
			}
		}
	case server503:
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	case server429:
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusTooManyRequests)
	case server409: // not 404: whoami treats that as an older server without the endpoint
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"error":{"code":"conflict","message":"no"}}`))
	case server401:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"invalid_token","message":"denied"}}`))
	case server403:
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"forbidden","message":"no"}}`))
	case server403HTML, server401HTML:
		w.Header().Set("Content-Type", "text/html")
		if s.mode.Load() == server403HTML {
			w.WriteHeader(http.StatusForbidden)
		} else {
			w.WriteHeader(http.StatusUnauthorized)
		}
		_, _ = w.Write([]byte(`<html><body>Blocked by the firewall</body></html>`))
	default:
		_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"Ann"}}`))
	}
}

// waitingSetup builds the lifecycle fixture over a modal server with a fast retry.
func waitingSetup(t *testing.T, mode int32) (*MountService, *AuthService, *secret.Store, *modalServer, *countingEngine) {
	t.Helper()
	ms := &modalServer{}
	ms.mode.Store(mode)
	mounts, auth, secrets, _ := setupLifecycle(t, true, ms.handler)
	auth.retryFirst, auth.retryMax = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { auth.Shutdown() })
	return mounts, auth, secrets, ms, mounts.engine.(*countingEngine)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(2 * time.Millisecond)
	}
}

func (e *countingEngine) started() int { e.mu.Lock(); defer e.mu.Unlock(); return e.starts }

func TestRestoreWaitsForServerThenMountsWritable(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode int32
	}{{"transport error", serverDrop}, {"503", server503}, {"429", server429}} {
		t.Run(tc.name, func(t *testing.T) {
			mounts, auth, secrets, ms, eng := waitingSetup(t, tc.mode)
			if err := auth.Restore(); err != nil {
				t.Fatal(err)
			}
			if st := auth.Status(); !st.SignedIn || !st.Waiting || st.Server == "" {
				t.Fatalf("status while the server is silent: %+v", st)
			}
			if got := mounts.States()[mountID]; got.Err != "serverNotAnswering" || got.Mounted {
				t.Fatalf("the row must say it waits for the server: %+v", got)
			}
			// Several retries pass without a mount while the server stays silent.
			seen := ms.whoami.Load()
			eventually(t, "retries", func() bool { return ms.whoami.Load() >= seen+3 })
			if eng.started() != 0 || !auth.Status().Waiting {
				t.Fatalf("mounted or stopped waiting while the server is silent: starts=%d status=%+v", eng.started(), auth.Status())
			}
			ms.mode.Store(serverOK)
			eventually(t, "the auto-mount", func() bool { return eng.started() == 1 })
			eventually(t, "waiting to end", func() bool { return !auth.Status().Waiting })
			st := mounts.States()[mountID]
			if !st.Mounted || st.ReadOnly || !auth.Status().SignedIn || auth.Status().Name != "Ann" {
				t.Fatalf("after the server answered: state=%+v status=%+v", st, auth.Status())
			}
			key, _ := secret.NormalizeServerOrigin(auth.Status().Server)
			if tok, _ := secrets.Get(key); tok != "device-token" {
				t.Fatalf("token after waiting: %q", tok)
			}
		})
	}
}

func TestWaitingEndsSignedOutWhenServerDeniesToken(t *testing.T) {
	_, auth, secrets, ms, eng := waitingSetup(t, serverDrop)
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	ms.mode.Store(server401)
	eventually(t, "sign-out", func() bool { return !auth.Status().SignedIn })
	if st := auth.Status(); st.Waiting || eng.started() != 0 {
		t.Fatalf("status=%+v starts=%d", st, eng.started())
	}
	key, _ := secret.NormalizeServerOrigin(auth.Status().Server)
	if tok, _ := secrets.Get(key); tok != "" {
		t.Fatalf("denied token kept: %q", tok)
	}
}

func TestProxyRefusalWithoutEnvelopeKeepsToken(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode int32
	}{{"html403", server403HTML}, {"html401", server401HTML}} {
		t.Run(tc.name, func(t *testing.T) {
			_, auth, secrets, ms, eng := waitingSetup(t, tc.mode)
			if err := auth.Restore(); err != nil {
				t.Fatal(err)
			}
			if st := auth.Status(); !st.SignedIn || !st.Waiting {
				t.Fatalf("%s: status after Restore: %+v", tc.name, st)
			}
			before := ms.whoami.Load()
			eventually(t, "a retry", func() bool { return ms.whoami.Load() >= before+2 })
			key, _ := secret.NormalizeServerOrigin(auth.Status().Server)
			if tok, _ := secrets.Get(key); tok != "device-token" {
				t.Fatalf("%s: token lost: %q", tc.name, tok)
			}
			if st := auth.Status(); !st.SignedIn || !st.Waiting || eng.started() != 0 {
				t.Fatalf("%s: status=%+v starts=%d", tc.name, st, eng.started())
			}
		})
	}
}

func TestEnvelope403SignsOutAtStartAndWhileWaiting(t *testing.T) {
	_, auth, secrets, _, _ := waitingSetup(t, server403)
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	key, _ := secret.NormalizeServerOrigin(auth.Status().Server)
	if tok, _ := secrets.Get(key); tok != "" || auth.Status().SignedIn {
		t.Fatalf("token=%q status=%+v", tok, auth.Status())
	}
	_, auth, secrets, ms, _ := waitingSetup(t, serverDrop)
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	ms.mode.Store(server403)
	eventually(t, "sign-out", func() bool { return !auth.Status().SignedIn })
	key, _ = secret.NormalizeServerOrigin(auth.Status().Server)
	if tok, _ := secrets.Get(key); tok != "" {
		t.Fatalf("denied token kept: %q", tok)
	}
}

func TestRestoreDeniedAtStartSignsOut(t *testing.T) {
	_, auth, secrets, _, eng := waitingSetup(t, server401)
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	key, _ := secret.NormalizeServerOrigin(auth.Status().Server)
	if tok, _ := secrets.Get(key); tok != "" || auth.Status().SignedIn || auth.Status().Waiting || eng.started() != 0 {
		t.Fatalf("token=%q status=%+v starts=%d", tok, auth.Status(), eng.started())
	}
}

func TestWaitingRetryStopsOnSignOutAndShutdown(t *testing.T) {
	for _, stop := range []string{"signOutLocal", "shutdown"} {
		t.Run(stop, func(t *testing.T) {
			_, auth, _, ms, _ := waitingSetup(t, serverDrop)
			if err := auth.Restore(); err != nil {
				t.Fatal(err)
			}
			eventually(t, "a retry", func() bool { return ms.whoami.Load() >= 2 })
			if stop == "signOutLocal" {
				if err := auth.SignOutLocalOnly(); err != nil {
					t.Fatal(err)
				}
			}
			done := make(chan struct{})
			go func() { auth.Shutdown(); close(done) }()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("the waiting retry did not stop")
			}
			after := ms.whoami.Load()
			time.Sleep(60 * time.Millisecond)
			if ms.whoami.Load() != after {
				t.Fatal("the retry kept asking after it was stopped")
			}
			if auth.Status().Waiting && stop == "signOutLocal" {
				t.Fatalf("status still waiting after sign-out: %+v", auth.Status())
			}
		})
	}
}

func TestMountStartFailureFeedsTheSameRetry(t *testing.T) {
	ms := &modalServer{}
	ms.mode.Store(serverOK)
	mounts, auth, _, _ := setupLifecycle(t, true, ms.handler)
	auth.retryFirst, auth.retryMax = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { auth.Shutdown() })
	eng := &silentEngine{}
	mounts.engine = eng
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()

	err := mounts.Mount(mountID)
	if err == nil || err.Error() != "serverNotAnswering" {
		t.Fatalf("Mount error = %v", err)
	}
	if got := mounts.States()[mountID]; got.Err != "serverNotAnswering" || got.Mounted {
		t.Fatalf("row state = %+v", got)
	}
	if !auth.Status().Waiting {
		t.Fatalf("a silent server must show the account as waiting: %+v", auth.Status())
	}
	eng.up.Store(true)
	eventually(t, "the drive to mount", func() bool { return mounts.States()[mountID].Mounted })
	eventually(t, "waiting to end", func() bool { return !auth.Status().Waiting })
	if got := mounts.States()[mountID]; got.Err != "" || got.ReadOnly {
		t.Fatalf("row after retry = %+v", got)
	}
}

// silentEngine fails the start the way the real engine does while the server is silent, then mounts.
type silentEngine struct {
	countingEngine
	up atomic.Bool
}

func (e *silentEngine) Start(ctx context.Context, m config.Mount, server, token string) (engine.Running, error) {
	if !e.up.Load() {
		return nil, errors.Join(engine.ErrServerNotAnswering, errors.New("offline"))
	}
	return e.countingEngine.Start(ctx, m, server, token)
}

// A start offline, then the server returns: the drive mounts writable and last session's waiting file is counted for
// the quit and sign-out warnings, which read PendingTotal and the row states.
func TestOfflineStartThenOnlineShowsPendingWrites(t *testing.T) {
	ms := &modalServer{}
	ms.mode.Store(serverDrop)
	mounts, auth, _, _ := setupLifecycle(t, true, ms.handler)
	auth.retryFirst, auth.retryMax = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { auth.Shutdown() })
	eng := &spoolEngine{}
	mounts.engine = eng
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	if mounts.PendingTotal() != 0 || eng.starts.Load() != 0 {
		t.Fatalf("offline: pending=%d starts=%d", mounts.PendingTotal(), eng.starts.Load())
	}
	ms.mode.Store(serverOK)
	eventually(t, "the mount", func() bool { return mounts.States()[mountID].Mounted })
	st := mounts.States()[mountID]
	if st.ReadOnly || st.Pending != 1 || mounts.PendingTotal() != 1 {
		t.Fatalf("state=%+v total=%d", st, mounts.PendingTotal())
	}
}

type spoolEngine struct {
	countingEngine
	starts atomic.Int32
}

func (e *spoolEngine) Start(context.Context, config.Mount, string, string) (engine.Running, error) {
	e.starts.Add(1)
	return spoolRunning{}, nil
}

type spoolRunning struct{}

func (spoolRunning) Stop(context.Context) error { return nil }
func (spoolRunning) State() engine.State        { return engine.State{Mounted: true, Pending: 1} }
func (spoolRunning) Summary() engine.State      { return engine.State{Mounted: true, Pending: 1} }

func TestReadOnlyStateReachesTheRow(t *testing.T) {
	mounts, auth, _, _ := setupLifecycle(t, false, noHTTP)
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()
	mounts.engine = &readOnlyEngine{}
	if err := mounts.Mount(mountID); err != nil {
		t.Fatal(err)
	}
	if st := mounts.States()[mountID]; !st.Mounted || !st.ReadOnly {
		t.Fatalf("state = %+v", st)
	}
}

type readOnlyEngine struct{ countingEngine }

func (e *readOnlyEngine) Start(context.Context, config.Mount, string, string) (engine.Running, error) {
	return readOnlyRunning{}, nil
}

type readOnlyRunning struct{}

func (readOnlyRunning) Stop(context.Context) error { return nil }
func (readOnlyRunning) State() engine.State        { return engine.State{Mounted: true, ReadOnly: true} }
func (readOnlyRunning) Summary() engine.State      { return engine.State{Mounted: true, ReadOnly: true} }

// beginToNewOrigin signs in to a second server while a token for the first one is stored.
func beginToNewOrigin(t *testing.T, oldReachable bool) (oldRevoked chan string, secrets *secret.Store, oldKey, newKey string, svc *AuthService) {
	t.Helper()
	keyring.MockInit()
	oldRevoked = make(chan string, 4)
	oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/auth/cli/revoke" {
			oldRevoked <- r.Header.Get("Authorization")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.NotFound(w, r)
	}))
	oldURL := oldSrv.URL
	if oldReachable {
		t.Cleanup(oldSrv.Close)
	} else {
		oldSrv.Close()
	}
	base := ""
	newSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/cli/start":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"device_code":"new-device","user_code":"ABCD-EFGH","verification_url":"` + base + `/approve","interval":1,"expires_in":600}`))
		case "/api/v1/whoami":
			_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"Ann"}}`))
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	}))
	t.Cleanup(newSrv.Close)
	base = newSrv.URL
	oldOpen := OpenURL
	OpenURL = func(string) error { return nil }
	t.Cleanup(func() { OpenURL = oldOpen })

	path := filepath.Join(t.TempDir(), "desktop.json")
	if err := config.Save(path, config.File{Version: 1, Server: oldURL, Language: "en", Theme: "system", Mounts: []config.Mount{}}); err != nil {
		t.Fatal(err)
	}
	secrets = secret.New()
	oldKey, _ = secret.NormalizeServerOrigin(oldURL)
	newKey, _ = secret.NormalizeServerOrigin(base)
	if err := secrets.Set(oldKey, "old-origin-token"); err != nil {
		t.Fatal(err)
	}
	svc = NewAuth(nil, path, secrets)
	svc.waitFlow = func(context.Context, *client.Client, signin.Started) (string, time.Time, error) {
		return "new-token", time.Now().Add(time.Hour), nil
	}
	if _, err := svc.Begin(base); err != nil {
		t.Fatal(err)
	}
	svc.wg.Wait()
	return
}

func TestBeginToNewOriginRevokesAndDeletesOldToken(t *testing.T) {
	revoked, secrets, oldKey, newKey, svc := beginToNewOrigin(t, true)
	select {
	case got := <-revoked:
		if got != "Bearer old-origin-token" {
			t.Fatalf("old origin revoke header = %q", got)
		}
	default:
		t.Fatal("the old origin's token was not revoked on its server")
	}
	if tok, _ := secrets.Get(oldKey); tok != "" {
		t.Fatalf("old origin token still in the keychain: %q", tok)
	}
	if tok, _ := secrets.Get(newKey); tok != "new-token" || !svc.Status().SignedIn {
		t.Fatalf("new token=%q status=%+v", tok, svc.Status())
	}
}

func TestBeginToNewOriginDeletesOldTokenWhenOldServerIsDown(t *testing.T) {
	_, secrets, oldKey, newKey, svc := beginToNewOrigin(t, false)
	if tok, _ := secrets.Get(oldKey); tok != "" {
		t.Fatalf("old origin token still in the keychain: %q", tok)
	}
	if tok, _ := secrets.Get(newKey); tok != "new-token" || !svc.Status().SignedIn {
		t.Fatalf("sign-in did not finish: token=%q status=%+v", tok, svc.Status())
	}
}

// A drive that is not set to mount by itself still mounts when its start waited for the server.
func TestManualMountWaitsAndMountsWhenServerAnswers(t *testing.T) {
	ms := &modalServer{}
	ms.mode.Store(serverOK)
	mounts, auth, _, _ := setupLifecycle(t, false, ms.handler)
	auth.retryFirst, auth.retryMax = 5*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { auth.Shutdown() })
	eng := &silentEngine{}
	mounts.engine = eng
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()
	if err := mounts.Mount(mountID); err == nil || err.Error() != "serverNotAnswering" {
		t.Fatalf("Mount error = %v", err)
	}
	eng.up.Store(true)
	eventually(t, "the manual drive to mount", func() bool { return mounts.States()[mountID].Mounted })
}

func TestSignOutFailureWhileWaitingKeepsAsking(t *testing.T) {
	mounts, auth, _, ms, eng := waitingSetup(t, serverDrop)
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	if err := auth.SignOut(); err == nil {
		t.Fatal("sign-out reached a silent server and did not fail")
	}
	if !auth.Status().Waiting || !auth.Status().SignedIn {
		t.Fatalf("status after a failed sign-out: %+v", auth.Status())
	}
	ms.mode.Store(serverOK)
	eventually(t, "waiting to end", func() bool { return !auth.Status().Waiting })
	eventually(t, "the mount", func() bool { return eng.started() == 1 && mounts.States()[mountID].Mounted })
}

func TestRestoreOtherAPIErrorDoesNotWait(t *testing.T) {
	_, auth, secrets, ms, eng := waitingSetup(t, server409)
	if err := auth.Restore(); err == nil {
		t.Fatal("Restore hid a 409 from whoami")
	}
	st := auth.Status()
	key, _ := secret.NormalizeServerOrigin(auth.server)
	if tok, _ := secrets.Get(key); tok != "device-token" || st.Waiting || st.SignedIn {
		t.Fatalf("token=%q status=%+v", tok, st)
	}
	n := ms.whoami.Load()
	time.Sleep(60 * time.Millisecond)
	if ms.whoami.Load() != n || eng.started() != 0 {
		t.Fatal("a retry started after a 409")
	}
}

func TestWaitingStopsOnOtherAPIError(t *testing.T) {
	_, auth, secrets, ms, eng := waitingSetup(t, server503)
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	ms.mode.Store(server409)
	eventually(t, "waiting to stop", func() bool { return !auth.Status().Waiting })
	n := ms.whoami.Load()
	time.Sleep(60 * time.Millisecond)
	key, _ := secret.NormalizeServerOrigin(auth.Status().Server)
	if tok, _ := secrets.Get(key); tok != "device-token" || auth.Status().SignedIn || ms.whoami.Load() != n || eng.started() != 0 {
		t.Fatalf("token=%q status=%+v", tok, auth.Status())
	}
}
