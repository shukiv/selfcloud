// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/id"
)

// folderRequired is the refusal a path gets when it has no --folder and the credential is not a
// person's sign-in.
func folderRequired() error {
	return exitcode.Usagef("a path needs --folder, the id of the folder it is in (fld_...)")
}

// ownFolderKey names the listing's answer: the server and the profile or credential it was read
// for. A process uses one credential for one server, so a key never mixes two people's folders.
type ownFolderKey struct {
	server, profile, credFrom string
}

var ownFolders = struct {
	mu sync.Mutex
	by map[ownFolderKey]string
}{by: map[ownFolderKey]string{}}

// resolveFolder checks a --folder value, or finds the person's own personal folder when the value
// is empty and the credential is a device sign-in. An account or admin key keeps the refusal a
// path without --folder has always had. It runs after the connection, since the credential's kind
// is known only then.
func resolveFolder(ctx context.Context, c *conn.Conn, flagValue string) (string, error) {
	if flagValue != "" {
		return folderArg(flagValue)
	}
	if c.Kind != profile.KindDevice {
		return "", folderRequired()
	}
	return ownFolder(ctx, c)
}

// folderView is the part of a folder document that names it and its kind.
type folderView struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	Name string `json:"name"`
}

// ownFolder lists the folders a person's token reaches and picks the one personal item. A person's
// listing can hold only their own personal folder (internal/api's handleMyFolders puts it first),
// so the kind is the whole test. The answer is kept for the process.
func ownFolder(ctx context.Context, c *conn.Conn) (string, error) {
	key := ownFolderKey{server: c.Client.BaseURL(), profile: c.Profile, credFrom: c.CredFrom}
	ownFolders.mu.Lock()
	defer ownFolders.mu.Unlock()
	if fid, ok := ownFolders.by[key]; ok {
		return fid, nil
	}
	items, _, err := listPages(c, request{method: http.MethodGet, path: "/api/v1/folders"}, true)
	if err != nil {
		return "", err
	}
	for _, raw := range items {
		var v folderView
		if err := json.Unmarshal(raw, &v); err != nil {
			return "", errors.New("the server's folder list is not a list of folders")
		}
		if v.Kind == "personal" {
			if !id.Valid("fld", v.ID) {
				return "", errors.New("the server's personal folder has no folder id")
			}
			ownFolders.by[key] = v.ID
			return v.ID, nil
		}
	}
	return "", exitcode.NotFoundf("the server lists no personal folder for this sign-in")
}
