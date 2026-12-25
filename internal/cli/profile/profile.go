// SPDX-License-Identifier: AGPL-3.0-or-later

// Package profile keeps the CLI's profiles: named servers with their credentials, in one private file. It also reads a
// credential from a file or a pipe, and says what kind of key it is. It never prints a credential.
package profile

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/fsutil"
)

// Kinds of credential a profile can hold. The kind comes from the credential's prefix.
const (
	KindAdmin   = "admin"   // an installation admin key, sc_admin_
	KindAccount = "account" // an account key, sc_acct_
	KindDevice  = "device"  // a device token from device sign-in, scd_ (cli4)
)

const (
	fileVersion = 1
	fileName    = "profiles.json"
	lockName    = "profiles.lock"
	// lockWait is how long Update waits for another command that is changing the file.
	lockWait = 10 * time.Second
	// maxCredential bounds a credential read from a file or a pipe. A key is under 100 bytes.
	maxCredential = 4096
)

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// Profile is one named server. Token is the credential; the file is private, so it is stored as it is.
type Profile struct {
	URL    string `json:"url"`
	Kind   string `json:"kind"`
	Token  string `json:"token"`
	CAFile string `json:"ca_file,omitempty"`
}

// File is the whole profiles file.
type File struct {
	Version  int                `json:"version"`
	Current  string             `json:"current,omitempty"`
	Profiles map[string]Profile `json:"profiles"`
}

// Store reads and writes the profiles file in one directory.
type Store struct {
	Dir string

	// beforeRename is a test seam: a non-nil error from it stands for a crash between the write and the rename.
	beforeRename func() error
}

// Open returns the store for dir. Nothing is read or created until it is used.
func Open(dir string) *Store { return &Store{Dir: dir} }

// DefaultDir is SELFCLOUD_PROFILES_DIR when it is set, and otherwise selfcloud under the user's configuration directory.
func DefaultDir() (string, error) {
	if d := os.Getenv("SELFCLOUD_PROFILES_DIR"); d != "" {
		return d, nil
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return "", errors.New("no profiles directory: set SELFCLOUD_PROFILES_DIR")
	}
	return filepath.Join(cfg, "selfcloud"), nil
}

func (s *Store) path() string { return filepath.Join(s.Dir, fileName) }

// ValidName checks a profile name: lower-case letters, digits, "-" and "_", starting with a letter or digit, up to 32.
func ValidName(name string) error {
	if !nameRE.MatchString(name) {
		return exitcode.Usagef("a profile name is 1 to 32 lower-case letters, digits, '-' or '_', starting with a letter or digit")
	}
	return nil
}

// credentialPrefixes start the values a key or a token has. A name with one of them is never printed in a message.
var credentialPrefixes = []string{"sc_", "scd_", "sct_", "scl_"}

// Shown returns a name for a message. A valid profile name that is not shaped like a credential is quoted; anything else
// reads "that name", so a key pasted where a name goes is not repeated. The name rule alone is not enough: sc_admin_x
// passes it.
func Shown(name string) string {
	if ValidName(name) != nil {
		return "that name"
	}
	for _, p := range credentialPrefixes {
		if strings.HasPrefix(name, p) {
			return "that name"
		}
	}
	return strconv.Quote(name)
}

// KindOf returns the kind of a credential by its prefix. It refuses anything that is not a key or a device token, and
// any value with a space or a control character. The value is never repeated in the refusal.
func KindOf(tok string) (string, error) {
	if len(tok) > maxCredential {
		return "", exitcode.Usagef("the credential is too long")
	}
	for i := 0; i < len(tok); i++ {
		if tok[i] <= ' ' || tok[i] == 0x7f {
			return "", exitcode.Usagef("the credential must be one line with no spaces")
		}
	}
	switch {
	case strings.HasPrefix(tok, auth.AdminKeyPrefix) && len(tok) > len(auth.AdminKeyPrefix):
		return KindAdmin, nil
	case strings.HasPrefix(tok, auth.AccountKeyPrefix) && len(tok) > len(auth.AccountKeyPrefix):
		return KindAccount, nil
	case strings.HasPrefix(tok, auth.DevicePrefix) && len(tok) > len(auth.DevicePrefix):
		return KindDevice, nil
	}
	return "", exitcode.Usagef("the credential is not an admin key (sc_admin_), an account key (sc_acct_) or a device token (scd_)")
}

func validKind(k string) bool { return k == KindAdmin || k == KindAccount || k == KindDevice }

// Load reads the file. A missing file is no profiles. A file or directory that any group or other user can read or
// write is refused, and the message gives the chmod that fixes it. A symbolic link is refused.
func (s *Store) Load() (File, error) { return s.load(true) }

// LoadAny reads the file as Load does, but without checking the profiles' addresses. Only profile rm uses it, so that
// a bad address in one profile does not stop another profile from being removed.
func (s *Store) LoadAny() (File, error) { return s.load(false) }

func (s *Store) load(checkAddresses bool) (File, error) {
	empty := File{Version: fileVersion, Profiles: map[string]Profile{}}
	if err := s.checkDir(); err != nil {
		return File{}, err
	}
	path := s.path()
	fi, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, nil
	}
	if err != nil {
		return File{}, fmt.Errorf("cannot read the profiles file: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return File{}, exitcode.Usagef("%s is not a regular file; the profiles file must be one", path)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return File{}, exitcode.Usagef("%s has permissions %04o; the profiles file holds a credential, so only you may "+
			"read it: run chmod 600 %s", path, perm, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return File{}, fmt.Errorf("cannot read the profiles file: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return File{}, exitcode.Usagef("%s is not a valid profiles file", path)
	}
	if dec.More() {
		return File{}, exitcode.Usagef("%s is not a valid profiles file", path)
	}
	if f.Version != fileVersion {
		return File{}, exitcode.Usagef("%s has version %d; this CLI reads version %d", path, f.Version, fileVersion)
	}
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	for name, p := range f.Profiles {
		if err := ValidName(name); err != nil {
			return File{}, exitcode.Usagef("%s holds a profile name that is not valid", path)
		}
		if !validKind(p.Kind) {
			return File{}, exitcode.Usagef("%s holds a profile of an unknown kind", path)
		}
		// The address gets the rule add uses. The refusal names the profile, not the address: the address may hold a
		// credential.
		if checkAddresses {
			if _, err := client.ParseBaseURL(p.URL, true); err != nil {
				return File{}, exitcode.Usagef("%s: profile %s has an address that is not valid; remove it with profile rm",
					path, Shown(name))
			}
		}
	}
	return f, nil
}

// Save writes the file atomically: a random temporary file in the same directory, created with O_EXCL and mode 0600, is
// written, synced and renamed over the old file. A failure before the rename leaves the old file whole.
func (s *Store) Save(f File) error {
	f.Version = fileVersion
	if f.Profiles == nil {
		f.Profiles = map[string]Profile{}
	}
	if err := s.ensureDir(); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	suffix, err := newSuffix()
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.Dir, ".profiles-"+suffix+".tmp")
	w, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = w.Write(data)
	if err == nil {
		err = w.Sync()
	}
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil && s.beforeRename != nil {
		err = s.beforeRename()
	}
	if err == nil {
		err = os.Rename(tmp, s.path())
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// Update is the one way to change the file. It takes the lock file beside it, loads the file as it is now, calls change
// on it, and saves what change left, so a change another command made meanwhile is never undone. When change returns an
// error nothing is saved. The lock covers only this: never hold change open over a network call or a wait for a person.
func (s *Store) Update(change func(*File) error) error { return s.update(true, change) }

// UpdateAny is Update with LoadAny's reading: the profiles' addresses are not checked. Only profile rm uses it.
func (s *Store) UpdateAny(change func(*File) error) error { return s.update(false, change) }

func (s *Store) update(checkAddresses bool, change func(*File) error) error {
	if err := s.ensureDir(); err != nil {
		return err
	}
	lock, err := os.OpenFile(filepath.Join(s.Dir, lockName), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return fmt.Errorf("cannot open the profiles lock file: %w", err)
	}
	defer lock.Close()
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	defer cancel()
	if err := fsutil.Lock(ctx, lock); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("another selfcloud command has held the profiles file for %d seconds; try again", int(lockWait.Seconds()))
		}
		return fmt.Errorf("cannot lock the profiles file: %w", err)
	}
	defer func() { _ = fsutil.Unlock(lock) }()
	f, err := s.load(checkAddresses)
	if err != nil {
		return err
	}
	if err := change(&f); err != nil {
		return err
	}
	return s.Save(f)
}

// checkDir refuses a profiles directory that is not a directory or that any other user can read or enter.
func (s *Store) checkDir() error {
	fi, err := os.Stat(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("cannot read the profiles directory: %w", err)
	}
	if !fi.IsDir() {
		return exitcode.Usagef("%s is not a directory", s.Dir)
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return exitcode.Usagef("%s has permissions %04o; the profiles directory must be private: run chmod 700 %s",
			s.Dir, perm, s.Dir)
	}
	return nil
}

// ensureDir creates the directory with mode 0700 when it is missing, and checks it when it is there.
func (s *Store) ensureDir() error {
	if err := s.checkDir(); err != nil {
		return err
	}
	return os.MkdirAll(s.Dir, 0o700)
}

// newSuffix names the temporary file Save writes. A test replaces it to make the name known.
var newSuffix = func() (string, error) { return randomHex(8) }

func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// ReadCredentialFile reads a credential from a file the caller owns. The file must be regular and private (no group or
// other bits), and no larger than maxCredential.
func ReadCredentialFile(path string) (string, error) {
	fi, err := os.Lstat(path)
	if err != nil {
		return "", exitcode.Usagef("cannot read the token file")
	}
	if !fi.Mode().IsRegular() {
		return "", exitcode.Usagef("the token file must be a regular file")
	}
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return "", exitcode.Usagef("the token file has permissions %04o; run chmod 600 %s", perm, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", exitcode.Usagef("cannot read the token file")
	}
	defer f.Close()
	return ReadCredential(f)
}

// ReadCredential reads one line from r, which is a file or a pipe: standard input, for profile add. It returns the
// credential, which must be a key or a device token.
func ReadCredential(r io.Reader) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxCredential+1))
	if err != nil {
		return "", exitcode.Usagef("cannot read the credential")
	}
	if len(data) > maxCredential {
		return "", exitcode.Usagef("the credential is too long")
	}
	tok := strings.TrimSpace(string(data))
	if tok == "" {
		return "", exitcode.Usagef("no credential was given")
	}
	if _, err := KindOf(tok); err != nil {
		return "", err
	}
	return tok, nil
}
