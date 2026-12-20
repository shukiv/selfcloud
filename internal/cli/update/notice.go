// SPDX-License-Identifier: AGPL-3.0-or-later

package update

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/profile"
)

const (
	// noticeInterval is how long one check answers for this server and this executable.
	noticeInterval = 24 * time.Hour
	// noticeWait is how long finish waits after the command for the check.
	noticeWait = 300 * time.Millisecond
	// noticeFetchLimit bounds the check's request.
	noticeFetchLimit = 2 * time.Second
)

// isTerminal reports whether w is a terminal. Tests replace it.
var isTerminal = func(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

// now is the clock. Tests replace it.
var now = time.Now

// Tests wait on this hook so their directories outlive the background check.
var noticeEnded func()

// cacheEntry is one check's answer, kept so a build is hashed once a day and checked once a day.
type cacheEntry struct {
	Server          string    `json:"server"`
	Size            int64     `json:"size"`
	ModTime         int64     `json:"mtime"`
	Hash            string    `json:"hash"`
	CheckedAt       time.Time `json:"checked_at"`
	UpdateAvailable bool      `json:"update_available"`
}

// StartNotice starts a daily check when a remote command is about to run at a terminal. finish waits briefly for its
// answer and prints the notice after the command's own output. Every failure is silent and changes no exit code.
func StartNotice(args []string, stdout, stderr io.Writer, remote bool) (finish func()) {
	noop := func() {}
	if !remote || hasJSON(args) || !isTerminal(stdout) || !isTerminal(stderr) {
		return noop
	}
	if os.Getenv("SELFCLOUD_NO_UPDATE_NOTICE") == "1" {
		return noop
	}
	if !supported() {
		return noop
	}
	p, ok := noticeProfile()
	if !ok {
		return noop
	}
	base, err := client.ParseBaseURL(p.URL, false)
	if err != nil {
		return noop
	}
	server := base.String()
	exe, err := resolveExecutable()
	if err != nil {
		return noop
	}
	info, err := os.Stat(exe)
	if err != nil {
		return noop
	}
	size, modTime := info.Size(), info.ModTime().UnixNano()

	cached, haveCache := readCache()
	if haveCache && cached.Server == server && cached.Size == size && cached.ModTime == modTime &&
		now().Sub(cached.CheckedAt) < noticeInterval {
		return noop
	}
	fileHash := ""
	if haveCache && cached.Size == size && cached.ModTime == modTime {
		fileHash = cached.Hash
	}
	arch := goarch
	keys, mine := releaseKeys, thisRelease
	checkedAt := now()
	done := make(chan bool, 1)
	ended := noticeEnded
	go func() {
		available := false
		defer func() {
			done <- available
			if ended != nil {
				ended()
			}
		}()
		hash := fileHash
		if hash == "" {
			h, _, herr := hashFile(exe)
			if herr != nil {
				return
			}
			hash = h
		}
		cl, cerr := client.New(client.Options{BaseURL: server, CAFile: p.CAFile})
		if cerr != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), noticeFetchLimit)
		defer cancel()
		o, oerr := fetchOffer(ctx, cl, "selfcloud_linux_"+arch, keys, mine)
		if oerr != nil {
			// A set this program refuses is a settled answer for the day, like a server with no client for it; a
			// failed request is not, and the next command tries again.
			if code, _, _ := exitcode.Of(oerr); errors.Is(oerr, errNoClient) || code == exitcode.CheckFailed {
				writeCache(cacheEntry{Server: server, Size: size, ModTime: modTime, Hash: hash,
					CheckedAt: checkedAt})
			}
			return
		}
		// A keyed client is told only of a newer signed release, never of an older or the same one.
		available = !strings.EqualFold(hash, o.want) && (!o.signed || o.release > mine)
		writeCache(cacheEntry{Server: server, Size: size, ModTime: modTime, Hash: hash,
			CheckedAt: checkedAt, UpdateAvailable: available})
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			timer := time.NewTimer(noticeWait)
			defer timer.Stop()
			select {
			case available := <-done:
				if available {
					_, _ = io.WriteString(stderr, "A newer client is available: selfcloud update\n")
				}
			case <-timer.C:
			}
		})
	}
}

// hasJSON reports whether args already ask for JSON, where a notice would spoil the document.
func hasJSON(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "--json", "-json", "--json=true":
			return true
		}
	}
	return false
}

// noticeProfile is the profile a command without flags would use.
func noticeProfile() (profile.Profile, bool) {
	dir, err := profile.DefaultDir()
	if err != nil {
		return profile.Profile{}, false
	}
	f, err := profile.Open(dir).Load()
	if err != nil {
		return profile.Profile{}, false
	}
	name := os.Getenv("SELFCLOUD_PROFILE")
	if name == "" {
		name = f.Current
	}
	if name == "" {
		return profile.Profile{}, false
	}
	p, ok := f.Profiles[name]
	return p, ok
}

// cachePath is the notice's cache file under the user's cache directory.
func cachePath() (string, error) {
	dir, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "selfcloud", "update-check"), nil
}

// readCache reads the one cache entry. A missing or unreadable file is no entry.
func readCache() (cacheEntry, bool) {
	path, err := cachePath()
	if err != nil {
		return cacheEntry{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cacheEntry{}, false
	}
	var e cacheEntry
	if json.Unmarshal(data, &e) != nil {
		return cacheEntry{}, false
	}
	return e, true
}

// writeCache writes the cache atomically and privately. Every error is ignored.
func writeCache(e cacheEntry) {
	path, err := cachePath()
	if err != nil {
		return
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	tmp, err := os.CreateTemp(dir, ".update-check-*")
	if err != nil {
		return
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return
	}
	data, err := json.Marshal(e)
	if err != nil {
		_ = tmp.Close()
		return
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return
	}
	if err := tmp.Close(); err != nil {
		return
	}
	_ = os.Rename(name, path)
}
