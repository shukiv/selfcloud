// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func expiryFixture(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "profiles")
	t.Setenv("SELFCLOUD_PROFILES_DIR", dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func makePartRecord(t *testing.T, part string, size int64, recordTime, fileTime time.Time) {
	t.Helper()
	if err := os.WriteFile(part, []byte(strings.Repeat("x", int(size))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(part, fileTime, fileTime); err != nil {
		t.Fatal(err)
	}
	if err := saveDownloadRecord(downloadRecord{Part: part, Server: "https://example.com", Node: id.Derive("nod", part),
		ETag: `"version"`, Size: size, StartedAt: recordTime}); err != nil {
		t.Fatal(err)
	}
}

func TestPruneDownloadRecordsRequiresBothTimesAndSafeRecordedFile(t *testing.T) {
	expiryFixture(t)
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	old := now.Add(-25 * time.Hour)
	fresh := now.Add(-23 * time.Hour)
	removed := filepath.Join(t.TempDir(), "removed.part")
	keptFresh := filepath.Join(t.TempDir(), "fresh.part")
	noRecord := filepath.Join(t.TempDir(), "orphan.part")
	link := filepath.Join(t.TempDir(), "link.part")
	linkTarget := filepath.Join(t.TempDir(), "link-target")
	oversize := filepath.Join(t.TempDir(), "oversize.part")
	missing := filepath.Join(t.TempDir(), "missing.part")
	oldRecordFreshFile := filepath.Join(t.TempDir(), "old-record.part")
	freshRecordOldFile := filepath.Join(t.TempDir(), "fresh-record.part")
	makePartRecord(t, removed, 5, old, old)
	makePartRecord(t, keptFresh, 5, fresh, fresh)
	makePartRecord(t, link, 5, old, old)
	makePartRecord(t, oversize, 5, old, old)
	makePartRecord(t, missing, 5, old, old)
	makePartRecord(t, oldRecordFreshFile, 5, old, now.Add(-time.Minute))
	makePartRecord(t, freshRecordOldFile, 5, now.Add(-time.Minute), old)
	if err := os.WriteFile(noRecord, []byte("orphan"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(linkTarget, []byte("target"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkTarget, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(oversize, []byte("too large"), 0o600); err != nil {
		t.Fatal(err)
	}
	got := pruneDownloadRecords(now, &bytes.Buffer{})
	if len(got) != 1 || got[0].Path != removed || got[0].Size != 5 || got[0].IdleSeconds != int64(25*time.Hour/time.Second) {
		t.Fatalf("expired parts = %#v", got)
	}
	for _, path := range []string{keptFresh, noRecord, link, linkTarget, oversize, oldRecordFreshFile, freshRecordOldFile} {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s was removed: %v", path, err)
		}
	}
	for _, path := range []string{keptFresh, link, oversize, oldRecordFreshFile, freshRecordOldFile} {
		if _, err := loadDownloadRecord(path); err != nil {
			t.Errorf("record for %s was removed: %v", path, err)
		}
	}
	if _, err := loadDownloadRecord(missing); !errors.Is(err, errNoRecord) {
		t.Errorf("record for gone part remains: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(filepath.Dir(removed), downloadKey(removed))); !os.IsNotExist(err) {
		t.Errorf("removed part's record still exists: %v", err)
	}
}

func TestPruneExpiredUploadsForgetsOnlyPastExpiry(t *testing.T) {
	expiryFixture(t)
	now := time.Now().UTC()
	makeUpload := func(seed string, expiry time.Time) uploadRecord {
		return uploadRecord{ID: id.Derive("upl", seed), Server: "https://example.com", Local: filepath.Join(t.TempDir(), seed),
			Folder: id.Derive("fld", seed), Name: seed, OnConflict: "fail", Size: 10, ExpiresAt: expiry}
	}
	expired := makeUpload("expired", now.Add(-time.Second))
	live := makeUpload("live", now.Add(time.Hour))
	if err := saveUploadRecord(expired); err != nil {
		t.Fatal(err)
	}
	if err := saveUploadRecord(live); err != nil {
		t.Fatal(err)
	}
	pruneExpiredUploads(now)
	if _, err := loadUploadRecord(expired.ID); !errors.Is(err, errNoRecord) {
		t.Errorf("expired upload record remains: %v", err)
	}
	if _, err := loadUploadRecord(live.ID); err != nil {
		t.Errorf("live upload record was removed: %v", err)
	}
}

func TestPruneTransferStateReportInEveryMode(t *testing.T) {
	for _, mode := range []string{"default", "quiet", "json"} {
		t.Run(mode, func(t *testing.T) {
			part := filepath.Join(t.TempDir(), "report.part")
			parts := []expiredPart{{Path: part, Size: 4, IdleSeconds: int64(26 * time.Hour / time.Second)}}
			var stderr bytes.Buffer
			reportExpiredParts(&stderr, parts)
			want := "selfcloud: attention: removed half-downloaded " + part + " (4 B, not continued for 26 h)\n"
			if stderr.String() != want {
				t.Fatalf("stderr = %q, want %q", stderr.String(), want)
			}
			data, err := json.Marshal(map[string]any{"expired_parts": parts})
			if err != nil || !strings.Contains(string(data), `"expired_parts":[{"path":"`+part+`","size":4,"idle_seconds":93600}]`) {
				t.Fatalf("JSON report = %s, %v", data, err)
			}
		})
	}
}

func TestReportExpiredPartsPrintsEachPath(t *testing.T) {
	for _, count := range []int{1, 3, 5} {
		parts := make([]expiredPart, count)
		for i := range parts {
			parts[i] = expiredPart{Path: filepath.Join(t.TempDir(), "part"), Size: 4, IdleSeconds: 26 * 3600}
		}
		var stderr bytes.Buffer
		reportExpiredParts(&stderr, parts)
		lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
		if len(lines) != count {
			t.Errorf("%d paths produced %d report lines: %q", count, len(lines), stderr.String())
		}
		for i, line := range lines {
			want := "selfcloud: attention: removed half-downloaded " + parts[i].Path + " (4 B, not continued for 26 h)"
			if line != want {
				t.Errorf("line %d = %q, want %q", i, line, want)
			}
		}
	}
}
