// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
)

func TestMountIdentityRequiresServerIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/whoami" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"user":{"id":"usr_mount_test"}}`))
	}))
	defer server.Close()
	c, err := client.New(client.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := MountIdentity(c)
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("identity=%q err=%v", got, err)
	}
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer failed.Close()
	c, err = client.New(client.Options{BaseURL: failed.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got, err = MountIdentity(c); err == nil || got != "" || !strings.Contains(err.Error(), "did not identify") {
		t.Fatalf("failed identity=%q err=%v", got, err)
	}
}

func TestMountIdentitySeparatesSpoolsAndRestoresOnlyMatchingIdentity(t *testing.T) {
	cache := t.TempDir()
	identityA, identityB := "server\x00user:a", "server\x00user:b"
	if spoolDirectory(cache, identityA) == spoolDirectory(cache, identityB) {
		t.Fatal("different identities selected the same spool directory")
	}
	if err := os.MkdirAll(spoolDirectory(cache, identityA), 0700); err != nil {
		t.Fatal(err)
	}
	rec := spoolRecord{ID: "0123456789abcdef0123456789abcdef", Folder: "fld_test", ParentRoute: "/", Name: "pending.txt", State: "queued", Closed: true, Size: 7}
	b, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spoolDirectory(cache, identityA), rec.ID+".json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(spoolDirectory(cache, identityA), rec.ID+".data"), []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	block := func(ctx context.Context, _ time.Duration) error { <-ctx.Done(); return ctx.Err() }
	first, err := New(newFake(), Options{CacheDir: cache, Identity: identityA, SpoolQuiet: time.Hour, Sleep: block, SpoolReserve: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if len(first.spools) != 1 {
		t.Fatalf("identity A restored %d spools, want 1", len(first.spools))
	}
	second, err := New(newFake(), Options{CacheDir: cache, Identity: identityB, SpoolQuiet: time.Hour, Sleep: block, SpoolReserve: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if len(second.spools) != 0 {
		t.Fatalf("identity B restored %d spools left by A, want 0", len(second.spools))
	}
	if first.spoolDir == second.spoolDir {
		t.Fatal("mounts with different identities share a spool directory")
	}
}

func TestDefaultSpoolDirectoryMatchesLegacyAdoptionDirectory(t *testing.T) {
	cache := t.TempDir()
	f, err := New(newFake(), Options{CacheDir: cache, Identity: legacySpoolIdentity, SpoolReserve: 0})
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	legacyDir := spoolDirectory(cache, legacySpoolIdentity)
	if f.spoolDir != legacyDir {
		t.Fatalf("default spool = %q, legacy adoption spool = %q", f.spoolDir, legacyDir)
	}
	if info, err := os.Stat(legacyDir); err != nil || !info.IsDir() {
		t.Fatalf("default spool directory: info=%v err=%v", info, err)
	}
}

func TestNewRequiresIdentityForWritableMount(t *testing.T) {
	cache := t.TempDir()
	if f, err := New(newFake(), Options{CacheDir: cache}); err == nil {
		f.Close()
		t.Fatal("New accepted a writable mount without an account identity")
	} else if err.Error() != "a writable mount needs the account identity" {
		t.Fatalf("New error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(cache, "spool")); !os.IsNotExist(err) {
		t.Fatalf("New created a spool without an identity: %v", err)
	}
	f, err := New(newFake(), Options{CacheDir: cache, ReadOnly: true})
	if err != nil {
		t.Fatalf("read-only New without identity: %v", err)
	}
	f.Close()
}

func TestAdoptLegacySpoolRestoresAndUploadsOnce(t *testing.T) {
	cache := t.TempDir()
	first, api, parent := writeTree(t, Options{CacheDir: cache, Identity: legacySpoolIdentity, SpoolQuiet: time.Hour, SpoolReserve: 0,
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: blockSpoolUploadUntilClose})
	legacyDir := first.spoolDir
	for _, name := range []string{"leftover-a.txt", "leftover-b.txt"} {
		attr, handle, errno := first.Create(context.Background(), parent, name)
		if errno != 0 {
			t.Fatal(errno)
		}
		if _, errno = first.Write(handle, 0, []byte("unsent "+name)); errno != 0 {
			t.Fatal(errno)
		}
		if name == "leftover-a.txt" {
			first.mu.Lock()
			spool := first.spools[attr.Ino]
			spool.TargetName = "server-leftover-a.txt"
			first.mu.Unlock()
			if err := first.saveSpool(spool); err != nil {
				t.Fatal(err)
			}
		}
		if errno = first.Release(handle); errno != 0 {
			t.Fatal(errno)
		}
	}
	first.Close()

	identity := "https://server.invalid\x00user:account-one"
	var notes []string
	if err := AdoptLegacySpool(cache, identity, func(s string) { notes = append(notes, s) }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(legacyDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("legacy spool still exists after adoption: %v", err)
	}
	if len(notes) != 2 || !strings.Contains(strings.Join(notes, ","), "server-leftover-a.txt") || !strings.Contains(strings.Join(notes, ","), "leftover-b.txt") {
		t.Fatalf("adoption notes = %q, want one note per target file", notes)
	}

	mounted, err := New(api, Options{CacheDir: cache, Identity: identity, SpoolQuiet: -1, SpoolReserve: 0,
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatal(err)
	}
	waitNoPending(t, mounted)
	mounted.Close()
	api.mu.Lock()
	var uploaded []string
	for _, target := range api.createTargets {
		uploaded = append(uploaded, target.Name)
	}
	api.mu.Unlock()
	if !strings.Contains(strings.Join(uploaded, ","), "server-leftover-a.txt") || !strings.Contains(strings.Join(uploaded, ","), "leftover-b.txt") {
		t.Fatalf("uploaded targets = %q", uploaded)
	}

	var secondNotes []string
	if err := AdoptLegacySpool(cache, "https://server.invalid\x00user:account-two", func(s string) { secondNotes = append(secondNotes, s) }); err != nil {
		t.Fatal(err)
	}
	if len(secondNotes) != 0 {
		t.Fatalf("second adoption notes = %q, want none", secondNotes)
	}
}

func TestAdoptLegacySpoolKeepsDamagedRecordAndMountsGoodWrites(t *testing.T) {
	cache := t.TempDir()
	first, api, parent := writeTree(t, Options{CacheDir: cache, Identity: legacySpoolIdentity, SpoolQuiet: time.Hour, SpoolReserve: 0,
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }, Sleep: blockSpoolUploadUntilClose})
	legacyDir := first.spoolDir
	_, handle, errno := first.Create(context.Background(), parent, "good-leftover.txt")
	if errno != 0 {
		t.Fatal(errno)
	}
	if _, errno = first.Write(handle, 0, []byte("good data")); errno != 0 {
		t.Fatal(errno)
	}
	if errno = first.Release(handle); errno != 0 {
		t.Fatal(errno)
	}
	first.Close()

	const damagedID = "damaged-record"
	damagedRecord := filepath.Join(legacyDir, damagedID+".json")
	damagedData := filepath.Join(legacyDir, damagedID+".data")
	orphanData := filepath.Join(legacyDir, "orphan.data")
	if err := os.WriteFile(damagedRecord, []byte("{not json"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(damagedData, []byte("keep me"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphanData, []byte("keep orphan"), 0600); err != nil {
		t.Fatal(err)
	}

	identity := "https://server.invalid\x00user:account-mixed"
	var notes []string
	if err := AdoptLegacySpool(cache, identity, func(s string) { notes = append(notes, s) }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(damagedRecord); err != nil {
		t.Fatalf("damaged record was not retained: %v", err)
	}
	if data, err := os.ReadFile(damagedData); err != nil || string(data) != "keep me" {
		t.Fatalf("damaged data = %q err=%v", data, err)
	}
	if data, err := os.ReadFile(orphanData); err != nil || string(data) != "keep orphan" {
		t.Fatalf("orphan data = %q err=%v", data, err)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, ".lock")); err != nil {
		t.Fatalf("legacy lock was removed while damaged files remain: %v", err)
	}
	joinedNotes := strings.Join(notes, "\n")
	if !strings.Contains(joinedNotes, "damaged-record.json") || !strings.Contains(joinedNotes, "invalid record") || !strings.Contains(joinedNotes, "previous spool folder") {
		t.Fatalf("notes do not explain retained damaged record: %q", notes)
	}
	if !strings.Contains(joinedNotes, "adopted pending write: good-leftover.txt") {
		t.Fatalf("good record was not noted as adopted: %q", notes)
	}
	if !strings.Contains(joinedNotes, "orphan.data") || !strings.Contains(joinedNotes, "no matching record") {
		t.Fatalf("orphan data was not reported: %q", notes)
	}

	mounted, err := New(api, Options{CacheDir: cache, Identity: identity, SpoolQuiet: -1, SpoolReserve: 0,
		FreeBytes: func(string) (uint64, error) { return 1 << 40, nil }})
	if err != nil {
		t.Fatalf("mount with a damaged legacy record: %v", err)
	}
	waitNoPending(t, mounted)
	mounted.Close()
	api.mu.Lock()
	var uploaded []string
	for _, target := range api.createTargets {
		uploaded = append(uploaded, target.Name)
	}
	api.mu.Unlock()
	if !strings.Contains(strings.Join(uploaded, ","), "good-leftover.txt") {
		t.Fatalf("good leftover was not uploaded: %q", uploaded)
	}
}

func TestAdoptLegacySpoolKeepsBothFilesOnNameCollision(t *testing.T) {
	cache := t.TempDir()
	legacy := spoolDirectory(cache, legacySpoolIdentity)
	target := spoolDirectory(cache, "server\x00user:a")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	const collisionID = "0123456789abcdef0123456789abcdef"
	legacyRecord := spoolRecord{ID: collisionID, Folder: "fld_test", ParentRoute: "/", Name: "legacy.txt", Size: 6, State: "queued", Closed: true}
	existingRecord := spoolRecord{ID: collisionID, Folder: "fld_test", ParentRoute: "/", Name: "existing.txt", Size: 8, State: "queued", Closed: true}
	writeTestSpoolPair(t, legacy, legacyRecord, "legacy")
	writeTestSpoolPair(t, target, existingRecord, "existing")
	var notes []string
	if err := AdoptLegacySpool(cache, "server\x00user:a", func(note string) { notes = append(notes, note) }); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	var records int
	var foundExisting bool
	var foundLegacy bool
	fileData := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		recordBytes, err := os.ReadFile(filepath.Join(target, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var got spoolRecord
		if err := json.Unmarshal(recordBytes, &got); err != nil {
			t.Fatal(err)
		}
		records++
		foundExisting = foundExisting || got.Name == existingRecord.Name
		foundLegacy = foundLegacy || got.Name == legacyRecord.Name
		data, err := os.ReadFile(filepath.Join(target, got.ID+".data"))
		if err != nil {
			t.Fatal(err)
		}
		fileData[got.Name] = string(data)
	}
	if records != 1 || !foundExisting || foundLegacy {
		t.Fatalf("target spool records=%d existing=%v adopted=%v", records, foundExisting, foundLegacy)
	}
	if fileData[existingRecord.Name] != "existing" {
		t.Fatalf("target spool data = %v", fileData)
	}
	if len(notes) == 0 || !strings.Contains(strings.Join(notes, " "), "kept previous spool") {
		t.Fatalf("stale legacy spool note = %v", notes)
	}
	if _, err := os.Stat(filepath.Join(legacy, legacyRecord.ID+".json")); err != nil {
		t.Fatalf("stale legacy record was removed: %v", err)
	}
}

func TestAdoptLegacySpoolDoesNotAdoptSamePairTwice(t *testing.T) {
	cache := t.TempDir()
	legacy := spoolDirectory(cache, legacySpoolIdentity)
	target := spoolDirectory(cache, "server\x00user:a")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	const spoolID = "1123456789abcdef0123456789abcdef"
	record := spoolRecord{ID: spoolID, Folder: "fld_test", ParentRoute: "/", Name: "legacy.txt", Size: 6, State: "queued", Closed: true}
	writeTestSpoolPair(t, legacy, record, "legacy")
	if err := AdoptLegacySpool(cache, "server\x00user:a", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	writeTestSpoolPair(t, legacy, record, "legacy")
	if err := AdoptLegacySpool(cache, "server\x00user:a", nil); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(target)
	if err != nil {
		t.Fatal(err)
	}
	var records int
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".json") {
			records++
		}
	}
	if records != 1 {
		t.Fatalf("target has %d spool records, want 1", records)
	}
	if _, err := os.Stat(filepath.Join(legacy, spoolID+".json")); !os.IsNotExist(err) {
		t.Fatalf("legacy pair remains after repeated adoption: %v", err)
	}
}

func writeTestSpoolPair(t *testing.T, dir string, record spoolRecord, data string) {
	t.Helper()
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, record.ID+".json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, record.ID+".data"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestMountIdentityWithRetry(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if requests < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"user":{"id":"usr_retry"}}`))
	}))
	defer server.Close()
	c, err := client.New(client.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	identity, err := MountIdentityWithRetry(context.Background(), c)
	if err != nil || !strings.Contains(identity, "user:usr_retry") || requests != 3 {
		t.Fatalf("identity=%q requests=%d err=%v", identity, requests, err)
	}
}

func TestMountIdentityRetryStopsWhenContextIsCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		cancel()
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	c, err := client.New(client.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := MountIdentityWithRetry(ctx, c); !errors.Is(err, context.Canceled) || requests != 1 {
		t.Fatalf("requests=%d err=%v, want one attempt and cancellation", requests, err)
	}
}

func TestAdoptLegacySpoolKeepsStaleChangedData(t *testing.T) {
	cache := t.TempDir()
	legacy := spoolDirectory(cache, legacySpoolIdentity)
	target := spoolDirectory(cache, "server\x00user:stale")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	const spoolID = "2123456789abcdef0123456789abcdef"
	record := spoolRecord{ID: spoolID, Folder: "fld_test", ParentRoute: "/", Name: "pending.txt", Size: 6, State: "queued", Closed: true}
	writeTestSpoolPair(t, legacy, record, "legacy")
	writeTestSpoolPair(t, target, record, "edited")
	var notes []string
	if err := AdoptLegacySpool(cache, "server\x00user:stale", func(note string) { notes = append(notes, note) }); err != nil {
		t.Fatal(err)
	}
	targetData, err := os.ReadFile(filepath.Join(target, spoolID+".data"))
	if err != nil || string(targetData) != "edited" {
		t.Fatalf("target data = %q, %v", targetData, err)
	}
	legacyData, err := os.ReadFile(filepath.Join(legacy, spoolID+".data"))
	if err != nil || string(legacyData) != "legacy" {
		t.Fatalf("legacy data = %q, %v", legacyData, err)
	}
	if len(notes) == 0 || !strings.Contains(strings.Join(notes, " "), "kept previous spool") {
		t.Fatalf("stale legacy spool note = %v", notes)
	}
}

func writeEnvelope(w http.ResponseWriter, status int) {
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":{"code":"unauthenticated","message":"no"}}`))
}

func TestServerNotAnswering(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"transport", &client.TransportError{}, true},
		{"429", &client.APIError{Status: 429}, true},
		{"500", &client.APIError{Status: 500}, true},
		{"503", &client.APIError{Status: 503}, true},
		{"401 no envelope", &client.APIError{Status: 401}, true},
		{"403 no envelope", &client.APIError{Status: 403}, true},
		{"wrapped 403 no envelope", fmt.Errorf("x: %w", &client.APIError{Status: 403}), true},
		{"401 envelope", &client.APIError{Status: 401, Code: "unauthenticated"}, false},
		{"403 envelope", &client.APIError{Status: 403, Code: "forbidden"}, false},
		{"400", &client.APIError{Status: 400}, false},
		{"404", &client.APIError{Status: 404}, false},
		{"409", &client.APIError{Status: 409}, false},
		{"plain", errors.New("boom"), false},
		{"nil", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := ServerNotAnswering(tc.err); got != tc.want {
				t.Fatalf("ServerNotAnswering(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestMountIdentitySeparatesNoAnswerFromNotIdentified(t *testing.T) {
	for _, tc := range []struct {
		name       string
		handler    http.HandlerFunc
		noAnswer   bool
		wantNoText string
	}{
		{"unavailable", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
		}, true, ""},
		{"too many requests", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		}, true, ""},
		{"server error", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) }, true, ""},
		{"refused token", func(w http.ResponseWriter, _ *http.Request) { writeEnvelope(w, http.StatusUnauthorized) }, false, "did not identify"},
		{"proxy 403", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusForbidden) }, true, ""},
		{"empty answer", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{}`)) }, false, "did not identify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(tc.handler)
			defer server.Close()
			c, err := client.New(client.Options{BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			_, err = MountIdentity(c)
			if err == nil || errors.Is(err, ErrServerNotAnswering) != tc.noAnswer {
				t.Fatalf("err=%v, want no-answer=%v", err, tc.noAnswer)
			}
			if tc.wantNoText != "" && !strings.Contains(err.Error(), tc.wantNoText) {
				t.Fatalf("err=%v", err)
			}
		})
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	c, err := client.New(client.Options{BaseURL: closed.URL})
	if err != nil {
		t.Fatal(err)
	}
	closed.Close()
	if _, err := MountIdentity(c); !errors.Is(err, ErrServerNotAnswering) {
		t.Fatalf("unreachable server: err=%v", err)
	}
}
