// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// personalFolder returns the fixture account's personal folder for the person the device token
// signs in, read through the account key.
func (l *live) personalFolder(t *testing.T) string {
	t.Helper()
	resp, body := l.call(http.MethodGet, "/api/v1/folders", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("folders: %d %s", resp.StatusCode, body)
	}
	var page struct {
		Items []struct {
			ID          string `json:"id"`
			Kind        string `json:"kind"`
			OwnerUserID string `json:"owner_user_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		if it.Kind == "personal" {
			return it.ID
		}
	}
	t.Fatalf("the account lists no personal folder: %s", body)
	return ""
}

// personalOwner returns the user id of the account's personal folder.
func (l *live) personalOwner(t *testing.T) string {
	t.Helper()
	resp, body := l.call(http.MethodGet, "/api/v1/folders", nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("folders: %d %s", resp.StatusCode, body)
	}
	var page struct {
		Items []struct {
			Kind        string `json:"kind"`
			OwnerUserID string `json:"owner_user_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		t.Fatal(err)
	}
	for _, it := range page.Items {
		if it.Kind == "personal" && it.OwnerUserID != "" {
			return it.OwnerUserID
		}
	}
	t.Fatalf("the account lists no personal owner: %s", body)
	return ""
}

// deviceToken starts a device sign-in for a new person of the fixture account, approves it with a
// browser session made through the public routes, and returns the device token. It leaves the
// account key as the fixture's own credential.
func (l *live) deviceToken(t *testing.T) string {
	t.Helper()
	resp, body := l.call(http.MethodPost, "/api/v1/accounts/"+l.acc+"/users",
		http.Header{"Content-Type": {"application/json"}},
		[]byte(`{"email":"owner@example.test","verification":"link"}`))
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create user: %d %s", resp.StatusCode, body)
	}
	var user struct {
		Verification struct {
			Token string `json:"token"`
		} `json:"verification"`
	}
	if err := json.Unmarshal(body, &user); err != nil || user.Verification.Token == "" {
		t.Fatalf("create user answer %q: %v", body, err)
	}

	req, err := http.NewRequest(http.MethodPost, l.plain+"/api/v1/auth/verify",
		strings.NewReader(`{"token":"`+user.Verification.Token+`","password":"correct horse battery staple"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	verified, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	verifiedBody, _ := readAll(verified)
	verified.Body.Close()
	if verified.StatusCode != http.StatusOK {
		t.Fatalf("verify: %d %s", verified.StatusCode, verifiedBody)
	}
	var session struct {
		CSRFToken string `json:"csrf_token"`
	}
	if err := json.Unmarshal(verifiedBody, &session); err != nil || session.CSRFToken == "" {
		t.Fatalf("verify answer %q: %v", verifiedBody, err)
	}
	var cookie *http.Cookie
	for _, c := range verified.Cookies() {
		if strings.Contains(c.Name, "session") {
			cookie = c
		}
	}
	if cookie == nil {
		t.Fatalf("verify answer has no session cookie")
	}

	var started struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	b, _ := json.Marshal(map[string]any{"client_name": "test terminal"})
	resp, body = l.call(http.MethodPost, "/api/v1/auth/cli/start", http.Header{"Content-Type": {"application/json"}}, b)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("cli start: %d %s", resp.StatusCode, body)
	}
	if err := json.Unmarshal(body, &started); err != nil || started.DeviceCode == "" || started.UserCode == "" {
		t.Fatalf("cli start answer %q: %v", body, err)
	}

	approve, _ := json.Marshal(map[string]any{"user_code": started.UserCode})
	req, err = http.NewRequest(http.MethodPost, l.plain+"/api/v1/auth/cli/approve", strings.NewReader(string(approve)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", "http://localhost:8080")
	req.Header.Set("X-CSRF-Token", session.CSRFToken)
	req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
	approved, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	approvedBody, _ := readAll(approved)
	approved.Body.Close()
	if approved.StatusCode != http.StatusOK {
		t.Fatalf("cli approve: %d %s", approved.StatusCode, approvedBody)
	}

	poll, _ := json.Marshal(map[string]any{"device_code": started.DeviceCode})
	resp, body = l.call(http.MethodPost, "/api/v1/auth/cli/poll", http.Header{"Content-Type": {"application/json"}}, poll)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cli poll: %d %s", resp.StatusCode, body)
	}
	var token struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &token); err != nil || token.Token == "" {
		t.Fatalf("cli poll answer %q: %v", body, err)
	}
	return token.Token
}

// readAll reads a response body, for a test helper.
func readAll(resp *http.Response) ([]byte, error) {
	return io.ReadAll(resp.Body)
}

func TestOwnFilesLsMkdirPutAndGet(t *testing.T) {
	l := newLive(t, nil, nil)
	tok := l.deviceToken(t)
	isolate(t, tok)
	personal := l.personalFolder(t)

	res := l.run(Ls, "/")
	l.wantCode(res, 0)

	res = l.run(Mkdir, "/a")
	l.wantCode(res, 0)
	res = l.run(Mkdir, "/a/inner")
	l.wantCode(res, 0)

	data := randomBytes(t, 32)
	local := writeLocal(t, "own.bin", data)
	res = l.run(Put, local, "/a/inner")
	l.wantCode(res, 0)
	nodeID := valueOfLine(t, res.stdout, "id=")

	out := filepath.Join(t.TempDir(), "out.bin")
	res = l.run(Get, "/a/inner/own.bin", out)
	l.wantCode(res, 0)
	got, err := os.ReadFile(out)
	if err != nil || sha(got) != sha(data) {
		t.Fatalf("downloaded bytes differ: %v", err)
	}
	if v := l.stat(nodeID); v.FolderID != personal {
		t.Errorf("file folder = %s, want the personal folder %s", v.FolderID, personal)
	}
}

func TestOwnFilesNeedAFolderWithAnAccountKey(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	before := len(l.rec.all())
	res := l.run(Ls, "/")
	l.wantCode(res, 2)
	if !strings.Contains(res.stderr, "a path needs --folder") {
		t.Fatalf("stderr %q does not keep the account key's message", res.stderr)
	}
	if got := len(l.rec.all()); got != before {
		t.Errorf("the account key made %d requests before refusing", got-before)
	}

	for _, args := range [][]string{{"/a"}, {"/a/inner"}} {
		res = l.run(Mkdir, args...)
		l.wantCode(res, 2)
	}
	data := randomBytes(t, 8)
	local := writeLocal(t, "own.bin", data)
	res = l.run(Put, local, "/a")
	l.wantCode(res, 2)
	res = l.run(Get, "/a/own.bin", filepath.Join(t.TempDir(), "out.bin"))
	l.wantCode(res, 2)
}

func TestOwnFilesFolderFlagStillWins(t *testing.T) {
	l := newLive(t, nil, nil)
	tok := l.deviceToken(t)
	isolate(t, tok)
	personal := l.personalFolder(t)

	usr := l.personalOwner(t)
	l.call(http.MethodPut, "/api/v1/accounts/"+l.acc+"/folders/"+l.folder+"/grants/"+usr,
		http.Header{"Content-Type": {"application/json"}}, []byte(`{"level":"write"}`))
	res := l.run(Mkdir, "--folder", l.folder, "/flag")
	l.wantCode(res, 0)
	if v := l.stat(valueOfLine(t, res.stdout, "id=")); v.FolderID != l.folder {
		t.Errorf("mkdir with --folder wrote in %s, want %s", v.FolderID, l.folder)
	}
	if v := l.stat(valueOfLine(t, l.run(Mkdir, "/own").stdout, "id=")); v.FolderID != personal {
		t.Errorf("mkdir without --folder wrote in %s, want the personal folder %s", v.FolderID, personal)
	}
}

func TestOwnFolderIsLookedUpOncePerProcess(t *testing.T) {
	l := newLive(t, nil, nil)
	tok := l.deviceToken(t)
	isolate(t, tok)

	l.wantCode(l.run(Ls, "/"), 0)
	l.wantCode(l.run(Mkdir, "/once"), 0)
	if n := countCalls(l.rec.all(), "GET /api/v1/folders"); n != 1 {
		t.Errorf("%d folder listings, want 1", n)
	}
}
