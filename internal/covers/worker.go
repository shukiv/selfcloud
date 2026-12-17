// SPDX-License-Identifier: AGPL-3.0-or-later

package covers

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/derived"
	"github.com/shukiv/selfcloud/internal/store"
)

// coverSize is the longer edge of a stored cover, in pixels.
const coverSize = 500

// missWait is how long a pair with no cover waits before a caller may ask again.
const missWait = 30 * 24 * time.Hour

// giveUpWait is how long a pair waits after its fifth transient failure.
const giveUpWait = 24 * time.Hour

// idleWait is the longest the worker sleeps without being woken.
const idleWait = time.Minute

// retryWaits are the waits after transient failures one to four; the fifth gives up for a day.
var retryWaits = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, 2 * time.Hour}

// Reencode turns the fetched image into the stored JPEG. The server passes the derived pool's Reencode.
// shortcut: Reencode runs outside the pool's worker slots (at most one extra child); upgrade if covers run in parallel.
type Reencode func(ctx context.Context, src *os.File, size int, out io.Writer) error

// WorkerOptions configure a Worker.
type WorkerOptions struct {
	Store *store.Store
	// Dir is the cover cache, <data_dir>/album-covers. Its temporary files go under Dir/tmp.
	Dir string
	// Enabled reads album_covers.enabled while the server runs, never the boot copy.
	Enabled func() bool
	Lookup  Lookup
	// Reencode is the child-process re-encoder. It must be present before the worker can store a fetched image.
	Reencode Reencode
	// Now is the clock. Nil means time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// Worker finds album covers in the background, one pair at a time.
type Worker struct {
	o    WorkerOptions
	wake chan struct{}
}

// NewWorker builds a worker. Its dependencies may be replaced before Run, which tests do.
func NewWorker(o WorkerOptions) *Worker {
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	return &Worker{o: o, wake: make(chan struct{}, 1)}
}

// Wake asks the worker to look for work now.
func (w *Worker) Wake() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Run works until ctx is cancelled. While album_covers.enabled is off it calls nothing out.
func (w *Worker) Run(ctx context.Context) {
	w.cleanTemporaryFiles()
	for {
		if !w.o.Enabled() {
			if !w.sleep(ctx, idleWait) {
				return
			}
			continue
		}
		row, err := w.o.Store.ClaimDueAlbumCover(ctx, w.o.Now())
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) && ctx.Err() == nil {
				w.o.Log.Warn("cannot claim an album cover", "error_class", errorClass(err))
			}
			if !w.sleep(ctx, idleWait) {
				return
			}
			continue
		}
		w.process(ctx, row)
	}
}

// sleep waits for the timer, a Wake, or the context's end. It reports false when the context ended.
func (w *Worker) sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-w.wake:
		return true
	case <-t.C:
		return true
	}
}

// process finds one pair's cover and records the outcome.
func (w *Worker) process(ctx context.Context, row *store.AlbumCover) {
	mbid, err := w.o.Lookup.Find(ctx, row.Artist, row.Album)
	if err == nil {
		if !w.o.Enabled() {
			return
		}
		var img []byte
		img, err = w.o.Lookup.Front(ctx, mbid)
		if err == nil {
			w.store(ctx, row, mbid, img)
			return
		}
	}
	w.fail(ctx, row, err)
}

// store writes the fetched image as a JPEG and marks the row ready.
func (w *Worker) store(ctx context.Context, row *store.AlbumCover, mbid string, img []byte) {
	if w.o.Reencode == nil {
		w.fail(ctx, row, errors.New("covers: image re-encoder is not configured"))
		return
	}
	tmpDir := filepath.Join(w.o.Dir, "tmp")
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		w.fail(ctx, row, fmt.Errorf("covers: temporary directory: %w", err))
		return
	}
	src, err := os.CreateTemp(tmpDir, "src-*.img")
	if err != nil {
		w.fail(ctx, row, fmt.Errorf("covers: temporary file: %w", err))
		return
	}
	srcPath := src.Name()
	defer os.Remove(srcPath)
	if _, err := src.Write(img); err != nil {
		src.Close()
		w.fail(ctx, row, fmt.Errorf("covers: writing the fetched image: %w", err))
		return
	}
	if _, err := src.Seek(0, io.SeekStart); err != nil {
		src.Close()
		w.fail(ctx, row, fmt.Errorf("covers: rewinding the fetched image: %w", err))
		return
	}
	defer src.Close()

	if err := os.MkdirAll(w.o.Dir, 0o700); err != nil {
		w.fail(ctx, row, fmt.Errorf("covers: cache directory: %w", err))
		return
	}
	out, err := os.CreateTemp(w.o.Dir, ".cover-*.jpg")
	if err != nil {
		w.fail(ctx, row, fmt.Errorf("covers: output file: %w", err))
		return
	}
	outPath := out.Name()
	h := sha256.New()
	if err = w.o.Reencode(ctx, src, coverSize, io.MultiWriter(out, h)); err != nil {
		out.Close()
		os.Remove(outPath)
		w.fail(ctx, row, err)
		return
	}
	syncErr := out.Sync()
	closeErr := out.Close()
	if err == nil {
		err = errors.Join(syncErr, closeErr)
	}
	if err != nil {
		os.Remove(outPath)
		w.fail(ctx, row, fmt.Errorf("covers: writing the cover: %w", err))
		return
	}
	if ctx.Err() != nil {
		os.Remove(outPath)
		return
	}
	sum := hex.EncodeToString(h.Sum(nil))
	final := filepath.Join(w.o.Dir, sum+".jpg")
	if err := os.Rename(outPath, final); err != nil {
		os.Remove(outPath)
		w.fail(ctx, row, fmt.Errorf("covers: publishing the cover: %w", err))
		return
	}
	var marked bool
	if err := w.o.Store.Write(ctx, func(tx *store.Tx) error {
		var err error
		marked, err = tx.MarkAlbumCoverReady(ctx, row.AccountID, row.Key, mbid, sum, fileSize(final), w.o.Now())
		return err
	}); err != nil {
		w.o.Log.Warn("cannot record an album cover", "error_class", errorClass(err), "attempt", row.Attempts)
		return
	}
	if marked {
		w.o.Log.Info("album cover ready", "state", "ready")
	}
}

// fail records a lookup or store failure: no cover is a miss for 30 days, and a transient failure is retried with a
// growing wait, then given up for a day.
func (w *Worker) fail(ctx context.Context, row *store.AlbumCover, cause error) {
	if ctx.Err() != nil {
		return
	}
	if errors.Is(cause, ErrNotFound) || errors.Is(cause, ErrUnusable) || errors.Is(cause, derived.ErrUnusableReencode) {
		w.o.Log.Info("album cover none", "state", "none")
		if err := w.o.Store.Write(ctx, func(tx *store.Tx) error {
			_, err := tx.MarkAlbumCoverNone(ctx, row.AccountID, row.Key, w.o.Now().Add(missWait), w.o.Now())
			return err
		}); err != nil {
			w.o.Log.Warn("cannot record a missing album cover", "error_class", errorClass(err), "attempt", row.Attempts)
		}
		return
	}
	attempts := row.Attempts + 1
	w.o.Log.Warn("album cover lookup failed", "error_class", errorClass(cause), "attempt", attempts)
	if attempts >= 5 {
		if err := w.o.Store.Write(ctx, func(tx *store.Tx) error {
			_, err := tx.MarkAlbumCoverNone(ctx, row.AccountID, row.Key, w.o.Now().Add(giveUpWait), w.o.Now())
			return err
		}); err != nil {
			w.o.Log.Warn("cannot record a given-up album cover", "error_class", errorClass(err), "attempt", attempts)
		}
		return
	}
	if err := w.o.Store.Write(ctx, func(tx *store.Tx) error {
		_, err := tx.RetryAlbumCover(ctx, row.AccountID, row.Key, attempts, w.o.Now().Add(retryWaits[attempts-1]), w.o.Now())
		return err
	}); err != nil {
		w.o.Log.Warn("cannot record an album cover retry", "error_class", errorClass(err), "attempt", attempts)
	}
}

func errorClass(err error) string {
	switch {
	case errors.Is(err, ErrNotFound):
		return "not_found"
	case errors.Is(err, ErrUnusable), errors.Is(err, derived.ErrUnusableReencode):
		return "unusable"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, derived.ErrReencodeTimeout):
		return "timeout"
	default:
		return "transient"
	}
}

// cleanTemporaryFiles removes files left by an interrupted cover write before this worker starts claiming rows.
func (w *Worker) cleanTemporaryFiles() {
	for _, dir := range []struct {
		path  string
		match func(string) bool
	}{
		{path: filepath.Join(w.o.Dir, "tmp"), match: func(string) bool { return true }},
		{path: w.o.Dir, match: func(name string) bool { return strings.HasPrefix(name, ".cover-") && strings.HasSuffix(name, ".jpg") }},
	} {
		entries, err := os.ReadDir(dir.path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			w.o.Log.Warn("cannot inspect album cover temporary files", "error_class", errorClass(err))
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() && dir.match(entry.Name()) {
				if err := os.Remove(filepath.Join(dir.path, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
					w.o.Log.Warn("cannot remove an album cover temporary file", "error_class", errorClass(err))
				}
			}
		}
	}
}

func fileSize(path string) int64 {
	if fi, err := os.Stat(path); err == nil {
		return fi.Size()
	}
	return 0
}
