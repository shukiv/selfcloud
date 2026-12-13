// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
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
	got, err := mountIdentity(&conn.Conn{Client: c})
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("identity=%q err=%v", got, err)
	}
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer failed.Close()
	c, err = client.New(client.Options{BaseURL: failed.URL})
	if err != nil {
		t.Fatal(err)
	}
	if got, err = mountIdentity(&conn.Conn{Client: c}); err == nil || got != "" || !strings.Contains(err.Error(), "did not identify") {
		t.Fatalf("failed identity=%q err=%v", got, err)
	}
}

func TestMountReadOnlyRetrySucceedsInFstabMode(t *testing.T) {
	oldNow, oldSleep, oldDeadline := mountRetryClock, mountRetrySleep, mountRetryDeadline
	start := time.Unix(100, 0)
	now := start
	var sleeps []time.Duration
	mountRetryClock = func() time.Time { return now }
	mountRetrySleep = func(d time.Duration) { sleeps = append(sleeps, d); now = now.Add(d) }
	mountRetryDeadline = 80 * time.Second
	t.Cleanup(func() { mountRetryClock, mountRetrySleep, mountRetryDeadline = oldNow, oldSleep, oldDeadline })
	calls := 0
	readOnly, err := mountReadOnlyWithRetry(true, start, func() (bool, error) {
		calls++
		if calls < 3 {
			return false, &client.TransportError{Kind: client.KindUnreachable, Message: "cannot reach the server"}
		}
		return true, nil
	}, nil)
	if err != nil || !readOnly || calls != 3 {
		t.Fatalf("readOnly=%v err=%v calls=%d", readOnly, err, calls)
	}
	if !reflect.DeepEqual(sleeps, []time.Duration{time.Second, 2 * time.Second}) {
		t.Fatalf("sleeps=%v; want [1s 2s]", sleeps)
	}
}

func TestMountReadOnlyRetryStopsAtDeadline(t *testing.T) {
	oldNow, oldSleep, oldDeadline := mountRetryClock, mountRetrySleep, mountRetryDeadline
	start := time.Unix(200, 0)
	now := start
	var sleeps []time.Duration
	var attempts []time.Time
	mountRetryClock = func() time.Time { return now }
	mountRetrySleep = func(d time.Duration) { sleeps = append(sleeps, d); now = now.Add(d) }
	mountRetryDeadline = 80 * time.Second
	t.Cleanup(func() { mountRetryClock, mountRetrySleep, mountRetryDeadline = oldNow, oldSleep, oldDeadline })
	calls := 0
	var lastErr error
	_, err := mountReadOnlyWithRetry(true, start, func() (bool, error) {
		calls++
		attempts = append(attempts, now)
		lastErr = &client.TransportError{Kind: client.KindUnreachable, Message: fmt.Sprintf("unavailable %d", calls)}
		return false, lastErr
	}, nil)
	if err != lastErr {
		t.Fatalf("error=%v; want last error %v", err, lastErr)
	}
	if now.Sub(start) != mountRetryDeadline {
		t.Fatalf("clock elapsed %s; want exactly %s", now.Sub(start), mountRetryDeadline)
	}
	wantBackoff := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second}
	if len(sleeps) < len(wantBackoff) || !reflect.DeepEqual(sleeps[:len(wantBackoff)], wantBackoff) {
		t.Fatalf("backoff starts with %v; want %v", sleeps, wantBackoff)
	}
	for _, at := range attempts {
		if !at.Before(start.Add(mountRetryDeadline)) {
			t.Fatalf("attempt at %s reached or passed retry deadline", at.Sub(start))
		}
	}
	if len(sleeps) == 0 || sleeps[len(sleeps)-1] > 5*time.Second {
		t.Fatalf("unexpected final retry delay %v", sleeps)
	}
}

func TestMountReadOnlyRetryIsHelperOnlyAndTransportOnly(t *testing.T) {
	for _, tc := range []struct {
		name       string
		helperMode bool
		err        error
	}{
		{name: "foreground unreachable", helperMode: false, err: &client.TransportError{Kind: client.KindUnreachable, Message: "cannot reach"}},
		{name: "helper unauthorized", helperMode: true, err: &client.APIError{Status: http.StatusUnauthorized, Message: "sign in refused"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			oldNow, oldSleep := mountRetryClock, mountRetrySleep
			start := time.Unix(300, 0)
			mountRetryClock = func() time.Time { return start }
			sleeps := 0
			mountRetrySleep = func(time.Duration) { sleeps++ }
			t.Cleanup(func() { mountRetryClock, mountRetrySleep = oldNow, oldSleep })
			calls := 0
			_, err := mountReadOnlyWithRetry(tc.helperMode, start, func() (bool, error) {
				calls++
				return false, tc.err
			}, nil)
			if err != tc.err || calls != 1 || sleeps != 0 {
				t.Fatalf("err=%v calls=%d sleeps=%d", err, calls, sleeps)
			}
		})
	}
}

func TestMountFolderPreflightGatesFUSE(t *testing.T) {
	folder := "fld_00000000000000000000000000"
	for _, status := range []int{http.StatusNotFound, http.StatusForbidden, http.StatusOK} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/folders/"+folder+"/children" || r.URL.Query().Get("limit") != "1" {
					t.Errorf("request = %s %s?%s", r.Method, r.URL.Path, r.URL.RawQuery)
				}
				w.WriteHeader(status)
			}))
			defer server.Close()
			c, err := client.New(client.Options{BaseURL: server.URL})
			if err != nil {
				t.Fatal(err)
			}
			mountCalls := 0
			got, err := mountFolderBeforeFUSE(false, time.Time{}, nil,
				func() error { return checkMountFolder(&conn.Conn{Client: c}, folder) },
				func() (mountedServer, error) { mountCalls++; return nil, nil })
			if status == http.StatusOK {
				if err != nil || mountCalls != 1 {
					t.Fatalf("server=%v err=%v mountCalls=%d", got, err, mountCalls)
				}
			} else if !errors.Is(err, errMountFolderUnavailable) || mountCalls != 0 {
				t.Fatalf("err=%v mountCalls=%d; want unavailable and no mount", err, mountCalls)
			}
		})
	}
}

func TestMountRejectsMalformedFolderIDBeforeConnecting(t *testing.T) {
	dir := t.TempDir()
	var stderr bytes.Buffer
	if code := mountCommand([]string{"--folder", "fld_invalid", dir}, io.Discard, &stderr); code != 2 {
		t.Fatalf("exit=%d stderr=%q; want usage exit", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "fld_ id") {
		t.Fatalf("stderr=%q; want folder ID validation", stderr.String())
	}
}

func TestMountRetryNoticeWrittenOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	start := time.Unix(400, 0)
	now := start
	oldNow, oldSleep := mountRetryClock, mountRetrySleep
	mountRetryClock = func() time.Time { return now }
	mountRetrySleep = func(d time.Duration) { now = now.Add(d) }
	t.Cleanup(func() { mountRetryClock, mountRetrySleep = oldNow, oldSleep })
	var stderr bytes.Buffer
	logger := newMountFailureLogger(&stderr)
	calls := 0
	_, err := mountReadOnlyWithRetry(true, start, func() (bool, error) {
		calls++
		if calls < 4 {
			return false, &client.TransportError{Kind: client.KindUnreachable, Message: "cannot reach"}
		}
		return false, nil
	}, func() { fmt.Fprintln(logger, mountRetryNotice) })
	if err != nil || calls != 4 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
	if count := strings.Count(stderr.String(), mountRetryNotice); count != 1 {
		t.Fatalf("retry notice count in stderr=%d, output=%q", count, stderr.String())
	}
	logData, err := os.ReadFile(filepath.Join(home, ".cache", "selfcloud", "mount.log"))
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(logData), mountRetryNotice); count != 1 {
		t.Fatalf("retry notice count in log=%d, log=%q", count, logData)
	}
}

func TestMountFailuresAndMountedLineAreTimestamped(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", "")
	fixedTime := time.Date(2026, 12, 13, 1, 2, 3, 0, time.UTC)
	oldLogClock := mountLogClock
	mountLogClock = func() time.Time { return fixedTime }
	t.Cleanup(func() { mountLogClock = oldLogClock })

	var stderr bytes.Buffer
	logger := newMountFailureLogger(&stderr)
	failure := "selfcloud: cannot check server mount features: cannot reach the server"
	if n, err := logger.Write([]byte(failure + "\n")); err != nil || n != len(failure)+1 {
		t.Fatalf("write n=%d err=%v", n, err)
	}
	writeMountedLine(io.Discard, true, "/home/u/drive")
	logPath := filepath.Join(home, ".cache", "selfcloud", "mount.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	wantTime := fixedTime.Format(time.RFC3339) + " "
	if len(lines) != 2 || !strings.HasPrefix(lines[0], wantTime+failure) || !strings.HasPrefix(lines[1], wantTime+"selfcloud: mounted at /home/u/drive;") {
		t.Fatalf("mount log lines=%q", lines)
	}
	parsed, err := time.Parse(time.RFC3339, strings.Fields(lines[0])[0])
	if err != nil || !parsed.Equal(fixedTime) {
		t.Fatalf("timestamp=%q parsed=%v err=%v", strings.Fields(lines[0])[0], parsed, err)
	}
}

func TestMountLoggingFailureDoesNotFailReadyMount(t *testing.T) {
	cacheBlocker := filepath.Join(t.TempDir(), "not-a-cache-directory")
	if err := os.WriteFile(cacheBlocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CACHE_HOME", cacheBlocker)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := syscall.Dup2(int(writer.Fd()), 99); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SELFCLOUD_MOUNT_READY_FD", "99")
	if err := mountReadyAndLog(); err != nil {
		t.Fatalf("logging failure changed mount readiness: %v", err)
	}
	_ = syscall.Close(99)
	_ = writer.Close()
	line, err := io.ReadAll(reader)
	if err != nil || string(line) != "ok\n" {
		t.Fatalf("ready signal=%q err=%v", line, err)
	}
}

func TestReadOnlyMountSkipsIdentityLookup(t *testing.T) {
	calls := make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/whoami" {
			calls <- struct{}{}
			_, _ = w.Write([]byte(`{"user":{"id":"usr_mount_test"}}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	c, err := client.New(client.Options{BaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	got, err := mountIdentityFor(&conn.Conn{Client: c}, true)
	if err != nil || got != "" {
		t.Fatalf("read-only identity=%q err=%v", got, err)
	}
	select {
	case <-calls:
		t.Fatal("read-only mount performed identity lookup")
	default:
	}
	got, err = mountIdentityFor(&conn.Conn{Client: c}, false)
	if err != nil || !strings.Contains(got, "user:usr_mount_test") {
		t.Fatalf("writable identity=%q err=%v", got, err)
	}
	select {
	case <-calls:
	default:
		t.Fatal("writable mount skipped identity lookup")
	}
}

func TestMountReadOnlyRequiresUploadETagFeature(t *testing.T) {
	for _, tc := range []struct {
		name     string
		body     string
		status   int
		wantRO   bool
		wantLine string
		wantErr  bool
	}{
		{name: "feature present", body: `{"features":["upload_node_etag"]}`},
		{name: "feature absent", body: `{"features":[]}`, wantRO: true, wantLine: "selfcloud: this server is too old for saving through the mount; mounted read-only\n"},
		{name: "info error", status: http.StatusBadRequest, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/api/v1/info" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				if tc.status != 0 {
					w.WriteHeader(tc.status)
					return
				}
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c, err := client.New(client.Options{BaseURL: srv.URL})
			if err != nil {
				t.Fatal(err)
			}
			var stderr bytes.Buffer
			got, err := mountReadOnlyFor(&conn.Conn{Client: c}, false, &stderr)
			if (err != nil) != tc.wantErr || got != tc.wantRO || stderr.String() != tc.wantLine {
				t.Fatalf("readOnly=%v err=%v stderr=%q", got, err, stderr.String())
			}
			if calls != 1 {
				t.Fatalf("info calls %d; want 1", calls)
			}
		})
	}
	var stderr bytes.Buffer
	got, err := mountReadOnlyFor(nil, true, &stderr)
	if err != nil || !got || stderr.Len() != 0 {
		t.Fatalf("explicit read-only got=%v err=%v stderr=%q", got, err, stderr.String())
	}
}

func TestMountCapabilityGateAgainstRealHandler(t *testing.T) {
	_, real := newRealServer(t)
	infoCalls := 0
	stripFeature := false
	wrapped := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/info" {
			infoCalls++
		}
		rec := httptest.NewRecorder()
		real.Handler().ServeHTTP(rec, r)
		body := rec.Body.Bytes()
		if stripFeature && r.URL.Path == "/api/v1/info" && rec.Code == http.StatusOK {
			var info map[string]json.RawMessage
			if err := json.Unmarshal(body, &info); err != nil {
				t.Errorf("decode real server info: %v", err)
				return
			}
			var features []string
			if err := json.Unmarshal(info["features"], &features); err != nil {
				t.Errorf("decode real server feature list: %v", err)
				return
			}
			filtered := features[:0]
			for _, feature := range features {
				if feature != "upload_node_etag" {
					filtered = append(filtered, feature)
				}
			}
			info["features"], _ = json.Marshal(filtered)
			body, _ = json.Marshal(info)
			rec.Header().Del("Content-Length")
		}
		for key, values := range rec.Header() {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(rec.Code)
		_, _ = w.Write(body)
	}))
	defer wrapped.Close()

	c, err := client.New(client.Options{BaseURL: wrapped.URL})
	if err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	readOnly, err := mountReadOnlyFor(&conn.Conn{Client: c}, false, &stderr)
	if err != nil || readOnly || stderr.Len() != 0 {
		t.Fatalf("real server readOnly=%v err=%v stderr=%q", readOnly, err, stderr.String())
	}
	if infoCalls != 1 {
		t.Fatalf("real server info calls %d, want 1", infoCalls)
	}

	stripFeature = true
	stderr.Reset()
	readOnly, err = mountReadOnlyFor(&conn.Conn{Client: c}, false, &stderr)
	const wantLine = "selfcloud: this server is too old for saving through the mount; mounted read-only\n"
	if err != nil || !readOnly || stderr.String() != wantLine {
		t.Fatalf("stripped-feature readOnly=%v err=%v stderr=%q", readOnly, err, stderr.String())
	}
	if infoCalls != 2 {
		t.Fatalf("wrapped server info calls %d, want 2", infoCalls)
	}

	stderr.Reset()
	readOnly, err = mountReadOnlyFor(&conn.Conn{Client: c}, true, &stderr)
	if err != nil || !readOnly || stderr.Len() != 0 {
		t.Fatalf("explicit read-only got=%v err=%v stderr=%q", readOnly, err, stderr.String())
	}
	if infoCalls != 2 {
		t.Fatalf("--read-only made info call; total calls %d, want 2", infoCalls)
	}
}

func TestCheckMountpoint(t *testing.T) {
	root := t.TempDir()
	if err := checkMountpoint(filepath.Join(root, "missing")); err == nil {
		t.Fatal("missing mount point accepted")
	}
	if err := checkMountpoint(root); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountpoint(file); err == nil {
		t.Fatal("file mount point accepted")
	}
	if err := os.WriteFile(filepath.Join(root, "entry"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := checkMountpoint(root); err == nil {
		t.Fatal("non-empty mount point accepted")
	}
	old := mountStat
	mountStat = func(string) (os.FileInfo, error) { return nil, syscall.ENOTCONN }
	t.Cleanup(func() { mountStat = old })
	err := checkMountpoint(root)
	if err == nil || !strings.Contains(err.Error(), "mount left by a process that ended") || !strings.Contains(err.Error(), "`fusermount -u "+root+"` first") {
		t.Fatalf("stale mount error = %v", err)
	}
}

func TestParseMountSize(t *testing.T) {
	for in, want := range map[string]int64{"4M": 4 << 20, "3G": 3 << 30, "10GB": 10 << 30, "1T": 1 << 40, "10GiB": 10 << 30} {
		got, err := parseMountSize(in)
		if err != nil || got != want {
			t.Errorf("parseMountSize(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "0", "-1G", "nope", "10e9", "1M"} {
		if _, err := parseMountSize(in); err == nil {
			t.Errorf("parseMountSize(%q) succeeded", in)
		}
	}
}

func TestParseMountSpoolMax(t *testing.T) {
	for in, want := range map[string]int64{"0": 0, "64M": 64 << 20, "1GiB": 1 << 30} {
		got, err := parseMountSpoolMax(in)
		if err != nil || got != want {
			t.Errorf("parseMountSpoolMax(%q)=%d,%v want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"-1G", "nope", "1e9"} {
		if _, err := parseMountSpoolMax(in); err == nil {
			t.Errorf("parseMountSpoolMax(%q) succeeded", in)
		}
	}
}
