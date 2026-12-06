// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/conn"
)

// whoamiURL is where the server names the caller.
const whoamiURL = "/api/v1/whoami"

// WhoamiInfo is the server's answer to GET /api/v1/whoami.
type WhoamiInfo struct {
	Kind    string      `json:"kind"`
	Account *WhoamiName `json:"account"`
	User    *WhoamiUser `json:"user"`
	Key     *WhoamiName `json:"key"`
	Scoped  bool        `json:"scoped"`
}

// WhoamiName is an account or a key as whoami names it.
type WhoamiName struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// WhoamiUser is the effective user as whoami names it.
type WhoamiUser struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

// DisplayName is the name the caller is known by: the user's name, or the key's name for a key.
func (w *WhoamiInfo) DisplayName() string {
	if w == nil {
		return ""
	}
	if w.User != nil {
		return w.User.Name
	}
	if w.Key != nil {
		return w.Key.Name
	}
	return ""
}

// Whoami reads GET /api/v1/whoami. notFound reports a server that does not answer it, so the caller can keep its older
// output; any other failure is returned.
func Whoami(ctx context.Context, c *conn.Conn) (info *WhoamiInfo, notFound bool, err error) {
	resp, err := c.Client.Do(ctx, client.Request{Method: http.MethodGet, Path: whoamiURL, Accept: "application/json"})
	if err != nil {
		if apiStatus(err) == http.StatusNotFound {
			return nil, true, nil
		}
		return nil, false, err
	}
	var out WhoamiInfo
	if err := json.Unmarshal(resp.Body, &out); err != nil {
		return nil, false, errors.New("the server's whoami answer is not a whoami")
	}
	return &out, false, nil
}
