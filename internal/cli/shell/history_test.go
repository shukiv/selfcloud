// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// historyEnv points the history at a fresh state directory.
func historyEnv(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("SELFCLOUD_HISTORY", "")
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", "")
	return state
}

func TestHistoryFileModesAfterASession(t *testing.T) {
	state := historyEnv(t)
	if code, _, _ := runShell(t, "help\r"); code != 0 {
		t.Fatalf("exit %d", code)
	}
	dir := filepath.Join(state, "selfcloud")
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("directory mode %o, want 700", info.Mode().Perm())
	}
	file, err := os.Stat(filepath.Join(dir, "history"))
	if err != nil {
		t.Fatal(err)
	}
	if file.Mode().Perm() != 0o600 {
		t.Errorf("file mode %o, want 600", file.Mode().Perm())
	}
}

func TestHistorySkipsOpenAndConfirmationAnswers(t *testing.T) {
	state := historyEnv(t)
	f := newFakeDrive(t)
	f.on("/", node(testNodeA, "a", "file"))
	s, _, _ := testSession(t, f)
	s.hist = newHistory(s)
	s.interactive = true
	typeInput(s, "y\r")
	record(t, "rm", 0)
	if code, _ := s.exec("rm a"); code != 0 {
		t.Fatalf("rm exit %d", code)
	}
	s.hist.Add("open x")
	s.hist.Add("login y")
	s.hist.Add("pwd")

	data, err := os.ReadFile(filepath.Join(state, "selfcloud", "history"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	for _, absent := range []string{"open x", "login y", "\ny\n"} {
		if strings.Contains(text, absent) {
			t.Errorf("history holds %q: %q", absent, text)
		}
	}
	if !strings.Contains(text, "pwd") {
		t.Errorf("history lacks pwd: %q", text)
	}
}

func TestHistoryKeepsTheLastThousand(t *testing.T) {
	state := historyEnv(t)
	var errOut bytes.Buffer
	h := newHistory(&session{stderr: &errOut})
	for i := 0; i < 1001; i++ {
		h.Add(fmt.Sprintf("cmd%d", i))
	}
	data, err := os.ReadFile(filepath.Join(state, "selfcloud", "history"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) != 1000 {
		t.Fatalf("file holds %d lines, want 1000", len(lines))
	}
	if lines[0] != "cmd1" || lines[len(lines)-1] != "cmd1000" {
		t.Errorf("file runs from %q to %q", lines[0], lines[len(lines)-1])
	}
	if h.Len() != 1000 {
		t.Errorf("memory holds %d entries", h.Len())
	}
}

func TestHistoryOffLeavesNoFile(t *testing.T) {
	state := historyEnv(t)
	t.Setenv("SELFCLOUD_HISTORY", "0")
	h := newHistory(&session{stderr: &bytes.Buffer{}})
	h.Add("hello")
	if h.Len() != 1 {
		t.Errorf("in-memory history holds %d entries, want 1", h.Len())
	}
	if _, err := os.Stat(filepath.Join(state, "selfcloud", "history")); !os.IsNotExist(err) {
		t.Errorf("history file exists (stat error %v)", err)
	}
}

func TestHistoryDropsALoadedLineWithAControlCharacter(t *testing.T) {
	state := historyEnv(t)
	dir := filepath.Join(state, "selfcloud")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "history"), []byte("good\nbad\x1b[31m\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHistory(&session{stderr: &bytes.Buffer{}})
	if h.Len() != 1 || h.At(0) != "good" {
		t.Errorf("history = %d entries, most recent %q", h.Len(), h.At(0))
	}
}
