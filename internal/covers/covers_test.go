// SPDX-License-Identifier: AGPL-3.0-or-later

package covers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

func TestKey(t *testing.T) {
	t.Parallel()
	cases := []struct{ artist, album, want string }{
		{"Demo Artist", "Demo Album", "demo artist\x1fdemo album"},
		{"  Demo   Artist ", "DEMO\tAlbum", "demo artist\x1fdemo album"},
		{"Cafe\u0301", "Album", "café\x1falbum"},
		{"", "Demo Album", ""},
		{"Demo Artist", "   ", ""},
	}
	for _, c := range cases {
		if got := Key(c.artist, c.album); got != c.want {
			t.Errorf("Key(%q, %q) = %q, want %q", c.artist, c.album, got, c.want)
		}
	}
}

func testClient(t *testing.T, srv *httptest.Server, every time.Duration) *Client {
	t.Helper()
	return NewClient(Options{MusicBrainzURL: srv.URL, CoverArtURL: srv.URL, UserAgent: "Selfcloud/test",
		AllowHTTP: true, Allow: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, Every: every})
}

func TestFindQueryAndScore(t *testing.T) {
	t.Parallel()
	var gotQuery, gotAgent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("query")
		gotAgent = r.Header.Get("User-Agent")
		fmt.Fprint(w, `{"release-groups":[
			{"id":"11111111-1111-1111-1111-111111111111","score":89},
			{"id":"not-an-mbid","score":99},
			{"id":"22222222-2222-2222-2222-222222222222","score":"90"}]}`)
	}))
	defer srv.Close()
	c := testClient(t, srv, time.Millisecond)
	mbid, err := c.Find(context.Background(), `Demo "Artist"`, `Demo \ Album`)
	if err != nil || mbid != "22222222-2222-2222-2222-222222222222" {
		t.Fatalf("Find = %q %v, want the 90-scored id", mbid, err)
	}
	want := `releasegroup:"Demo \\ Album" AND artist:"Demo \"Artist\""`
	if gotQuery != want {
		t.Errorf("query = %q, want %q", gotQuery, want)
	}
	if gotAgent != "Selfcloud/test" {
		t.Errorf("User-Agent = %q", gotAgent)
	}
}

func TestFindNoMatch(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"release-groups":[{"id":"11111111-1111-1111-1111-111111111111","score":89}]}`)
	}))
	defer srv.Close()
	if _, err := testClient(t, srv, time.Millisecond).Find(context.Background(), "Demo Artist", "Demo Album"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Find with only an 89 = %v, want ErrNotFound", err)
	}
}

func TestFront(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("/release-group/11111111-1111-1111-1111-111111111111/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "IMAGE/JPEG; charset=binary")
		io.WriteString(w, "\xff\xd8jpeg")
	})
	mux.HandleFunc("/release-group/22222222-2222-2222-2222-222222222222/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		io.WriteString(w, "<html>")
	})
	mux.HandleFunc("/release-group/66666666-6666-6666-6666-666666666666/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/webp")
		io.WriteString(w, "webp")
	})
	mux.HandleFunc("/release-group/77777777-7777-7777-7777-777777777777/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/gif")
		io.WriteString(w, "gif")
	})
	mux.HandleFunc("/release-group/33333333-3333-3333-3333-333333333333/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})
	mux.HandleFunc("/release-group/44444444-4444-4444-4444-444444444444/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	mux.HandleFunc("/release-group/55555555-5555-5555-5555-555555555555/front-500", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		io.CopyN(w, zeroReader{}, maxImageBytes+1)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	c := testClient(t, srv, time.Millisecond)
	ctx := context.Background()

	if b, err := c.Front(ctx, "11111111-1111-1111-1111-111111111111"); err != nil || string(b) != "\xff\xd8jpeg" {
		t.Errorf("a good front = %q %v", b, err)
	}
	if _, err := c.Front(ctx, "22222222-2222-2222-2222-222222222222"); !errors.Is(err, ErrUnusable) {
		t.Errorf("text/html front = %v, want ErrUnusable", err)
	}
	for _, id := range []string{"66666666-6666-6666-6666-666666666666", "77777777-7777-7777-7777-777777777777"} {
		if _, err := c.Front(ctx, id); !errors.Is(err, ErrUnusable) {
			t.Errorf("front with unsupported type %s = %v, want ErrUnusable", id, err)
		}
	}
	if _, err := c.Front(ctx, "33333333-3333-3333-3333-333333333333"); !errors.Is(err, ErrNotFound) {
		t.Errorf("404 front = %v, want ErrNotFound", err)
	}
	if _, err := c.Front(ctx, "44444444-4444-4444-4444-444444444444"); err == nil || errors.Is(err, ErrNotFound) ||
		errors.Is(err, ErrUnusable) {
		t.Errorf("503 front = %v, want a plain error", err)
	}
	if _, err := c.Front(ctx, "55555555-5555-5555-5555-555555555555"); !errors.Is(err, ErrUnusable) {
		t.Errorf("over 5 MiB = %v, want ErrUnusable", err)
	}
	if _, err := c.Front(ctx, "not-an-mbid"); !errors.Is(err, ErrNotFound) {
		t.Errorf("bad mbid = %v, want ErrNotFound", err)
	}
}

func TestRedirectToAnotherHostIsRefused(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://other.invalid/ws/2/release-group", http.StatusFound)
	}))
	defer srv.Close()
	if _, err := testClient(t, srv, time.Millisecond).Find(context.Background(), "Demo Artist", "Demo Album"); err == nil {
		t.Fatal("a redirect to another host was followed")
	}
}

func TestDialGuardRefusesLoopback(t *testing.T) {
	t.Parallel()
	var reached atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reached.Store(true)
		fmt.Fprint(w, `{"release-groups":[]}`)
	}))
	defer srv.Close()
	c := NewClient(Options{MusicBrainzURL: srv.URL, CoverArtURL: srv.URL, AllowHTTP: true, Every: time.Millisecond})
	if _, err := c.Find(context.Background(), "Demo Artist", "Demo Album"); err == nil {
		t.Fatal("a request to loopback was made with no allowed network")
	}
	if reached.Load() {
		t.Fatal("the server was reached")
	}
}

func TestLimiterWaitsBetweenRequests(t *testing.T) {
	t.Parallel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"release-groups":[]}`)
	}))
	defer srv.Close()
	c := testClient(t, srv, 200*time.Millisecond)
	ctx := context.Background()
	start := time.Now()
	_, _ = c.Find(ctx, "Demo Artist", "Demo Album")
	_, _ = c.Find(ctx, "Demo Artist", "Demo Album")
	if elapsed := time.Since(start); elapsed < 200*time.Millisecond {
		t.Fatalf("two searches took %v, want at least 200ms", elapsed)
	}
}

// zeroReader yields zero bytes for ever.
type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	return len(p), nil
}
