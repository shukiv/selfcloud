// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/secret"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/signin"
	"github.com/zalando/go-keyring"
)

func TestVerificationURLMustBeSameHostAndSafeScheme(t *testing.T) {
	tests := []struct {
		name, server, verification string
		ok                         bool
	}{{"same https host", "https://cloud.example", "https://cloud.example/approve", true}, {"another host", "https://cloud.example", "https://evil.example/approve", false}, {"remote http", "https://cloud.example", "http://cloud.example/approve", false}, {"loopback http", "http://127.0.0.1:3210", "http://127.0.0.1:3210/approve", true}, {"different loopback port", "http://127.0.0.1:3210", "http://127.0.0.1:3211/approve", false}}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := validateVerification(tc.server, tc.verification)
			if (err == nil) != tc.ok {
				t.Fatalf("validateVerification error = %v", err)
			}
		})
	}
}

func TestBeginRejectsUntrustedVerificationWithoutOpening(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"device_code":"device-secret","user_code":"ABCD-EFGH","verification_url":"https://other.example/approve","interval":1,"expires_in":600}`))
	}))
	defer srv.Close()
	called := false
	old := OpenURL
	OpenURL = func(string) error { called = true; return nil }
	defer func() { OpenURL = old }()
	svc := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secret.New())
	result, err := svc.Begin(srv.URL)
	if err == nil {
		t.Fatal("Begin accepted an unrelated verification host")
	}
	if called {
		t.Fatal("browser opener was called for an untrusted URL")
	}
	if result.UserCode != "" || result.VerificationURL != "" {
		t.Fatalf("failed Begin returned data: %#v", result)
	}
}

func TestSignOutRevokesAndDeletesKeychainEntry(t *testing.T) {
	keyring.MockInit()
	var bearer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/cli/revoke" {
			t.Errorf("path %q", r.URL.Path)
		}
		bearer = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	secrets := secret.New()
	if e := secrets.Set(srv.URL, "device-secret"); e != nil {
		t.Fatal(e)
	}
	svc := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secrets)
	svc.server = srv.URL
	svc.status = Status{SignedIn: true, Server: srv.URL}
	if e := svc.SignOut(); e != nil {
		t.Fatal(e)
	}
	if bearer != "Bearer device-secret" {
		t.Fatalf("revoke authorization %q", bearer)
	}
	if svc.Status().SignedIn {
		t.Fatal("status stayed signed in")
	}
	got, e := secrets.Get(srv.URL)
	if e != nil || got != "" {
		t.Fatalf("token after sign out %q %v", got, e)
	}
	if strings.Contains(svc.Status().Server, "device-secret") {
		t.Fatal("token leaked into status")
	}
}

func TestAuthBeginApprovalAndRefusalNeverReturnToken(t *testing.T) {
	for _, tc := range []struct {
		name     string
		wait     func(context.Context, *client.Client, signin.Started) (string, time.Time, error)
		signedIn bool
	}{{"approved", func(context.Context, *client.Client, signin.Started) (string, time.Time, error) {
		return "device-secret", time.Now().Add(time.Hour), nil
	}, true}, {"expired", signin.Wait, false}, {"denied", signin.Wait, false}} {
		t.Run(tc.name, func(t *testing.T) {
			keyring.MockInit()
			base := ""
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/auth/cli/start":
					w.WriteHeader(http.StatusCreated)
					_, _ = w.Write([]byte(`{"device_code":"opaque-device-code","user_code":"ABCD-EFGH","verification_url":"` + base + `/approve","interval":1,"expires_in":600}`))
				case "/api/v1/whoami":
					_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"Ann"}}`))
				case "/api/v1/auth/cli/poll":
					w.WriteHeader(http.StatusBadRequest)
					code := "expired_token"
					if tc.name == "denied" {
						code = "access_denied"
					}
					_, _ = w.Write([]byte(`{"error":{"code":"` + code + `","message":"sign-in ended"}}`))
				default:
					w.WriteHeader(http.StatusNoContent)
				}
			}))
			defer srv.Close()
			base = srv.URL
			old := OpenURL
			OpenURL = func(string) error { return nil }
			defer func() { OpenURL = old }()
			svc := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secret.New())
			type emitted struct {
				Name string
				Data any
			}
			events := make(chan emitted, 8)
			svc.emitEvent = func(name string, data any) { events <- emitted{Name: name, Data: data} }
			svc.waitFlow = tc.wait
			begin, e := svc.Begin(base)
			if e != nil {
				t.Fatal(e)
			}
			payload, e := json.Marshal(struct {
				Begin  BeginResult
				Status Status
			}{begin, svc.Status()})
			if e != nil {
				t.Fatal(e)
			}
			if strings.Contains(string(payload), "device-secret") || strings.Contains(string(payload), "opaque-device-code") {
				t.Fatalf("secret appeared in returned JSON: %s", payload)
			}
			deadline := time.Now().Add(2 * time.Second)
			for svc.Status().SignedIn != tc.signedIn && time.Now().Before(deadline) {
				time.Sleep(time.Millisecond)
			}
			if svc.Status().SignedIn != tc.signedIn {
				t.Fatalf("status %+v, signed in wanted %v", svc.Status(), tc.signedIn)
			}
			time.Sleep(10 * time.Millisecond)
			sawAuth := false
		drainEvents:
			for {
				select {
				case event := <-events:
					payload, marshalErr := json.Marshal(event)
					if marshalErr != nil {
						t.Fatal(marshalErr)
					}
					if strings.Contains(string(payload), "device-secret") || strings.Contains(string(payload), "opaque-device-code") {
						t.Fatalf("secret appeared in emitted %s event: %s", event.Name, payload)
					}
					sawAuth = sawAuth || (event.Name == "auth" && tc.signedIn)
				default:
					if tc.signedIn && !sawAuth {
						t.Fatal("approval did not emit an auth event")
					}
					break drainEvents
				}
			}
			svc.wg.Wait()
			after, _ := json.Marshal(svc.Status())
			if strings.Contains(string(after), "device-secret") {
				t.Fatalf("token leaked in status: %s", after)
			}
		})
	}
}

func TestAuthWaitHandlesSlowDown(t *testing.T) {
	keyring.MockInit()
	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/cli/start":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"device_code":"opaque-device-code","user_code":"ABCD-EFGH","verification_url":"` + srvURL(r) + `/approve","interval":1,"expires_in":600}`))
		case "/api/v1/auth/cli/poll":
			if polls.Add(1) == 1 {
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":{"code":"slow_down","message":"wait longer"}}`))
				return
			}
			_, _ = w.Write([]byte(`{"token":"device-secret","expires_at":"2099-01-01T00:00:00Z"}`))
		case "/api/v1/whoami":
			_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"Ann"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	old := OpenURL
	OpenURL = func(string) error { return nil }
	defer func() { OpenURL = old }()
	svc := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secret.New())
	if _, err := svc.Begin(srv.URL); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(12 * time.Second)
	for !svc.Status().SignedIn && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !svc.Status().SignedIn || polls.Load() != 2 {
		t.Fatalf("status=%+v polls=%d", svc.Status(), polls.Load())
	}
	svc.wg.Wait()
}

func srvURL(r *http.Request) string {
	return "http://" + r.Host
}

func TestAuthCancelStopsPendingFlow(t *testing.T) {
	keyring.MockInit()
	base := ""
	revoked := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/cli/start":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"device_code":"opaque-device-code","user_code":"ABCD-EFGH","verification_url":"` + base + `/approve","interval":1,"expires_in":600}`))
		case "/api/v1/auth/cli/revoke":
			revoked <- struct{}{}
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	base = srv.URL
	old := OpenURL
	OpenURL = func(string) error { return nil }
	defer func() { OpenURL = old }()
	svc := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secret.New())
	emitted := make(chan string, 4)
	svc.emitEvent = func(name string, data any) {
		payload, _ := json.Marshal(struct {
			Name string
			Data any
		}{name, data})
		emitted <- string(payload)
	}
	started := make(chan struct{})
	svc.waitFlow = func(ctx context.Context, _ *client.Client, _ signin.Started) (string, time.Time, error) {
		close(started)
		<-ctx.Done()
		return "late-token", time.Now().Add(time.Hour), nil
	}
	if _, e := svc.Begin(base); e != nil {
		t.Fatal(e)
	}
	<-started
	svc.Cancel()
	select {
	case <-revoked:
	case <-time.After(2 * time.Second):
		t.Fatal("cancelled approved token was not revoked")
	}
	svc.wg.Wait()
	key, _ := secret.NormalizeServerOrigin(base)
	token, e := svc.secrets.Get(key)
	if e != nil || token != "" {
		t.Fatalf("cancel stored token %q (%v)", token, e)
	}
	select {
	case payload := <-emitted:
		t.Fatalf("cancel emitted an auth event: %s", payload)
	default:
	}
}

func TestUnavailableKeychainKeepsTokenOnlyInMemory(t *testing.T) {
	keyring.MockInitWithError(errors.New("org.freedesktop.DBus.Error.ServiceUnknown: no keychain service"))
	base := ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"device_code":"opaque-device-code","user_code":"ABCD-EFGH","verification_url":"` + base + `/approve","interval":1,"expires_in":600}`))
	}))
	defer srv.Close()
	base = srv.URL
	old := OpenURL
	OpenURL = func(string) error { return nil }
	defer func() { OpenURL = old }()
	path := filepath.Join(t.TempDir(), "Selfcloud", "desktop.json")
	secrets := secret.New()
	svc := NewAuth(nil, path, secrets)
	svc.waitFlow = func(context.Context, *client.Client, signin.Started) (string, time.Time, error) {
		return "device-secret", time.Now().Add(time.Hour), nil
	}
	if _, e := svc.Begin(base); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !svc.Status().SignedIn && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !svc.Status().SignedIn {
		t.Fatal("approval did not finish")
	}
	svc.wg.Wait()
	if svc.KeychainAvailable() {
		t.Fatal("unavailable keychain reported available")
	}
	key, _ := secret.NormalizeServerOrigin(base)
	token, e := secrets.Get(key)
	if e != nil || token != "device-secret" {
		t.Fatalf("memory token %q (%v)", token, e)
	}
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(string(data), "device-secret") {
		t.Fatal("settings file contains device token")
	}
	entries, e := os.ReadDir(filepath.Dir(path))
	if e != nil {
		t.Fatal(e)
	}
	if len(entries) != 1 || entries[0].Name() != "desktop.json" {
		t.Fatalf("unexpected config files: %+v", entries)
	}
}

func TestRestoreKeepsSignedInStateOfflineAndDeletesDeniedToken(t *testing.T) {
	for _, denied := range []bool{false, true} {
		t.Run(map[bool]string{false: "offline", true: "denied"}[denied], func(t *testing.T) {
			keyring.MockInit()
			path := filepath.Join(t.TempDir(), "desktop.json")
			var server *httptest.Server
			if denied {
				server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusUnauthorized)
					_, _ = w.Write([]byte(`{"error":{"code":"invalid_token","message":"denied"}}`))
				}))
			} else {
				server = httptest.NewServer(http.NotFoundHandler())
			}
			serverURL := server.URL
			settings := config.File{Version: 1, Server: serverURL, Language: "en", Theme: "system", Mounts: []config.Mount{}}
			if err := config.Save(path, settings); err != nil {
				t.Fatal(err)
			}
			secrets := secret.New()
			key, _ := secret.NormalizeServerOrigin(serverURL)
			if err := secrets.Set(key, "known-token"); err != nil {
				t.Fatal(err)
			}
			svc := NewAuth(nil, path, secrets)
			t.Cleanup(svc.Shutdown) // the offline Restore starts the wait loop; stop it before the next MockInit
			if !denied {
				server.Close()
			}
			if err := svc.Restore(); err != nil {
				t.Fatal(err)
			}
			stored, err := secrets.Get(key)
			if err != nil {
				t.Fatal(err)
			}
			if denied {
				if stored != "" || svc.Status().SignedIn {
					t.Fatalf("denied token retained or signed in: token=%q status=%+v", stored, svc.Status())
				}
			} else if stored != "known-token" || !svc.Status().SignedIn {
				t.Fatalf("offline restore lost session: token=%q status=%+v", stored, svc.Status())
			}
			server.Close()
		})
	}
}

func TestRestoreConcurrentWithStatusAndSignOut(t *testing.T) {
	keyring.MockInit()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/whoami":
			_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"Dana Levi"}}`))
		case "/api/v1/auth/cli/revoke":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	path := filepath.Join(t.TempDir(), "desktop.json")
	if err := config.Save(path, config.File{Version: 1, Server: srv.URL, Language: "en", Theme: "system"}); err != nil {
		t.Fatal(err)
	}
	secrets := secret.New()
	key, err := secret.NormalizeServerOrigin(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if err := secrets.Set(key, "known-token"); err != nil {
		t.Fatal(err)
	}
	svc := NewAuth(nil, path, secrets)
	start := make(chan struct{})
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		<-start
		for range 40 {
			if err := svc.Restore(); err != nil {
				errs <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for range 80 {
			_ = svc.Status()
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for range 40 {
			if err := svc.SignOut(); err != nil {
				errs <- err
				return
			}
		}
	}()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent auth operation: %v", err)
	}
}

func TestDiscardTokenDoesNotDeleteReplacementToken(t *testing.T) {
	keyring.MockInit()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) }))
	defer srv.Close()
	secrets := secret.New()
	key, _ := secret.NormalizeServerOrigin(srv.URL)
	if err := secrets.Set(key, "new-token"); err != nil {
		t.Fatal(err)
	}
	svc := NewAuth(nil, filepath.Join(t.TempDir(), "settings.json"), secrets)
	svc.discardToken(srv.URL, key, "old-token")
	got, err := secrets.Get(key)
	if err != nil || got != "new-token" {
		t.Fatalf("replacement token deleted: %q, %v", got, err)
	}
}

func TestBeginRevokesPreviouslyStoredTokenBeforeSavingNewToken(t *testing.T) {
	keyring.MockInit()
	base := ""
	var revoked string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/auth/cli/start":
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"device_code":"new-device","user_code":"ABCD-EFGH","verification_url":"` + base + `/approve","interval":1,"expires_in":600}`))
		case "/api/v1/auth/cli/revoke":
			revoked = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusNoContent)
		case "/api/v1/whoami":
			_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"Ann"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	base = srv.URL
	oldOpen := OpenURL
	OpenURL = func(string) error { return nil }
	defer func() { OpenURL = oldOpen }()

	secrets := secret.New()
	key, _ := secret.NormalizeServerOrigin(base)
	if err := secrets.Set(key, "old-token"); err != nil {
		t.Fatal(err)
	}
	service := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secrets)
	service.waitFlow = func(context.Context, *client.Client, signin.Started) (string, time.Time, error) {
		return "new-token", time.Now().Add(time.Hour), nil
	}
	if _, err := service.Begin(base); err != nil {
		t.Fatal(err)
	}
	service.wg.Wait()
	if revoked != "Bearer old-token" {
		t.Fatalf("previous token revoke header = %q", revoked)
	}
	stored, err := secrets.Get(key)
	if err != nil || stored != "new-token" {
		t.Fatalf("stored token = %q, %v", stored, err)
	}
}

func TestSignOutLocalOnlyDeletesTokenWithoutContactingServer(t *testing.T) {
	keyring.MockInit()
	secrets := secret.New()
	key, _ := secret.NormalizeServerOrigin("http://127.0.0.1:1")
	if err := secrets.Set(key, "device-token"); err != nil {
		t.Fatal(err)
	}
	service := NewAuth(nil, filepath.Join(t.TempDir(), "desktop.json"), secrets)
	service.server = "http://127.0.0.1:1"
	service.status = Status{SignedIn: true, Server: service.server}
	if err := service.SignOutLocalOnly(); err != nil {
		t.Fatal(err)
	}
	stored, err := secrets.Get(key)
	if err != nil || stored != "" {
		t.Fatalf("local-only sign out retained token %q: %v", stored, err)
	}
	if service.Status().SignedIn {
		t.Fatal("local-only sign out left the app signed in")
	}
}
