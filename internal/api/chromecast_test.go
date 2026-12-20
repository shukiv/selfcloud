// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/mail"
)

func TestChromecast(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{})
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	f := newFolder(t, s, key, acc.ID, "Videos")
	video := putNode(t, s, key, f.ID, "/clip.mp4", alphabet)
	vtt := putNode(t, s, key, f.ID, "/clip.vtt", "WEBVTT\n\n00:00.000 --> 00:02.000\nHello\n")
	offered := func() bool {
		rec := call(t, s, "GET", "/api/v1/info", "", nil)
		wantStatus(t, rec, http.StatusOK)
		return slices.Contains(decode[struct {
			Features []string `json:"features"`
		}](t, rec).Features, "chromecast")
	}
	if offered() {
		t.Error("on by default")
	}
	body := `{"cast_duration":0,"disposition":"inline"}`
	wantStatus(t, makeLinkStatus(t, s, key, video.ID, body), http.StatusBadRequest)
	wantStatus(t, patchSettings(t, s, admin, map[string]any{"media.chromecast": true}), http.StatusOK)
	if !offered() {
		t.Error("missing from info")
	}
	for _, bad := range []string{`{"cast_duration":-1,"disposition":"inline"}`, `{"cast_duration":1,"ttl":10,"disposition":"inline"}`, `{"cast_duration":1}`} {
		wantStatus(t, makeLinkStatus(t, s, key, video.ID, bad), http.StatusBadRequest)
	}
	for _, tc := range []struct {
		seconds int64
		want    time.Duration
	}{{0, 2 * time.Hour}, {1200, 2 * time.Hour}, {7200, 3 * time.Hour}, {9223372036854775807, 24 * time.Hour}} {
		before := time.Now().Truncate(time.Second)
		link := makeLink(t, s, key, video.ID, fmt.Sprintf(`{"cast_duration":%d,"disposition":"inline"}`, tc.seconds))
		if link.ExpiresAt.Before(before.Add(tc.want)) || link.ExpiresAt.After(time.Now().Add(tc.want)) {
			t.Errorf("duration %d: expiry %s, want %s after mint", tc.seconds, link.ExpiresAt, tc.want)
		}
	}
	link := makeLink(t, s, key, vtt.ID, body)
	rec := withOrigin(s, http.MethodGet, urlPath(t, link.URL), "https://receiver.example", nil)
	wantStatus(t, rec, http.StatusOK)
	wantAnyOrigin(t, "WebVTT", rec)
}
