// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"bytes"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/exitcode"
)

func TestPrefixWriterDropsThePrefixAtEachLine(t *testing.T) {
	var out bytes.Buffer
	w := newPrefixWriter(&out)
	write := "selfcloud: a\nselfcloud: b\n"
	n, err := w.Write([]byte(write))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if n != len(write) {
		t.Errorf("Write returned %d, want %d", n, len(write))
	}
	if got, want := out.String(), "a\nb\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

func TestPrefixWriterKeepsTheLineStartAcrossWrites(t *testing.T) {
	var out bytes.Buffer
	w := newPrefixWriter(&out)
	if _, err := w.Write([]byte("selfcloud: a")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := w.Write([]byte(" more\n")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got, want := out.String(), "a more\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

func TestPrefixWriterStartsALineAfterCarriageReturn(t *testing.T) {
	var out bytes.Buffer
	w := newPrefixWriter(&out)
	// A transfer's progress line ends with '\r', so the error line after it starts a new line and loses its prefix.
	write := "50%\rselfcloud: x\n"
	if n, err := w.Write([]byte(write)); err != nil || n != len(write) {
		t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(write))
	}
	if got, want := out.String(), "50%\rx\n"; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

func TestPrefixWriterIsSafeForConcurrentWriters(t *testing.T) {
	var out bytes.Buffer
	w := newPrefixWriter(&out)
	var wg sync.WaitGroup
	for g := 0; g < 2; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				if _, err := w.Write([]byte("selfcloud: n\n")); err != nil {
					t.Errorf("Write: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
	got := out.String()
	if lines := strings.Count(got, "\n"); lines != 400 {
		t.Errorf("wrote %d lines, want 400", lines)
	}
	if strings.Contains(got, "selfcloud: ") {
		t.Errorf("output still holds a prefix: %q", got)
	}
}

func TestPrefixWriterLeavesOtherLinesAlone(t *testing.T) {
	var out bytes.Buffer
	w := newPrefixWriter(&out)
	plain := "a line without the prefix\n"
	if n, err := w.Write([]byte(plain)); err != nil || n != len(plain) {
		t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(plain))
	}
	jsonLine := `{"error":{"code":"x","message":"y"}}` + "\n"
	if n, err := w.Write([]byte(jsonLine)); err != nil || n != len(jsonLine) {
		t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(jsonLine))
	}
	if got, want := out.String(), plain+jsonLine; got != want {
		t.Errorf("wrote %q, want %q", got, want)
	}
}

func TestShellPrintsErrorsWithoutThePrefix(t *testing.T) {
	f := newFakeDrive(t)
	f.folders = []map[string]any{folder(testFolder, "My files", "personal", "manager")}
	t.Setenv("SELFCLOUD_TOKEN", testAccountKey)
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	oldTTY, oldIn := isTerminal, stdin
	isTerminal = func(int) bool { return false }
	stdin = strings.NewReader("r\n")
	t.Cleanup(func() { isTerminal, stdin = oldTTY, oldIn })

	var out, errOut bytes.Buffer
	if code := Run([]string{"--url", f.srv.URL}, &out, &errOut); code != exitcode.Usage {
		t.Fatalf("shell exit %d, want %d", code, exitcode.Usage)
	}
	if strings.Contains(errOut.String(), "selfcloud: ") {
		t.Errorf("stderr still holds the prefix: %q", errOut.String())
	}
	if !strings.Contains(errOut.String(), "type rm or rmdir in full") {
		t.Errorf("stderr %q", errOut.String())
	}
}
