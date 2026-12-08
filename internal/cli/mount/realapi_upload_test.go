// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

func TestRealUploadMetadataAndCommitBody(t *testing.T) {
	folder := id.New("fld")
	parent := id.New("nod")
	upload := id.New("upl")
	node := id.New("nod")
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v1/uploads":
			if r.Header.Get("Upload-Length") != "5" {
				t.Errorf("Upload-Length %q", r.Header.Get("Upload-Length"))
			}
			got := map[string]string{}
			for _, field := range strings.Split(r.Header.Get("Upload-Metadata"), ",") {
				parts := strings.SplitN(strings.TrimSpace(field), " ", 2)
				if len(parts) == 2 {
					b, e := base64.StdEncoding.DecodeString(parts[1])
					if e == nil {
						got[parts[0]] = string(b)
					}
				}
			}
			if got["folder"] != folder || got["parent"] != parent || got["name"] != "a.txt" || got["on_conflict"] != "replace" || got["if_match"] != `"v1"` {
				t.Errorf("metadata %#v", got)
			}
			w.Header().Set("Location", "/api/v1/uploads/"+upload)
			w.WriteHeader(http.StatusCreated)
		case "POST /api/v1/uploads/" + upload + "/commit":
			b, _ := io.ReadAll(r.Body)
			var body map[string]any
			_ = json.Unmarshal(b, &body)
			if len(body) == 0 {
				t.Errorf("commit body %s", b)
			}
			if v, ok := body["if_match"]; !ok || v != "" {
				t.Errorf("empty if_match not sent: %#v", body)
			}
			w.Header().Set("Selfcloud-Node-ID", node)
			w.WriteHeader(http.StatusCreated)
		default:
			http.NotFound(w, r)
		}
	})
	target := UploadTarget{Folder: folder, Parent: parent, Name: "a.txt", OnConflict: "replace", IfMatch: `"v1"`}
	upl, err := api.CreateUpload(context.Background(), target, 5)
	if err != nil || upl != upload {
		t.Fatalf("CreateUpload %q %v", upl, err)
	}
	empty := ""
	got, err := api.CommitUpload(context.Background(), upload, "copy.txt", "rename", &empty)
	if err != nil || got != node {
		t.Fatalf("CommitUpload %q %v", got, err)
	}
}

func TestRealUploadPieceChecksumAndOffset(t *testing.T) {
	upl := id.New("upl")
	payload := []byte("piece")
	api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPatch {
			t.Fatalf("method %s", r.Method)
		}
		b, _ := io.ReadAll(r.Body)
		if string(b) != string(payload) {
			t.Errorf("piece %q", b)
		}
		if r.Header.Get("Upload-Offset") != "0" || !strings.HasPrefix(r.Header.Get("Upload-Checksum"), "sha256 ") {
			t.Errorf("headers %#v", r.Header)
		}
		w.Header().Set("Upload-Offset", strconv.Itoa(len(payload)))
		w.WriteHeader(http.StatusNoContent)
	})
	next, _, err := api.UploadPiece(context.Background(), upl, 0, strings.NewReader(string(payload)), int64(len(payload)))
	if err != nil || next != int64(len(payload)) {
		t.Fatalf("UploadPiece %d %v", next, err)
	}
}

func TestRealUploadErrorMapping(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{{412, "precondition_failed", ErrPrecondition}, {409, "name_taken", ErrConflict}, {507, "quota_exceeded", ErrQuota}, {507, "storage_full", ErrQuota}, {403, "forbidden", ErrForbidden}, {404, "not_found", ErrGone}, {429, "rate_limited", ErrTransient}, {503, "unavailable", ErrTransient}} {
		t.Run(strconv.Itoa(tc.status)+"_"+tc.code, func(t *testing.T) {
			upl := id.New("upl")
			api := realAPIOver(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, `{"error":{"code":"`+tc.code+`","message":"refused"}}`)
			})
			_, err := api.CommitUpload(context.Background(), upl, "", "", nil)
			if !errors.Is(err, tc.want) {
				t.Fatalf("error %v does not match %v", err, tc.want)
			}
		})
	}
}
