// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"net/http"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
)

// hostile is a server message with a colour code, a bell, a screen erase and a bidi override around readable words.
const hostile = "disk \x1b[31mfull\x1b[0m \a now\x1b[2J \u202eevil"

// wantNoTerminalBytes fails when s holds a byte a terminal would act on, and wants the readable words kept.
func wantNoTerminalBytes(t *testing.T, s string) {
	t.Helper()
	for _, bad := range []string{"\x1b", "\a", "\u202e"} {
		if strings.Contains(s, bad) {
			t.Errorf("stderr holds %q: %q", bad, s)
		}
	}
	for _, word := range []string{"disk", "full", "now", "evil"} {
		if !strings.Contains(s, word) {
			t.Errorf("stderr lost the word %q: %q", word, s)
		}
	}
}

// TestPutReadBackNoteIsClean: the note a put prints when the file was made but could not be read back carries the
// server's message, so it is cleaned.
func TestPutReadBackNoteIsClean(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	upl := id.Derive("upl", "servertext-readback")
	nodeID := id.Derive("nod", "servertext-readback")
	data := []byte("hello, a resumed upload")
	local := writeLocal(t, "made.bin", data)
	fixture := resumeMadeFixture(nodeID, "made.bin", data)

	f := newFake(t)
	f.on("GET", "/api/v1/info", fakeInfo)
	f.on("HEAD", "/api/v1/uploads/"+upl, apiErr(http.StatusNotFound, "not_found", "the upload is not on the server"))
	f.on("GET", folderPath(), page("", fixture))
	f.on("GET", "/api/v1/nodes/"+nodeID, reply{status: http.StatusOK, body: jsonOf(fixture)},
		apiErr(http.StatusForbidden, "forbidden", hostile))
	resumeMadeRecord(t, upl, f.srv.URL, local, "made.bin", "fail")

	res := f.run(Put, "--resume", upl)
	if !strings.Contains(res.stderr, "could not be read back") {
		t.Fatalf("no read-back note (exit %d): %q", res.code, res.stderr)
	}
	wantNoTerminalBytes(t, res.stderr)
}

// TestChangesGoneMessageIsClean: the 410 message is the server's text, so it is cleaned in plain and JSON mode.
func TestChangesGoneMessageIsClean(t *testing.T) {
	for _, mode := range []string{"plain", "json"} {
		t.Run(mode, func(t *testing.T) {
			isolate(t, testAccountKey)
			f := newFake(t)
			f.on("GET", "/api/v1/changes/start", reply{status: http.StatusOK, body: `{"cursor":"c1_start"}`})
			f.on("GET", "/api/v1/changes", apiErr(http.StatusGone, "gone", hostile))
			args := []string{"--space", testFolder}
			if mode == "json" {
				args = append(args, "--json")
			}
			res := f.run(Changes, args...)
			wantCode(t, res, 1)
			wantNoTerminalBytes(t, res.stderr)
		})
	}
}
