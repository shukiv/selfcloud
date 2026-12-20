// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"testing"
	"time"
)

// A previous tags reader's ready values stay available while the new converter is queued.
func TestAudioTagsFallsBackToPreviousConverter(t *testing.T) {
	t.Parallel()
	s, _ := searchFixture(t)
	ctx := context.Background()
	now := time.UnixMilli(1_000)
	err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertBlob(ctx, &Blob{ID: "blb_a", AccountID: "acc_a", Size: 10, SHA256: "00", State: BlobLive,
			CreatedAt: now}); err != nil {
			return err
		}
		n := node("nod_a", "fld_a", "nod_root", "song.mp3", "file")
		n.BlobID = "blb_a"
		if err := tx.InsertNodeNoIndex(ctx, n); err != nil {
			return err
		}
		if _, err := tx.InsertDerivedPending(ctx, &Derived{ID: "drv_old", AccountID: "acc_a", BlobID: "blb_a",
			Kind: AudioTagsKind, Converter: "tags-go-1+abc", CreatedAt: now}); err != nil {
			return err
		}
		if _, err := tx.CompleteDerived(ctx, "acc_a", "drv_old", 0, "", now); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_a", AudioTags{Title: "Old read", DurationMS: 5})
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "tags-go-1+abc")
	if err != nil || got["nod_a"].Title != "Old read" {
		t.Fatalf("under its own converter: %+v %v, want the values", got, err)
	}
	got, err = s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "tags-go-2+def")
	if err != nil || got["nod_a"].Title != "Old read" || !got["nod_a"].Stale || got["nod_a"].BlobID != "blb_a" {
		t.Fatalf("under a newer converter: %+v %v, want previous values marked stale", got, err)
	}
	// A converter that is not the next reader does not fall back: an unknown key shows nothing.
	if got, err := s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "other"); err != nil || len(got) != 0 {
		t.Fatalf("under an unrelated converter: %+v %v, want no values", got, err)
	}

	// Lyrics stored while only the previous read is ready are not announced, and not served: the new read has not run.
	if err := s.Write(ctx, func(tx *Tx) error {
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_a", AudioTags{Title: "Old read", Lyrics: "la la"})
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "tags-go-2+def")
	if err != nil || got["nod_a"].HasLyrics {
		t.Fatalf("stale values: %+v %v, want no lyrics announced", got, err)
	}
	if text, ok, err := s.AudioLyrics(ctx, "acc_a", "nod_a", "tags-go-2+def"); err != nil || ok || text != "" {
		t.Fatalf("lyrics before the new read: %q %v %v, want none", text, ok, err)
	}

	// The new read is done: its values win, are not stale, and its lyrics are served.
	if err := s.Write(ctx, func(tx *Tx) error {
		if _, err := tx.InsertDerivedPending(ctx, &Derived{ID: "drv_new", AccountID: "acc_a", BlobID: "blb_a",
			Kind: AudioTagsKind, Converter: "tags-go-2+def", CreatedAt: now}); err != nil {
			return err
		}
		if _, err := tx.CompleteDerived(ctx, "acc_a", "drv_new", 0, "", now); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_a", AudioTags{Title: "New read", Genres: []string{"Rock", "Jazz"},
			Track: 3, TrackTotal: 12, Year: 2024, Lyrics: "line one\nline two"})
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "tags-go-2+def")
	if n := got["nod_a"]; err != nil || n.Title != "New read" || n.Stale || !n.HasLyrics || len(n.Genres) != 2 ||
		n.Genres[1] != "Jazz" || n.Track != 3 || n.TrackTotal != 12 || n.Year != 2024 {
		t.Fatalf("after the new read: %+v %v, want the new values, not stale, with lyrics", got, err)
	}
	if text, ok, err := s.AudioLyrics(ctx, "acc_a", "nod_a", "tags-go-2+def"); err != nil || !ok || text != "line one\nline two" {
		t.Fatalf("lyrics after the new read: %q %v %v", text, ok, err)
	}
	// Writing values without lyrics removes the earlier lyrics.
	if err := s.Write(ctx, func(tx *Tx) error {
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_a", AudioTags{Title: "New read"})
	}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := s.AudioLyrics(ctx, "acc_a", "nod_a", "tags-go-2+def"); err != nil || ok {
		t.Fatalf("lyrics after a read without them: %v %v, want none", ok, err)
	}
}

// The fallback names no reader version: under a third reader, the second reader's ready values are served stale until the
// third's read is ready, and then the third's win, over a later reader's ready row too. Stale values never announce lyrics,
// even with lyrics stored; the current reader's values do.
func TestAudioTagsFallsBackToAnyOtherTagsReader(t *testing.T) {
	t.Parallel()
	s, _ := searchFixture(t)
	ctx := context.Background()
	now := time.UnixMilli(1_000)
	ready := func(tx *Tx, id, converter string) error {
		if _, err := tx.InsertDerivedPending(ctx, &Derived{ID: id, AccountID: "acc_a", BlobID: "blb_a", Kind: AudioTagsKind,
			Converter: converter, CreatedAt: now}); err != nil {
			return err
		}
		_, err := tx.CompleteDerived(ctx, "acc_a", id, 0, "", now)
		return err
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertBlob(ctx, &Blob{ID: "blb_a", AccountID: "acc_a", Size: 10, SHA256: "00", State: BlobLive,
			CreatedAt: now}); err != nil {
			return err
		}
		n := node("nod_a", "fld_a", "nod_root", "song.mp3", "file")
		n.BlobID = "blb_a"
		if err := tx.InsertNodeNoIndex(ctx, n); err != nil {
			return err
		}
		if err := ready(tx, "drv_second", "tags-go-2+x"); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_a", AudioTags{Title: "Second read", Lyrics: "la la"})
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "tags-go-3+y")
	if n := got["nod_a"]; err != nil || n.Title != "Second read" || !n.Stale || n.HasLyrics || n.BlobID != "blb_a" {
		t.Fatalf("under the third reader: %+v %v, want the second reader's values, stale, with no lyrics announced", got, err)
	}

	if err := s.Write(ctx, func(tx *Tx) error {
		if err := ready(tx, "drv_third", "tags-go-3+y"); err != nil {
			return err
		}
		if err := ready(tx, "drv_fourth", "tags-go-4+z"); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_a", AudioTags{Title: "Third read", Lyrics: "la la"})
	}); err != nil {
		t.Fatal(err)
	}
	got, err = s.AudioTagsFor(ctx, "acc_a", []string{"nod_a"}, "tags-go-3+y")
	if n := got["nod_a"]; err != nil || n.Title != "Third read" || n.Stale || !n.HasLyrics {
		t.Fatalf("after the third read: %+v %v, want its values, not stale, with lyrics", got, err)
	}
}

func TestAudioLyricsCascadeWithBlobAndAccount(t *testing.T) {
	t.Parallel()
	s, _ := searchFixture(t)
	ctx := context.Background()
	now := time.UnixMilli(1000)
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertBlob(ctx, &Blob{ID: "blb_lyric_blob", AccountID: "acc_a", Size: 10, SHA256: "01", State: BlobLive, CreatedAt: now}); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, "acc_a", "blb_lyric_blob", AudioTags{Lyrics: "blob lyrics"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.q.ExecContext(ctx, `DELETE FROM blobs WHERE id=?`, "blb_lyric_blob")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.r.QueryRowContext(ctx, `SELECT count(*) FROM audio_lyrics WHERE blob_id=?`, "blb_lyric_blob").Scan(&count); err != nil || count != 0 {
		t.Fatalf("blob cascade count=%d err=%v", count, err)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		if err := tx.InsertAccount(ctx, &Account{ID: "acc_lyrics", Name: "Lyrics", Status: AccountActive, CreatedAt: now}); err != nil {
			return err
		}
		if err := tx.InsertBlob(ctx, &Blob{ID: "blb_lyric_account", AccountID: "acc_lyrics", Size: 10, SHA256: "02", State: BlobLive, CreatedAt: now}); err != nil {
			return err
		}
		return tx.UpsertAudioTags(ctx, "acc_lyrics", "blb_lyric_account", AudioTags{Lyrics: "account lyrics"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *Tx) error { return tx.DeleteAccount(ctx, "acc_lyrics") }); err != nil {
		t.Fatal(err)
	}
	if err := s.r.QueryRowContext(ctx, `SELECT text FROM audio_lyrics WHERE blob_id=?`, "blb_lyric_account").Scan(new(string)); err != sql.ErrNoRows {
		t.Fatalf("account cascade error=%v", err)
	}
}
