// SPDX-License-Identifier: AGPL-3.0-or-later

package store

import (
	"context"
	"strings"
)

// MusicRow holds only the fields needed to group a song. Details are read for
// the selected group alone. ReadBlob is set only when a new read is due.
type MusicRow struct {
	ID, Artist, Album, Genres, ReadBlob string
	Year                                int
	Picture, Pending                    bool
}

// MusicRowsIn reads one batch in candidate order. As in AudioTagsFor, an older
// reader's ready values remain visible while the current read is outstanding.
// A permanent refusal with no tags belongs to Unknown artist and is finished.
func MusicRowsIn(ctx context.Context, q Querier, account string, ids []string, converter, thumbKind, thumbConverter string) ([]MusicRow, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(ids)+8)
	marks := make([]string, len(ids))
	for i, id := range ids {
		marks[i] = "(?)"
		args = append(args, id)
	}
	args = append(args, nowMillis(), account, AudioTagsKind, converter, AudioTagsKind, tagsReaders+"%", thumbKind, thumbConverter)
	rows, err := q.QueryContext(ctx, `WITH batch(id) AS (VALUES `+strings.Join(marks, ",")+`)
		SELECT n.id, COALESCE(NULLIF(t.album_artist,''),t.artist,''), COALESCE(t.album,''), COALESCE(t.genres,''), COALESCE(t.year,0),
			COALESCE(t.has_picture,0) OR pic.id IS NOT NULL,
			t.blob_id IS NULL AND (d.id IS NULL OR d.state='pending' OR d.retry_at IS NOT NULL),
			CASE WHEN d.id IS NULL OR d.retry_at <= ? THEN COALESCE(n.blob_id,'') ELSE '' END
		FROM batch CROSS JOIN nodes n ON n.id=batch.id AND n.account_id=?
		LEFT JOIN derived d ON d.blob_id=n.blob_id AND d.account_id=n.account_id AND d.kind=? AND d.converter=?
		LEFT JOIN audio_tags t ON t.blob_id=n.blob_id AND t.account_id=n.account_id
			AND (d.state='ready' OR EXISTS (SELECT 1 FROM derived old WHERE old.blob_id=n.blob_id AND old.account_id=n.account_id
				AND old.kind=? AND old.converter LIKE ? AND old.state='ready'))
		LEFT JOIN derived pic ON pic.blob_id=n.blob_id AND pic.account_id=n.account_id AND pic.kind=? AND pic.converter=? AND pic.state='ready'`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]MusicRow, 0, len(ids))
	for rows.Next() {
		var r MusicRow
		if err := rows.Scan(&r.ID, &r.Artist, &r.Album, &r.Genres, &r.Year, &r.Picture, &r.Pending, &r.ReadBlob); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
