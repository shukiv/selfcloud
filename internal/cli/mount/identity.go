// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/fsutil"
)

const legacySpoolIdentity = "selfcloud-mount-local"

// identityDirectoryPart is the stable per-account directory name used by caches and spools.
func identityDirectoryPart(identity string) string {
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])[:16]
}

func spoolDirectory(cacheDir, identity string) string {
	return filepath.Join(cacheDir, "spool", identityDirectoryPart(identity))
}

const identityNotVerified = "the server did not identify this account; writes are disabled until identity can be verified"

// noAnswerError keeps the text the CLI always showed and matches ErrServerNotAnswering; cause is the transport or API error.
type noAnswerError struct{ cause error }

func (noAnswerError) Error() string        { return identityNotVerified }
func (e noAnswerError) Unwrap() error      { return e.cause }
func (noAnswerError) Is(target error) bool { return target == ErrServerNotAnswering }

// ErrServerNotAnswering marks an identity lookup that got no usable answer: the server could not be reached, or it
// answered 429, 5xx, or a 401/403 without its error envelope (a proxy's page). It says nothing about the account, so a
// caller must not treat it as "not identified".
var ErrServerNotAnswering = errors.New("the server is not answering")

// ServerNotAnswering reports whether err is a transport failure, a 429, a 5xx, or a 401/403 with no error code: a
// proxy, firewall or CDN in front of the server answers that way, while the server's own refusal carries a code.
func ServerNotAnswering(err error) bool {
	var transport *client.TransportError
	if errors.As(err, &transport) {
		return true
	}
	var api *client.APIError
	if !errors.As(err, &api) {
		return false
	}
	if api.Status == http.StatusUnauthorized || api.Status == http.StatusForbidden {
		return api.Code == ""
	}
	return api.Status == http.StatusTooManyRequests || api.Status >= 500
}

// MountIdentity returns a stable identity for the credential accepted by the server. The write spool uses it to keep
// pending writes separate when different accounts mount the same cache directory.
func MountIdentity(c *client.Client) (string, error) {
	return mountIdentity(context.Background(), c)
}

func mountIdentity(parent context.Context, c *client.Client) (string, error) {
	type identityReply struct {
		User *struct {
			ID string `json:"id"`
		} `json:"user"`
		Key *struct {
			ID string `json:"id"`
		} `json:"key"`
		Account *struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	if c != nil {
		ctx, cancel := context.WithTimeout(parent, 5*time.Second)
		defer cancel()
		resp, err := c.Do(ctx, client.Request{Method: "GET", Path: "/api/v1/whoami", Accept: "application/json"})
		if err != nil && ServerNotAnswering(err) {
			return "", noAnswerError{cause: err}
		}
		if err == nil {
			var who identityReply
			if json.Unmarshal(resp.Body, &who) == nil {
				switch {
				case who.User != nil && who.User.ID != "":
					return c.BaseURL() + "\x00user:" + who.User.ID, nil
				case who.Key != nil && who.Key.ID != "":
					return c.BaseURL() + "\x00key:" + who.Key.ID, nil
				case who.Account != nil && who.Account.ID != "":
					return c.BaseURL() + "\x00account:" + who.Account.ID, nil
				}
			}
		}
	}
	return "", errors.New(identityNotVerified)
}

// MountIdentityWithRetry retries a short identity lookup while the desktop mount is starting.
func MountIdentityWithRetry(ctx context.Context, c *client.Client) (string, error) {
	waits := [...]time.Duration{time.Second, 3 * time.Second}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		identity, err := mountIdentity(ctx, c)
		if err == nil {
			return identity, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if attempt < len(waits) {
			timer := time.NewTimer(waits[attempt])
			select {
			case <-ctx.Done():
				if !timer.Stop() {
					select {
					case <-timer.C:
					default:
					}
				}
				return "", ctx.Err()
			case <-timer.C:
			}
		}
	}
	return "", lastErr
}

// AdoptLegacySpool moves unscoped pending writes to the identity's spool once. The first account mounted after the
// update receives the leftovers. A same-account writer with access may receive another person's leftovers once; the
// server still checks that account's access when each write is uploaded.
func AdoptLegacySpool(cacheDir, identity string, note func(string)) error {
	if identity == "" {
		return nil
	}
	legacyDir := spoolDirectory(cacheDir, legacySpoolIdentity)
	identityDir := spoolDirectory(cacheDir, identity)
	if legacyDir == identityDir {
		return nil
	}
	if _, err := os.Stat(legacyDir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect the previous write spool: %w", err)
	}
	if err := os.MkdirAll(identityDir, 0o700); err != nil {
		return fmt.Errorf("create the account write spool: %w", err)
	}
	if err := os.Chmod(identityDir, 0o700); err != nil {
		return fmt.Errorf("protect the account write spool: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(legacyDir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open the previous write spool lock: %w", err)
	}
	if err := fsutil.TryLock(lock); err != nil {
		_ = lock.Close()
		return fmt.Errorf("the previous write spool is still in use: %w", err)
	}
	locked := true
	defer func() {
		if locked {
			_ = fsutil.Unlock(lock)
			_ = lock.Close()
		}
	}()
	targetLock, err := os.OpenFile(filepath.Join(identityDir, ".lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open the account write spool lock: %w", err)
	}
	if err := fsutil.TryLock(targetLock); err != nil {
		_ = targetLock.Close()
		return fmt.Errorf("the account write spool is still in use: %w", err)
	}
	defer func() {
		_ = fsutil.Unlock(targetLock)
		_ = targetLock.Close()
	}()
	entries, err := os.ReadDir(legacyDir)
	if err != nil {
		return fmt.Errorf("read the previous write spool: %w", err)
	}
	recordNames := make(map[string]bool)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			recordNames[strings.TrimSuffix(entry.Name(), ".json")] = true
		}
	}
	leftovers := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		recordPath := filepath.Join(legacyDir, entry.Name())
		data, err := os.ReadFile(recordPath)
		if err != nil {
			noteKeptSpool(note, entry.Name(), "cannot read record: "+err.Error())
			leftovers = true
			continue
		}
		var record spoolRecord
		if err := json.Unmarshal(data, &record); err != nil || !validSpoolID(record.ID) || record.Size < 0 {
			if err == nil {
				err = errors.New("invalid spool record ID or size")
			}
			noteKeptSpool(note, entry.Name(), "invalid record: "+err.Error())
			leftovers = true
			continue
		}
		dataPath := filepath.Join(legacyDir, record.ID+".data")
		info, err := os.Stat(dataPath)
		if err != nil {
			reason := "cannot inspect data file " + filepath.Base(dataPath) + ": " + err.Error()
			noteKeptSpool(note, entry.Name(), reason)
			leftovers = true
			continue
		}
		if !info.Mode().IsRegular() {
			noteKeptSpool(note, entry.Name(), "data file "+filepath.Base(dataPath)+" is not a regular file")
			leftovers = true
			continue
		}
		adopted, alreadyAdopted, err := adoptSpoolPair(identityDir, record, dataPath)
		if err != nil {
			if errors.Is(err, errStaleAdoption) {
				noteKeptSpool(note, entry.Name(), "the adopted spool has changed; keeping the previous copy")
				leftovers = true
				continue
			}
			if isTargetSpoolError(err) {
				return fmt.Errorf("adopt previous spool record %s: %w", entry.Name(), err)
			}
			noteKeptSpool(note, entry.Name(), "cannot adopt record: "+err.Error())
			leftovers = true
			continue
		}
		if err := os.Remove(recordPath); err != nil {
			if !alreadyAdopted {
				if removeErr := os.Remove(filepath.Join(identityDir, adopted.ID+".json")); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					return fmt.Errorf("remove incomplete adopted record %s: %w", entry.Name(), removeErr)
				}
				if removeErr := os.Remove(filepath.Join(identityDir, adopted.ID+".data")); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					return fmt.Errorf("remove incomplete adopted data %s: %w", adopted.ID, removeErr)
				}
			}
			noteKeptSpool(note, entry.Name(), "cannot remove adopted source record: "+err.Error())
			leftovers = true
			continue
		}
		if err := os.Remove(dataPath); err != nil {
			noteKeptSpool(note, filepath.Base(dataPath), "adopted record but cannot remove old data: "+err.Error())
			leftovers = true
		}
		if note != nil {
			targetName := adopted.TargetName
			if targetName == "" {
				targetName = adopted.Name
			}
			if targetName != "" {
				note("adopted pending write: " + targetName)
			} else {
				note("adopted pending write")
			}
		}
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasSuffix(name, ".data") && !recordNames[strings.TrimSuffix(name, ".data")] {
			noteKeptSpool(note, name, "no matching record")
			leftovers = true
			continue
		}
		if strings.HasPrefix(name, ".seed-") || strings.HasPrefix(name, ".record-") {
			if err := os.Remove(filepath.Join(legacyDir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				noteKeptSpool(note, name, "cannot remove temporary file: "+err.Error())
				leftovers = true
			}
		}
	}
	remaining, err := os.ReadDir(legacyDir)
	if err != nil {
		return fmt.Errorf("inspect the previous write spool: %w", err)
	}
	for _, entry := range remaining {
		if entry.Name() != ".lock" {
			leftovers = true
			break
		}
	}
	if err := fsutil.Unlock(lock); err != nil {
		return fmt.Errorf("unlock the previous write spool: %w", err)
	}
	if err := lock.Close(); err != nil {
		return fmt.Errorf("close the previous write spool lock: %w", err)
	}
	locked = false
	if leftovers {
		return nil
	}
	if err := os.Remove(filepath.Join(legacyDir, ".lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove the previous write spool lock: %w", err)
	}
	if err := os.Remove(legacyDir); err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, syscall.ENOTEMPTY) {
		return fmt.Errorf("remove the empty previous write spool: %w", err)
	}
	return nil
}

func noteKeptSpool(note func(string), name, reason string) {
	if note != nil {
		note(fmt.Sprintf("kept previous spool file %s: %s; it remains in the previous spool folder", name, reason))
	}
}

type targetSpoolError struct{ err error }

func (e targetSpoolError) Error() string { return e.err.Error() }
func (e targetSpoolError) Unwrap() error { return e.err }

func isTargetSpoolError(err error) bool {
	var targetErr targetSpoolError
	return errors.As(err, &targetErr)
}

func adoptSpoolPair(targetDir string, record spoolRecord, sourceData string) (spoolRecord, bool, error) {
	targetRecord := filepath.Join(targetDir, record.ID+".json")
	if _, err := os.Stat(targetRecord); err == nil {
		encoded, marshalErr := json.Marshal(record)
		if marshalErr != nil {
			return spoolRecord{}, false, fmt.Errorf("encode previous spool record: %w", marshalErr)
		}
		targetBytes, readErr := os.ReadFile(targetRecord)
		if readErr != nil {
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("read existing adopted spool record: %w", readErr)}
		}
		equal := bytes.Equal(targetBytes, encoded)
		if equal {
			equal, err = equalSpoolData(filepath.Join(targetDir, record.ID+".data"), sourceData)
			if err != nil {
				return spoolRecord{}, false, targetSpoolError{fmt.Errorf("compare existing adopted spool data: %w", err)}
			}
		}
		if equal {
			return record, true, nil
		}
		return spoolRecord{}, false, errStaleAdoption
	} else if !errors.Is(err, os.ErrNotExist) {
		return spoolRecord{}, false, targetSpoolError{fmt.Errorf("inspect existing adopted spool record: %w", err)}
	}
	for attempt := 0; attempt < 16; attempt++ {
		candidate := record.ID
		if attempt > 0 {
			var raw [16]byte
			if _, err := rand.Read(raw[:]); err != nil {
				return spoolRecord{}, false, fmt.Errorf("make a unique spool ID: %w", err)
			}
			candidate = hex.EncodeToString(raw[:])
		}
		targetData := filepath.Join(targetDir, candidate+".data")
		targetRecord := filepath.Join(targetDir, candidate+".json")
		dataFile, err := os.OpenFile(targetData, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("create adopted spool data: %w", err)}
		}
		if err := copySync(dataFile, sourceData); err != nil {
			_ = dataFile.Close()
			_ = os.Remove(targetData)
			return spoolRecord{}, false, err
		}
		if err := dataFile.Close(); err != nil {
			_ = os.Remove(targetData)
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("close adopted spool data: %w", err)}
		}
		adopted := record
		adopted.ID = candidate
		encoded, err := json.Marshal(adopted)
		if err != nil {
			_ = os.Remove(targetData)
			return spoolRecord{}, false, fmt.Errorf("encode adopted spool record: %w", err)
		}
		recordFile, err := os.OpenFile(targetRecord, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			_ = os.Remove(targetData)
			continue
		}
		if err != nil {
			_ = os.Remove(targetData)
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("create adopted spool record: %w", err)}
		}
		if _, err := recordFile.Write(encoded); err == nil {
			err = recordFile.Sync()
		}
		if closeErr := recordFile.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(targetRecord)
			_ = os.Remove(targetData)
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("write adopted spool record: %w", err)}
		}
		directory, err := os.Open(targetDir)
		if err != nil {
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("open adopted spool directory: %w", err)}
		}
		err = directory.Sync()
		if closeErr := directory.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return spoolRecord{}, false, targetSpoolError{fmt.Errorf("sync adopted spool directory: %w", err)}
		}
		return adopted, false, nil
	}
	return spoolRecord{}, false, errors.New("could not find a free spool file name")
}

var errStaleAdoption = errors.New("legacy spool copy differs from the adopted spool")

func equalSpoolData(leftPath, rightPath string) (bool, error) {
	leftInfo, err := os.Stat(leftPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	rightInfo, err := os.Stat(rightPath)
	if err != nil {
		return false, err
	}
	if leftInfo.Size() != rightInfo.Size() {
		return false, nil
	}
	left, err := os.Open(leftPath)
	if err != nil {
		return false, err
	}
	defer left.Close()
	right, err := os.Open(rightPath)
	if err != nil {
		return false, err
	}
	defer right.Close()
	leftChunk, rightChunk := make([]byte, 64<<10), make([]byte, 64<<10)
	remaining := leftInfo.Size()
	for remaining > 0 {
		chunk := int64(len(leftChunk))
		if remaining < chunk {
			chunk = remaining
		}
		if _, err := io.ReadFull(left, leftChunk[:chunk]); err != nil {
			return false, err
		}
		if _, err := io.ReadFull(right, rightChunk[:chunk]); err != nil {
			return false, err
		}
		if !bytes.Equal(leftChunk[:chunk], rightChunk[:chunk]) {
			return false, nil
		}
		remaining -= chunk
	}
	return true, nil
}

func copySync(dst *os.File, source string) error {
	src, err := os.Open(source)
	if err != nil {
		return fmt.Errorf("open previous spool data: %w", err)
	}
	defer src.Close()
	tracked := &spoolSourceReader{reader: src}
	if _, err := io.Copy(dst, tracked); err != nil {
		if tracked.err != nil {
			return fmt.Errorf("read previous spool data: %w", tracked.err)
		}
		return targetSpoolError{fmt.Errorf("copy previous spool data: %w", err)}
	}
	if err := dst.Sync(); err != nil {
		return targetSpoolError{fmt.Errorf("sync adopted spool data: %w", err)}
	}
	return nil
}

type spoolSourceReader struct {
	reader io.Reader
	err    error
}

func (r *spoolSourceReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	if err != nil {
		r.err = err
	}
	return n, err
}

// SpooledCount returns how many spool records (*.json files) wait in cacheDir/spool and in each of its
// direct subdirectories: the per-identity directories plus the legacy flat layout. It reads only the disk,
// so it works when no mount is running.
func SpooledCount(cacheDir string) (int, error) {
	root := filepath.Join(cacheDir, "spool")
	count, err := countSpoolRecords(root)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return 0, fmt.Errorf("read spool directory: %w", err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		n, err := countSpoolRecords(filepath.Join(root, entry.Name()))
		if err != nil {
			return 0, err
		}
		count += n
	}
	return count, nil
}

func countSpoolRecords(dir string) (int, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, err
		}
		return 0, fmt.Errorf("read spool directory: %w", err)
	}
	n := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			n++
		}
	}
	return n, nil
}
