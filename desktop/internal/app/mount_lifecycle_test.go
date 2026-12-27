// SPDX-License-Identifier: AGPL-3.0-or-later
package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/desktop/internal/config"
	"github.com/shukiv/selfcloud/desktop/internal/engine"
	"github.com/shukiv/selfcloud/desktop/internal/secret"
	"github.com/zalando/go-keyring"
)

type countingEngine struct {
	mu            sync.Mutex
	starts, stops int
	spooled       int
	spooledErr    error
	spooledSeq    []int // when set, each Spooled call returns the next value
}
type countingRunning struct {
	e    *countingEngine
	once sync.Once
}

func (e *countingEngine) Spooled(string) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.spooledSeq) > 0 {
		n := e.spooledSeq[0]
		e.spooledSeq = e.spooledSeq[1:]
		return n, e.spooledErr
	}
	return e.spooled, e.spooledErr
}
func (e *countingEngine) Available() (bool, string) { return true, "" }
func (e *countingEngine) Start(context.Context, config.Mount, string, string) (engine.Running, error) {
	e.mu.Lock()
	e.starts++
	e.mu.Unlock()
	return &countingRunning{e: e}, nil
}
func (r *countingRunning) Stop(context.Context) error {
	r.once.Do(func() { r.e.mu.Lock(); r.e.stops++; r.e.mu.Unlock() })
	return nil
}
func (r *countingRunning) State() engine.State   { return engine.State{Mounted: true} }
func (r *countingRunning) Summary() engine.State { return engine.State{Mounted: true} }

func setupLifecycle(t *testing.T, auto bool, handler http.HandlerFunc) (*MountService, *AuthService, *secret.Store, string) {
	t.Helper()
	keyring.MockInit()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "desktop.json")
	target := filepath.Join(t.TempDir(), "mount")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	file := config.File{Version: 1, Server: server.URL, Language: "en", Theme: "system", Mounts: []config.Mount{{ID: "0123456789ab", What: "drive", Name: "drive", Path: target, AutoMount: auto, CacheGiB: 1}}}
	if err := config.Save(path, file); err != nil {
		t.Fatal(err)
	}
	secrets := secret.New()
	if err := secrets.Set(server.URL, "device-token"); err != nil {
		t.Fatal(err)
	}
	auth := NewAuth(nil, path, secrets)
	auth.server = server.URL
	engine := &countingEngine{}
	mounts := NewMounts(path, engine, secrets, auth, nil)
	return mounts, auth, secrets, server.URL
}

func TestAutoMountAfterRestore(t *testing.T) {
	mounts, auth, _, _ := setupLifecycle(t, true, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"kind":"user","user":{"id":"usr_01234567890123456789012345","name":"A"}}`))
	})
	if err := auth.Restore(); err != nil {
		t.Fatal(err)
	}
	states := mounts.States()
	if !states["0123456789ab"].Mounted {
		t.Fatalf("states after restore: %+v", states)
	}
}

func TestSignOutUnmountsBeforeRevoking(t *testing.T) {
	var eng *countingEngine
	mounts, auth, _, _ := setupLifecycle(t, false, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/auth/cli/revoke" {
			http.NotFound(w, r)
			return
		}
		eng.mu.Lock()
		stopped := eng.stops
		eng.mu.Unlock()
		if stopped == 0 {
			w.WriteHeader(http.StatusConflict)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	eng = mounts.engine.(*countingEngine)
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()
	if err := mounts.Mount("0123456789ab"); err != nil {
		t.Fatal(err)
	}
	if err := auth.SignOut(); err != nil {
		t.Fatal(err)
	}
	if mounts.States()["0123456789ab"].Mounted {
		t.Fatal("mount remains after sign out")
	}
}

func TestMountUnmountStatesConcurrent(t *testing.T) {
	mounts, auth, _, _ := setupLifecycle(t, false, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	auth.mu.Lock()
	auth.status = Status{SignedIn: true, Server: auth.server}
	auth.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 20; n++ {
				_ = mounts.Mount("0123456789ab")
				_ = mounts.States()
				_ = mounts.Unmount("0123456789ab")
			}
		}()
	}
	wg.Wait()
	if mounts.States()["0123456789ab"].Mounted {
		t.Fatal("mount remains after concurrent unmount")
	}
}
