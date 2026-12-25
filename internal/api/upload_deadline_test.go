// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/config"
)

// upl1: an upload piece's read deadline follows progress, so a slow but steady uplink completes.

// patchPiece opens a raw connection and sends the head of a piece PATCH for n bytes with a checksum.
func patchPiece(t *testing.T, srv *httptest.Server, key, upl, data string) net.Conn {
	t.Helper()
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "PATCH /api/v1/uploads/%s HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer %s\r\nTus-Resumable: %s\r\n"+
		"Content-Type: %s\r\nUpload-Offset: 0\r\nUpload-Checksum: sha256 %s\r\nContent-Length: %d\r\n\r\n",
		upl, key, tusVersion, uploadBodyType, b64sum(data), len(data))
	return conn
}

func uploadDeadlineFixture(t *testing.T, size int, bodyTimeout time.Duration) (*httptest.Server, *Server, string, string, string) {
	t.Helper()
	s, key, accID, f := uploadSetup(t, func(c *config.Config) {
		c.Upload.MaxChunkSize = config.ByteSize(size)
		c.Upload.BodyTimeout = config.Duration(bodyTimeout)
	})
	// The upload is longer than one piece, so the piece does not finish it.
	rec := createUpload(t, s, key, int64(2*size), md("folder", f.ID, "name", "slow.bin"))
	upl := uploadID(t, rec)
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, s, key, upl, accID
}

// A body that arrives steadily takes longer than the old fixed deadline (body_timeout, as the piece cap is under
// 1 MiB) but never goes quiet for body_timeout, so it completes and the offset advances.
func TestSlowSteadyPieceCompletes(t *testing.T) {
	const size = 512 << 10
	srv, s, key, upl, _ := uploadDeadlineFixture(t, size, 2*time.Second)
	data := strings.Repeat("x", size)
	conn := patchPiece(t, srv, key, upl, data)
	start := time.Now()
	for off := 0; off < size; off += 64 << 10 {
		if _, err := io.WriteString(conn, data[off:off+64<<10]); err != nil {
			_ = conn.SetReadDeadline(time.Now().Add(time.Second))
			resp, rerr := http.ReadResponse(bufio.NewReader(conn), nil)
			if rerr == nil {
				b, _ := io.ReadAll(resp.Body)
				t.Fatalf("write at %d (%v after the start): %v; the server answered %d %s", off, time.Since(start), err, resp.StatusCode, b)
			}
			t.Fatalf("write at %d (%v after the start): %v", off, time.Since(start), err)
		}
		time.Sleep(500 * time.Millisecond)
	}
	if took := time.Since(start); took < 2500*time.Millisecond {
		t.Fatalf("the body took %v: not slower than the old deadline, the test proves nothing", took)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 204 || resp.Header.Get("Upload-Offset") != strconv.Itoa(size) {
		t.Fatalf("answer = %d offset %q, want 204 and %d", resp.StatusCode, resp.Header.Get("Upload-Offset"), size)
	}
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != strconv.Itoa(size) {
		t.Fatalf("offset after the piece = %s", h.Header().Get("Upload-Offset"))
	}
}

// A body that goes quiet for longer than body_timeout is cut, and a cut piece with a checksum is dropped whole.
func TestStalledPieceIsCutAndDropped(t *testing.T) {
	const size = 512 << 10
	srv, s, key, upl, _ := uploadDeadlineFixture(t, size, 300*time.Millisecond)
	data := strings.Repeat("x", size)
	conn := patchPiece(t, srv, key, upl, data)
	if _, err := io.WriteString(conn, data[:64<<10]); err != nil {
		t.Fatal(err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatalf("the server did not end a stalled body within 5 s: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != 400 {
		t.Fatalf("answer = %d, want 400", resp.StatusCode)
	}
	if h := headUpload(t, s, key, upl); h.Header().Get("Upload-Offset") != "0" {
		t.Fatalf("offset after a dropped piece = %s, want 0", h.Header().Get("Upload-Offset"))
	}
}

// deadlineRecorder runs a progressBody on a fake clock and records the deadlines it sets.
type deadlineRecorder struct {
	now       time.Time
	deadlines []time.Time
}

func newProgressBody(rec *deadlineRecorder, body io.Reader, timeout time.Duration, limit int64) *progressBody {
	b := &progressBody{
		ReadCloser: io.NopCloser(body),
		timeout:    timeout,
		ceiling:    rec.now.Add(timeout + time.Duration(limit/bodySlowestRate)*time.Second),
		now:        func() time.Time { return rec.now },
		set:        func(t time.Time) { rec.deadlines = append(rec.deadlines, t) },
	}
	return b
}

func TestProgressBodyMovesDeadlineEvery64KiB(t *testing.T) {
	rec := &deadlineRecorder{now: time.Unix(1000, 0)}
	b := newProgressBody(rec, bytes.NewReader(make([]byte, 256<<10)), 30*time.Second, 64<<20)
	buf := make([]byte, 16<<10)
	for range 16 {
		rec.now = rec.now.Add(time.Second)
		if _, err := b.Read(buf); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.deadlines) != 4 {
		t.Fatalf("deadline moved %d times for 256 KiB, want 4", len(rec.deadlines))
	}
	if want := rec.now.Add(30 * time.Second); !rec.deadlines[3].Equal(want) {
		t.Fatalf("last deadline = %v, want now+30s = %v", rec.deadlines[3], want)
	}
}

// One byte at a time never reaches 64 KiB, so the deadline never moves: a slow drip cannot hold a slot open.
func TestProgressBodyDripDoesNotMoveDeadline(t *testing.T) {
	rec := &deadlineRecorder{now: time.Unix(1000, 0)}
	b := newProgressBody(rec, bytes.NewReader(make([]byte, 1000)), 30*time.Second, 64<<20)
	one := make([]byte, 1)
	for range 1000 {
		rec.now = rec.now.Add(29 * time.Second)
		if _, err := b.Read(one); err != nil {
			t.Fatal(err)
		}
	}
	if len(rec.deadlines) != 0 {
		t.Fatalf("a one-byte drip moved the deadline %d times", len(rec.deadlines))
	}
}

// The deadline never goes past the ceiling, however steady the body: body_timeout + cap/32 KiB per second.
func TestProgressBodyDeadlineStopsAtTheCeiling(t *testing.T) {
	rec := &deadlineRecorder{now: time.Unix(1000, 0)}
	const limit = 64 << 20
	b := newProgressBody(rec, bytes.NewReader(make([]byte, 128<<10)), 30*time.Second, limit)
	ceiling := rec.now.Add(30*time.Second + 2048*time.Second)
	if want := 2048 * time.Second; ceiling.Sub(rec.now) < want {
		t.Fatalf("ceiling for 64 MiB is %v", ceiling.Sub(rec.now))
	}
	rec.now = ceiling.Add(-5 * time.Second)
	buf := make([]byte, 64<<10)
	if _, err := io.ReadFull(b, buf); err != nil {
		t.Fatal(err)
	}
	if len(rec.deadlines) != 1 || !rec.deadlines[0].Equal(ceiling) {
		t.Fatalf("deadlines = %v, want one at the ceiling %v", rec.deadlines, ceiling)
	}
}
