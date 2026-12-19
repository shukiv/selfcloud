// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/profile"
)

type drive struct{ conn *conn.Conn }

func (d drive) Home(ctx context.Context) (string, error) {
	if d.conn.Kind != profile.KindDevice {
		return "", nil
	}
	return files.OwnFolderID(ctx, d.conn)
}

func (d drive) Spaces(ctx context.Context) ([]Space, error) {
	entries, err := files.Folders(ctx, d.conn)
	if err != nil {
		return nil, err
	}
	spaces := make([]Space, 0, len(entries))
	for _, e := range entries {
		spaces = append(spaces, Space{ID: e.ID, Name: e.Name, Kind: e.Kind, Role: e.Role})
	}
	return spaces, nil
}

func (d drive) List(ctx context.Context, spaceID, dir string) ([]Item, error) {
	entries, err := files.ReadDir(ctx, d.conn, spaceID, dir)
	if err != nil {
		return nil, err
	}
	items := make([]Item, 0, len(entries))
	for _, e := range entries {
		modified, _ := time.Parse(time.RFC3339Nano, e.Modified)
		items = append(items, Item{Name: e.Name, Dir: e.Kind == "dir", Size: e.Size, Modified: modified})
	}
	return items, nil
}
