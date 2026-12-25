// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

// lostAnswerServer is a server whose last piece is taken and made, but whose answer is lost, so the resync HEAD finds
// no upload. The listing and the node read answer from queues: a failure first, then the file.
type lostAnswerServer struct {
	mu       sync.Mutex
	listings int
	stats    int
	list     []reply
	stat     []reply
}

func (s *lostAnswerServer) next(q *[]reply, n *int) reply {
	s.mu.Lock()
	defer s.mu.Unlock()
	*n++
	r := (*q)[0]
	if len(*q) > 1 {
		*q = (*q)[1:]
	}
	return r
}

func (s *lostAnswerServer) counts() (listings, stats int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listings, s.stats
}

func (s *lostAnswerServer) start(t *testing.T, upl, nodeID string, fixture map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := func(rep reply) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(rep.status)
			_, _ = io.WriteString(w, rep.body)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/info":
			_, _ = io.WriteString(w, fakeInfo.body)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1/uploads":
			w.Header().Set("Location", "/api/v1/uploads/"+upl)
			w.Header().Set("Upload-Offset", "0")
			w.WriteHeader(http.StatusCreated)
		case r.Method == http.MethodPatch:
			_, _ = io.Copy(io.Discard, r.Body)
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodHead && r.URL.Path == "/api/v1/uploads/"+upl:
			http.NotFound(w, r)
		case r.Method == http.MethodGet && r.URL.Path == folderPath():
			answer(s.next(&s.list, &s.listings))
		case r.Method == http.MethodGet && r.URL.Path == "/api/v1/nodes/"+nodeID:
			rep := s.next(&s.stat, &s.stats)
			answer(rep)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// A 500, not a 503: the client repeats a 503 to a GET itself, which would hide the answer from the check under test.
var unavailable = apiErr(http.StatusInternalServerError, "internal", "try again")

const lostNote = "though its answer to the last piece was lost"

func putLost(t *testing.T, name string, s *lostAnswerServer, data []byte, fixture map[string]any, nodeID string) (int, string, string) {
	t.Helper()
	upl := id.Derive("upl", name)
	srv := s.start(t, upl, nodeID, fixture)
	local := writeLocal(t, "hello.txt", data)
	var out, errOut strings.Builder
	code := Put([]string{local, "--folder", testFolder, "--url", srv.URL}, &out, &errOut)
	return code, out.String(), errOut.String() + "|" + local + "|" + upl
}

func lostFixture(name string, data []byte) (string, map[string]any) {
	nodeID := id.Derive("nod", name)
	return nodeID, resumeMadeFixture(nodeID, "hello.txt", data)
}

// (a) The listing answers 500 twice and then the file: the check goes on and the put succeeds.
func TestPutMadeRetriesTheListing(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	data := []byte("hello")
	nodeID, fx := lostFixture("unasked-a", data)
	s := &lostAnswerServer{list: []reply{unavailable, unavailable, page("", fx)}, stat: []reply{ok(fx)}}
	code, out, rest := putLost(t, "unasked-a", s, data, fx, nodeID)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, rest)
	}
	if !strings.Contains(rest, lostNote) || !strings.Contains(out, nodeID) {
		t.Errorf("stdout %q, stderr %q: want the node and the lost-answer note", out, rest)
	}
	if l, _ := s.counts(); l != 3 {
		t.Errorf("%d listing requests, want 3", l)
	}
}

// (b) The node read answers 500 twice and then the file.
func TestPutMadeRetriesTheNodeRead(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	data := []byte("hello")
	nodeID, fx := lostFixture("unasked-b", data)
	s := &lostAnswerServer{list: []reply{page("", fx)}, stat: []reply{unavailable, unavailable, ok(fx)}}
	code, _, rest := putLost(t, "unasked-b", s, data, fx, nodeID)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, rest)
	}
	if !strings.Contains(rest, lostNote) {
		t.Errorf("stderr %q lacks the lost-answer note", rest)
	}
	if _, n := s.counts(); n < 3 {
		t.Errorf("%d node reads, want at least 3", n)
	}
}

// (c) The listing never answers: the person is told the server could not be asked, and the record is forgotten.
func TestPutMadeSaysWhenTheServerCouldNotBeAsked(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	data := []byte("hello")
	nodeID, fx := lostFixture("unasked-c", data)
	s := &lostAnswerServer{list: []reply{unavailable}, stat: []reply{ok(fx)}}
	code, _, rest := putLost(t, "unasked-c", s, data, fx, nodeID)
	if code != 4 {
		t.Fatalf("exit %d, want 4: %s", code, rest)
	}
	if !strings.Contains(rest, "selfcloud: not_found: ") ||
		!strings.Contains(rest, "the server could not be asked whether its last piece made the file (") ||
		!strings.Contains(rest, "look for hello.txt with selfcloud ls, and send it again only if it is not there") {
		t.Errorf("stderr %q", rest)
	}
	if l, _ := s.counts(); l != maxTries {
		t.Errorf("%d listing requests, want %d", l, maxTries)
	}
	if r := records(t); len(r) != 0 {
		t.Errorf("records left: %v", r)
	}
}

// (d) A plain 404 on the listing keeps today's message after one request.
func TestPutMadeKeepsTodaysMessageForAMissingFile(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	data := []byte("hello")
	nodeID, fx := lostFixture("unasked-d", data)
	s := &lostAnswerServer{list: []reply{page("")}, stat: []reply{ok(fx)}}
	code, _, rest := putLost(t, "unasked-d", s, data, fx, nodeID)
	if code != 4 || !strings.Contains(rest, "is no longer on the server; if its last piece arrived") ||
		strings.Contains(rest, "could not be asked") {
		t.Errorf("exit %d, stderr %q", code, rest)
	}
	if l, _ := s.counts(); l != 1 {
		t.Errorf("%d listing requests, want 1", l)
	}
}

// (e) A file there with other contents keeps today's message after one request each.
func TestPutMadeKeepsTodaysMessageForOtherContents(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	data := []byte("hello")
	nodeID, _ := lostFixture("unasked-e", data)
	other := resumeMadeFixture(nodeID, "hello.txt", []byte("other"))
	s := &lostAnswerServer{list: []reply{page("", other)}, stat: []reply{ok(other)}}
	code, _, rest := putLost(t, "unasked-e", s, data, other, nodeID)
	if code != 4 || !strings.Contains(rest, "is no longer on the server; if its last piece arrived") ||
		strings.Contains(rest, "could not be asked") {
		t.Errorf("exit %d, stderr %q", code, rest)
	}
	if l, n := s.counts(); l != 1 || n != 1 {
		t.Errorf("%d listing and %d node requests, want 1 each", l, n)
	}
}

// (f) The resume path: a 500 on the listing, then the file.
func TestPutResumeMadeRetriesTheListing(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "unasked-f")
	nodeID := id.Derive("nod", "unasked-f")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)
	fx := resumeMadeFixture(nodeID, "made.bin", data)

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), unavailable, page("", fx))
	f.on("GET", "/api/v1/nodes/"+nodeID, ok(fx))
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl)
	if res.code != 0 {
		t.Fatalf("exit %d: %s", res.code, res.stderr)
	}
	if !strings.Contains(res.stderr, lostNote) {
		t.Errorf("stderr %q lacks the lost-answer note", res.stderr)
	}
}
