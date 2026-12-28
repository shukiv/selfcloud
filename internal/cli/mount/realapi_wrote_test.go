// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"context"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/id"
)

// Over HTTP/2 the answerPending flag rests on WroteRequest: it must not fire while the server still has the body to
// read (the flow-control window holds the client back), and must fire once the whole body is written, before the
// answer comes.
func TestRealUploadPieceWroteRequestFiresAfterTheWholeBody(t *testing.T) {
	const size = 8 << 20
	half, rest, answer := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ProtoMajor != 2 {
			t.Errorf("request is HTTP/%d, want 2", r.ProtoMajor)
		}
		if _, err := io.CopyN(io.Discard, r.Body, 1<<20); err != nil {
			t.Errorf("reading the first part: %v", err)
		}
		close(half)
		<-rest
		_, _ = io.Copy(io.Discard, r.Body)
		<-answer
		w.Header().Set("Upload-Offset", strconv.Itoa(size))
		w.WriteHeader(http.StatusNoContent)
	}))
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(caFile, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := client.New(client.Options{BaseURL: srv.URL, CAFile: caFile})
	if err != nil {
		t.Fatal(err)
	}
	var wrote atomic.Bool
	ctx := httptrace.WithClientTrace(context.Background(), &httptrace.ClientTrace{WroteRequest: func(i httptrace.WroteRequestInfo) {
		if i.Err == nil {
			wrote.Store(true)
		}
	}})
	done := make(chan error, 1)
	go func() {
		_, _, _, err := NewAPI(c).UploadPiece(ctx, id.New("upl"), 0, make([]byte, size))
		done <- err
	}()
	select {
	case <-half:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never read the first part")
	}
	time.Sleep(300 * time.Millisecond)
	if wrote.Load() {
		t.Fatal("WroteRequest fired while the server had not read the whole body")
	}
	close(rest)
	deadline := time.Now().Add(10 * time.Second)
	for !wrote.Load() && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !wrote.Load() {
		t.Fatal("WroteRequest did not fire after the whole body was read")
	}
	select {
	case err := <-done:
		t.Fatalf("the piece returned before the answer: %v", err)
	default:
	}
	close(answer)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
