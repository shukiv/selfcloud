// SPDX-License-Identifier: AGPL-3.0-or-later
package engine

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

const (
	maxPendingFiles = 20
	maxNotes        = 5
	maxNoteBytes    = 300
)

// mountCacheDir is where a mount keeps its cache and its spool; the mount ID keeps it across restarts.
func mountCacheDir(mountID string) (string, error) {
	base, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("find cache directory: %w", err)
	}
	return filepath.Join(base, "selfcloud", "desktop", mountID), nil
}

func spooledIn(mountID string) (int, error) {
	if mountID == "" || mountID != filepath.Base(mountID) {
		return 0, fmt.Errorf("invalid mount id %q", mountID)
	}
	dir, err := mountCacheDir(mountID)
	if err != nil {
		return 0, err
	}
	return climount.SpooledCount(dir)
}

// summarize counts the pending writes and lists the first maxPendingFiles: blocked ones first, then by path.
func summarize(writes []climount.PendingWrite) (pending, blocked int, files []PendingFile) {
	files = make([]PendingFile, 0, len(writes))
	for _, w := range writes {
		if w.RetryBlocked {
			blocked++
		}
		files = append(files, PendingFile{Path: w.Path, Size: w.Size, Sent: w.Sent, Reason: w.Reason, Blocked: w.RetryBlocked})
	}
	sort.SliceStable(files, func(i, j int) bool {
		if files[i].Blocked != files[j].Blocked {
			return files[i].Blocked
		}
		return files[i].Path < files[j].Path
	})
	if len(files) > maxPendingFiles {
		files = files[:maxPendingFiles]
	}
	return len(writes), blocked, files
}

func stateFor(fs *climount.FS, notes *noteRing) State {
	var st State
	if fs != nil {
		st.Pending, st.Blocked, st.Files = summarize(fs.Pending())
	}
	if notes != nil {
		st.Notes = notes.Last()
	}
	return st
}

// summaryFor is stateFor with the counts only: Files stays nil and no path is built.
func summaryFor(fs *climount.FS, notes *noteRing) State {
	var st State
	if fs != nil {
		st.Pending, st.Blocked = fs.PendingCounts()
	}
	if notes != nil {
		st.Notes = notes.Last()
	}
	return st
}

// noteRing logs every note line and keeps the last few for the window and the tray.
type noteRing struct {
	logger *log.Logger
	mu     sync.Mutex
	lines  []string
}

func (r *noteRing) Write(p []byte) (int, error) {
	if r.logger != nil {
		r.logger.Print(string(p))
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, line := range strings.Split(string(p), "\n") {
		line = cleanNote(line)
		if line == "" {
			continue
		}
		r.lines = append(r.lines, line)
	}
	if len(r.lines) > maxNotes {
		r.lines = append([]string(nil), r.lines[len(r.lines)-maxNotes:]...)
	}
	return len(p), nil
}

// Last returns a copy of the kept lines, newest last.
func (r *noteRing) Last() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...)
}

func cleanNote(line string) string {
	line = strings.TrimSpace(line)
	line = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return utf8.RuneError
		}
		return c
	}, strings.ToValidUTF8(line, string(utf8.RuneError)))
	if len(line) > maxNoteBytes {
		cut := maxNoteBytes
		for cut > 0 && !utf8.RuneStart(line[cut]) {
			cut--
		}
		line = line[:cut]
	}
	return line
}
