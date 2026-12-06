// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/profile"
)

// deviceProfile saves a current device profile for the fake server.
func deviceProfile(t *testing.T, url string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profiles")
	t.Setenv("SELFCLOUD_PROFILES_DIR", dir)
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", "")
	err := profile.Open(dir).Save(profile.File{
		Current: "work",
		Profiles: map[string]profile.Profile{
			"work": {URL: url, Kind: profile.KindDevice, Token: testDeviceTok},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
}

// runShell runs the shell at a terminal with input.
func runShell(t *testing.T, input string, args ...string) (int, string, string) {
	t.Helper()
	if os.Getenv("XDG_STATE_HOME") == "" {
		t.Setenv("XDG_STATE_HOME", t.TempDir())
	}
	withTerminals(t, input)
	var out, errOut bytes.Buffer
	code := Run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestStartAsADeviceProfile(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	deviceProfile(t, f.srv.URL)
	code, out, _ := runShell(t, "")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out, "signed in (profile work)") {
		t.Errorf("banner %q does not name the profile", out)
	}
	if !strings.Contains(out, "drive:/My files> ") {
		t.Errorf("output %q does not hold the prompt", out)
	}
}

func TestStartNotSignedIn(t *testing.T) {
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", "")
	code, out, _ := runShell(t, "")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out, "Not signed in. Type open ADDRESS to sign in, or help.") {
		t.Errorf("banner %q", out)
	}
	if !strings.Contains(out, "drive> ") {
		t.Errorf("output %q does not hold the prompt", out)
	}
}

func TestStartWithAnAccountKeyChoosesAFolder(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", testAccountKey)
	code, out, _ := runShell(t, "", "--url", f.srv.URL)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, want := range []string{"My files", "Choose one with use NAME or use N.", "drive:> "} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
}

func TestACommandNeedingAFolderSaysSo(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", testAccountKey)
	code, _, errOut := runShell(t, "pwd\r", "--url", f.srv.URL)
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(errOut, "choose a folder first") {
		t.Errorf("stderr %q", errOut)
	}
}

func TestKeysAtThePrompt(t *testing.T) {
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "Docs", "dir"))
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	deviceProfile(t, f.srv.URL)

	code, _, errOut := runShell(t, "abc\x03ls\r")
	if code != 0 {
		t.Fatalf("Ctrl-C line: exit %d", code)
	}
	if strings.Contains(errOut, "abcls") || strings.Contains(errOut, "no such command") {
		t.Errorf("Ctrl-C did not clear the line: %q", errOut)
	}
	sawList := false
	for _, call := range f.calls {
		if strings.Contains(call, "/children") {
			sawList = true
		}
	}
	if !sawList {
		t.Errorf("ls did not list: calls %v", f.calls)
	}

	if code, _, _ := runShell(t, "\x04"); code != 0 {
		t.Fatalf("Ctrl-D: exit %d, want 0", code)
	}
	if _, _, errOut := runShell(t, "share x\r"); !strings.Contains(errOut, "selfcloud share") {
		t.Errorf("share: stderr %q", errOut)
	}
	if _, _, errOut := runShell(t, "!ls\r"); !strings.Contains(errOut, "there is no local shell escape in the shell") {
		t.Errorf("!ls: stderr %q", errOut)
	}
}
