// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// AudioTags are the values read from an audio file (migrations 0041, 0071 and 0072). DurationMS is 0 when it is not known, as
// are a number, a total and the year. Lyrics are written by UpsertAudioTags and read by AudioLyrics only: AudioTagsFor
// sets HasLyrics instead, so a listing never carries them.
type AudioTags struct {
	Title                                    string
	Artist                                   string
	Album                                    string
	DurationMS                               int64
	AlbumArtist                              string
	Genres                                   []string
	Track, TrackTotal, Disc, DiscTotal, Year int
	Lyrics                                   string
	// Set by AudioTagsFor. Stale marks the previous reader's values, served while the current read is queued; BlobID is
	// the node's blob, for the caller that queues that read. HasLyrics is false for stale values.
	HasPicture bool
	HasLyrics  bool
	Stale      bool
	BlobID     string
}

// UpsertAudioTags stores the values of a blob, replacing any earlier read of it, and its lyrics in the same transaction
// (none removes earlier ones). The blob must be the account's: the statements select it by account, so a blob of another
// account stores nothing and reports no error, and the caller reads the derived row, which says the same.
func (tx *Tx) UpsertAudioTags(ctx context.Context, accountID, blobID string, t AudioTags) error {
	_, err := tx.q.ExecContext(ctx, `INSERT INTO audio_tags (blob_id, account_id, title, artist, album, duration_ms,
		album_artist, genres, track_no, track_total, disc_no, disc_total, year, has_picture)
		SELECT b.id, b.account_id, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? FROM blobs b WHERE b.id = ? AND b.account_id = ?
		ON CONFLICT (blob_id) DO UPDATE SET title = excluded.title, artist = excluded.artist,
		album = excluded.album, duration_ms = excluded.duration_ms, album_artist = excluded.album_artist,
		genres = excluded.genres, track_no = excluded.track_no, track_total = excluded.track_total,
		disc_no = excluded.disc_no, disc_total = excluded.disc_total, year = excluded.year, has_picture = excluded.has_picture`,
		t.Title, t.Artist, t.Album, t.DurationMS, t.AlbumArtist, strings.Join(t.Genres, "\x1f"), t.Track, t.TrackTotal,
		t.Disc, t.DiscTotal, t.Year, t.HasPicture, blobID, accountID)
	if err != nil {
		return err
	}
	if t.Lyrics == "" {
		_, err = tx.q.ExecContext(ctx, `DELETE FROM audio_lyrics WHERE blob_id = ? AND account_id = ?`, blobID, accountID)
		return err
	}
	_, err = tx.q.ExecContext(ctx, `INSERT INTO audio_lyrics (blob_id, account_id, text)
		SELECT b.id, b.account_id, ? FROM blobs b WHERE b.id = ? AND b.account_id = ?
		ON CONFLICT (blob_id) DO UPDATE SET text = excluded.text`, t.Lyrics, blobID, accountID)
	return err
}

// AudioTagsKind is the kind of the derived row that reads an audio file's tags.
const AudioTagsKind = "audio_tags"

// tagsReaders is the converter prefix every tags reader shares (derived.TagsVersion is "tags-go-<n>", and the converter
// adds the limits to it). A ready row of any other tags reader than the current one is served, marked stale, while a file
// waits to be read again, so the tags of existing files do not vanish when the reader or its limits change.
const tagsReaders = "tags-go-"

// AudioTagsFor returns the tags of the nodes among nodeIDs whose blob has a ready read, keyed by node ID. The nodes are of
// accountID only. A read under converter wins; without one, a ready read of another tags reader is returned with Stale
// set, so the caller can queue the new read. A node with neither, or not an audio file, is absent; a converter that is
// not a tags reader's has no fallback. It is one query per listing page or batch: the IDs are bound, not joined into the
// text.
func (s *Store) AudioTagsFor(ctx context.Context, accountID string, nodeIDs []string, converter string) (map[string]AudioTags, error) {
	return AudioTagsForIn(ctx, s.r, accountID, nodeIDs, converter)
}

// AudioTagsForIn reads tags in the same snapshot as a listing's reach checks.
func AudioTagsForIn(ctx context.Context, q Querier, accountID string, nodeIDs []string, converter string) (map[string]AudioTags, error) {
	out := map[string]AudioTags{}
	if len(nodeIDs) == 0 {
		return out, nil
	}
	previous := ""
	if strings.HasPrefix(converter, tagsReaders) {
		previous = tagsReaders + "%"
	}
	args := []any{converter, AudioTagsKind, converter, previous, DerivedReady, accountID}
	marks := make([]string, len(nodeIDs))
	for i, id := range nodeIDs {
		marks[i] = "?"
		args = append(args, id)
	}
	rows, err := q.QueryContext(ctx, `SELECT n.id, n.blob_id, t.title, t.artist, t.album, t.duration_ms, t.album_artist,
		t.genres, t.track_no, t.track_total, t.disc_no, t.disc_total, t.year, t.has_picture, l.blob_id IS NOT NULL, d.converter = ?
		FROM nodes n
		JOIN audio_tags t ON t.blob_id = n.blob_id AND t.account_id = n.account_id
		LEFT JOIN audio_lyrics l ON l.blob_id = t.blob_id AND l.account_id = t.account_id
		JOIN derived d ON d.blob_id = n.blob_id AND d.account_id = n.account_id
		WHERE d.kind = ? AND (d.converter = ? OR d.converter LIKE ?) AND d.state = ?
		AND n.account_id = ? AND n.id IN (`+strings.Join(marks, ",")+`)`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, genres string
		var t AudioTags
		var current bool
		if err := rows.Scan(&id, &t.BlobID, &t.Title, &t.Artist, &t.Album, &t.DurationMS, &t.AlbumArtist, &genres,
			&t.Track, &t.TrackTotal, &t.Disc, &t.DiscTotal, &t.Year, &t.HasPicture, &t.HasLyrics, &current); err != nil {
			return nil, err
		}
		if old, seen := out[id]; seen && !old.Stale {
			continue // the current reader's values win over the previous reader's
		}
		if genres != "" {
			t.Genres = strings.Split(genres, "\x1f")
		}
		t.Stale = !current
		t.HasLyrics = t.HasLyrics && current
		out[id] = t
	}
	return out, rows.Err()
}

// AudioLyrics returns the lyrics of node nodeID of accountID as the read under converter found them. ok is false when the
// node has no ready read under converter or the read found no lyrics. Lyrics are served only from a ready read of the
// current reader: a stale row (another tags reader's, see AudioTagsFor) may have lyrics stored, and they are not served.
func (s *Store) AudioLyrics(ctx context.Context, accountID, nodeID, converter string) (text string, ok bool, err error) {
	err = s.r.QueryRowContext(ctx, `SELECT l.text FROM nodes n
		JOIN derived d ON d.blob_id = n.blob_id AND d.account_id = n.account_id
		JOIN audio_lyrics l ON l.blob_id = n.blob_id AND l.account_id = n.account_id
		WHERE d.kind = ? AND d.converter = ? AND d.state = ? AND n.account_id = ? AND n.id = ?`,
		AudioTagsKind, converter, DerivedReady, accountID, nodeID).Scan(&text)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return text, err == nil, err
}
