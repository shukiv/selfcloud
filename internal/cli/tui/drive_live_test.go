// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/api"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// liveDrive is the TUI's drive on a real server on loopback, with an account, its key and a folder. Pieces are 1 MiB,
// so an upload can stop part way. pieceBytes counts the bytes of the pieces sent.
func liveDrive(t *testing.T) (drive, string, *atomic.Int64) {
	t.Helper()
	dir := t.TempDir()
	cfg := config.Defaults()
	cfg.DataDir = dir
	cfg.Storage.MinFree = 0
	cfg.Store.Path = filepath.Join(dir, "selfcloud.db")
	cfg.Upload.MaxChunkSize = 1 << 20
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := store.Open(ctx, store.Options{Path: cfg.Store.Path})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s, err := api.New(api.Options{Config: cfg, Store: st, Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	now := store.Now()
	acc := &store.Account{ID: id.New("acc"), Name: "tui", Status: store.AccountActive, CreatedAt: now, UpdatedAt: now}
	secret, prefix, hash := auth.NewKey(auth.AccountKeyPrefix)
	key := &store.APIKey{ID: id.New("key"), AccountID: acc.ID, Name: "test", Prefix: prefix, Hash: hash, CreatedAt: now}
	f := &store.Folder{ID: id.New("fld"), AccountID: acc.ID, Name: "tui", NameKey: "tui"}
	if err := st.Write(ctx, func(tx *store.Tx) error {
		if err := tx.InsertAccount(ctx, acc); err != nil {
			return err
		}
		if err := tx.InsertAPIKey(ctx, key); err != nil {
			return err
		}
		return tx.InsertFolder(ctx, f, "")
	}); err != nil {
		t.Fatal(err)
	}
	var pieceBytes atomic.Int64
	handler := s.Handler()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			pieceBytes.Add(r.ContentLength)
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("SELFCLOUD_PROFILES_DIR", filepath.Join(t.TempDir(), "profiles"))
	t.Setenv("SELFCLOUD_PROFILE", "")
	t.Setenv("SELFCLOUD_URL", "")
	t.Setenv("SELFCLOUD_TOKEN", secret)
	c, err := files.Dial(conn.Global{URL: srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	return drive{conn: c}, f.ID, &pieceBytes
}

func randomData(t *testing.T, n int) []byte {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

func writeFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// stopAt returns a report that cancels once more than n bytes are done.
func stopAt(n int64, cancel context.CancelFunc) func(Progress) {
	return func(p Progress) {
		if p.Done > n {
			cancel()
		}
	}
}

// TestDriveCopyAgainstTheServer runs the TUI's real transfers: a file and a folder each way, an upload and a download
// stopped part way and copied again, which go on from where they stopped, and nothing written to the process's
// streams.
func TestDriveCopyAgainstTheServer(t *testing.T) {
	d, folder, pieceBytes := liveDrive(t)
	local := t.TempDir()
	big := randomData(t, 3<<20)
	writeFile(t, filepath.Join(local, "big.bin"), big)
	writeFile(t, filepath.Join(local, "photos", "a.txt"), []byte("a"))
	writeFile(t, filepath.Join(local, "photos", "sub", "b.txt"), []byte("bb"))
	up := Transfer{Upload: true, Local: filepath.Join(local, "big.bin"), SpaceID: folder, Remote: "/", Size: int64(len(big))}

	run := func(ctx context.Context, t Transfer, report func(Progress)) (Progress, error) {
		return d.Copy(ctx, t, report)
	}
	stdout, stderr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, outW
	streams := make(chan []byte, 1)
	go func() { b, _ := io.ReadAll(outR); streams <- b }()
	restored := false
	restore := func() {
		if !restored {
			os.Stdout, os.Stderr = stdout, stderr
			_ = outW.Close()
			restored = true
		}
	}
	defer restore()

	ctx, cancel := context.WithCancel(context.Background())
	if _, err := run(ctx, up, stopAt(1<<20, cancel)); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped upload: %v", err)
	}
	before := pieceBytes.Load()
	p, err := run(context.Background(), up, nil)
	if err != nil || p.Files != 1 || p.Done != int64(len(big)) || p.Moved >= int64(len(big)) {
		t.Fatalf("resumed upload: %+v %v", p, err)
	}
	if sent := pieceBytes.Load() - before; sent == 0 || sent >= int64(len(big)) {
		t.Fatalf("the resumed upload sent %d of %d bytes", sent, len(big))
	}
	p, err = run(context.Background(), Transfer{Upload: true, Dir: true, Local: filepath.Join(local, "photos"),
		SpaceID: folder, Remote: "/"}, nil)
	if err != nil || p.Files != 2 || p.Failed != 0 {
		t.Fatalf("folder upload: %+v %v", p, err)
	}
	items, err := d.List(context.Background(), folder, "/")
	if err != nil || len(items) != 2 {
		t.Fatalf("drive listing %+v %v", items, err)
	}

	dest := t.TempDir()
	down := Transfer{SpaceID: folder, Remote: "/big.bin", Local: dest, Size: int64(len(big))}
	ctx, cancel = context.WithCancel(context.Background())
	if _, err := run(ctx, down, stopAt(1<<20, cancel)); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped download: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(dest, "big.bin.part")); err != nil || fi.Size() == 0 {
		t.Fatalf("no part file kept: %v", err)
	}
	p, err = run(context.Background(), down, nil)
	if err != nil || p.Files != 1 || p.Moved >= int64(len(big)) {
		t.Fatalf("resumed download: %+v %v", p, err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "big.bin")); err != nil || !bytes.Equal(got, big) {
		t.Fatalf("the downloaded file differs: %v", err)
	}
	p, err = run(context.Background(), Transfer{Dir: true, SpaceID: folder, Remote: "/photos", Local: dest}, nil)
	if err != nil || p.Files != 2 {
		t.Fatalf("folder download: %+v %v", p, err)
	}
	if got, err := os.ReadFile(filepath.Join(dest, "photos", "sub", "b.txt")); err != nil || string(got) != "bb" {
		t.Fatalf("the downloaded folder differs: %q %v", got, err)
	}
	if _, err := run(context.Background(), down, nil); err == nil {
		t.Fatal("a download over a local file was taken without Replace")
	}
	down.Replace = true
	if _, err := run(context.Background(), down, nil); err != nil {
		t.Fatalf("download with Replace: %v", err)
	}

	// Keep both: the outcome carries the name the server gave the copy.
	p, err = run(context.Background(), Transfer{Upload: true, Local: filepath.Join(local, "big.bin"), SpaceID: folder,
		Remote: "/", Size: int64(len(big)), Rename: true}, nil)
	if err != nil || p.Name != "big (1).bin" || p.Renamed != 1 {
		t.Fatalf("keep both: %+v %v", p, err)
	}
	// A folder copy stopped part way ends as stopped, as a file's does.
	writeFile(t, filepath.Join(local, "album", "track.bin"), big)
	ctx, cancel = context.WithCancel(context.Background())
	if _, err := run(ctx, Transfer{Upload: true, Dir: true, Local: filepath.Join(local, "album"), SpaceID: folder,
		Remote: "/"}, stopAt(1<<20, cancel)); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped folder upload: %v", err)
	}
	// A name get will not write under is refused in plain words, with no command to run.
	writeFile(t, filepath.Join(local, ".hidden"), []byte("h"))
	if _, err := run(context.Background(), Transfer{Upload: true, Local: filepath.Join(local, ".hidden"),
		SpaceID: folder, Remote: "/", Size: 1}, nil); err != nil {
		t.Fatal(err)
	}
	_, err = run(context.Background(), Transfer{SpaceID: folder, Remote: "/.hidden", Local: t.TempDir(), Size: 1}, nil)
	if err == nil || !strings.Contains(err.Error(), "starts with a dot") || strings.Contains(err.Error(), "selfcloud") {
		t.Fatalf("hidden name: %v", err)
	}
	restore()
	if out := <-streams; len(out) != 0 {
		t.Fatalf("the transfers wrote to the process's streams: %q", out)
	}
}
