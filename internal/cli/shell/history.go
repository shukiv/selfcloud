// SPDX-License-Identifier: AGPL-3.0-or-later

package shell

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/shukiv/selfcloud/internal/cli/progress"
)

// maxHistory is how many entries the history keeps.
const maxHistory = 1000

// history is the session's command history, in memory and in a file.
type history struct {
	s        *session
	entries  []string // oldest first
	file     string
	enabled  bool
	stderr   io.Writer
	reported bool
}

// newHistory loads the history file, or keeps the session's entries in memory only when it is off or unreadable.
func newHistory(s *session) *history {
	h := &history{s: s, stderr: s.stderr}
	if os.Getenv("SELFCLOUD_HISTORY") == "0" {
		return h
	}
	dir, err := historyDir()
	if err != nil {
		h.failOnce(fmt.Errorf("the state directory is not known: %w", err))
		return h
	}
	h.file = filepath.Join(dir, "history")
	h.enabled = true
	if err := os.MkdirAll(dir, 0700); err != nil {
		h.failOnce(fmt.Errorf("cannot make %s: %w", dir, err))
		return h
	}
	if err := os.Chmod(dir, 0700); err != nil {
		h.failOnce(fmt.Errorf("cannot set the mode of %s: %w", dir, err))
		return h
	}
	data, err := os.ReadFile(h.file)
	if err != nil {
		if !os.IsNotExist(err) {
			h.failOnce(fmt.Errorf("cannot read %s: %w", h.file, err))
		}
		return h
	}
	if info, err := os.Stat(h.file); err == nil && info.Mode().Perm() != 0600 {
		if err := os.Chmod(h.file, 0600); err != nil {
			h.failOnce(fmt.Errorf("cannot set the mode of %s: %w", h.file, err))
			return h
		}
	}
	h.load(data)
	return h
}

// historyDir is the directory the history file lives in.
func historyDir() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "selfcloud"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "state", "selfcloud"), nil
}

// load keeps the last entries of a file, dropping the ones with a control character or invalid UTF-8.
func (h *history) load(data []byte) {
	text := strings.TrimSuffix(string(data), "\n")
	if text == "" {
		return
	}
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if line == "" || !validHistoryLine(line) {
			continue
		}
		kept = append(kept, line)
	}
	if len(kept) > maxHistory {
		kept = kept[len(kept)-maxHistory:]
	}
	h.entries = kept
}

// validHistoryLine reports whether a line may be kept.
func validHistoryLine(line string) bool {
	if !utf8.ValidString(line) {
		return false
	}
	for _, r := range line {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// Add implements term.History.
func (h *history) Add(entry string) {
	if !h.keep(entry) {
		return
	}
	h.entries = append(h.entries, entry)
	if len(h.entries) > maxHistory {
		h.entries = h.entries[len(h.entries)-maxHistory:]
		h.rewrite()
		return
	}
	h.appendLine(entry)
}

// Len implements term.History.
func (h *history) Len() int { return len(h.entries) }

// At implements term.History: 0 is the most recent entry.
func (h *history) At(idx int) string {
	if idx < 0 || idx >= len(h.entries) {
		panic("shell: history index out of range")
	}
	return h.entries[len(h.entries)-1-idx]
}

// keep reports whether an entry belongs in the history.
func (h *history) keep(entry string) bool {
	if entry == "" {
		return false
	}
	if len(h.entries) > 0 && entry == h.entries[len(h.entries)-1] {
		return false
	}
	if h.s != nil && h.s.confirming {
		return false
	}
	return !commandIs(entry, "open")
}

// commandIs reports whether a line's command, after shortening, is the one named.
func commandIs(line, canonical string) bool {
	words, err := splitWords(line)
	if err != nil || len(words) == 0 {
		return false
	}
	_, name, _, err := resolveCommand(words[0])
	return err == nil && name == canonical
}

// appendLine adds one line to the file.
func (h *history) appendLine(entry string) {
	if !h.enabled {
		return
	}
	f, err := os.OpenFile(h.file, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		h.failOnce(fmt.Errorf("cannot write %s: %w", h.file, err))
		return
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err == nil && info.Mode().Perm() != 0600 {
		_ = f.Chmod(0600)
	}
	if _, err := f.WriteString(entry + "\n"); err != nil {
		h.failOnce(fmt.Errorf("cannot write %s: %w", h.file, err))
	}
}

// rewrite replaces the file atomically with the last entries.
func (h *history) rewrite() {
	if !h.enabled {
		return
	}
	f, err := os.CreateTemp(filepath.Dir(h.file), "history-*")
	if err != nil {
		h.failOnce(fmt.Errorf("cannot write %s: %w", h.file, err))
		return
	}
	tmp := f.Name()
	done := false
	defer func() {
		if !done {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0600); err != nil {
		_ = f.Close()
		h.failOnce(fmt.Errorf("cannot set the mode of %s: %w", tmp, err))
		return
	}
	var b strings.Builder
	for _, entry := range h.entries {
		b.WriteString(entry)
		b.WriteByte('\n')
	}
	if _, err := f.WriteString(b.String()); err != nil {
		_ = f.Close()
		h.failOnce(fmt.Errorf("cannot write %s: %w", tmp, err))
		return
	}
	if err := f.Close(); err != nil {
		h.failOnce(fmt.Errorf("cannot write %s: %w", tmp, err))
		return
	}
	if err := os.Rename(tmp, h.file); err != nil {
		h.failOnce(fmt.Errorf("cannot replace %s: %w", h.file, err))
		return
	}
	done = true
}

// failOnce prints one line about a history file that cannot be read or written, and goes on in memory only.
func (h *history) failOnce(err error) {
	h.enabled = false
	if h.reported || h.stderr == nil {
		return
	}
	h.reported = true
	_, _ = fmt.Fprintf(h.stderr, "history is not available: %s\n", progress.Sanitize(err.Error()))
}
