// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/conn"
	"github.com/shukiv/selfcloud/internal/cli/exitcode"
	"github.com/shukiv/selfcloud/internal/cli/output"
	"github.com/shukiv/selfcloud/internal/id"
)

// TestPutLostAnswerKeepsTheLookupFailureAsCause: the last piece is applied but its answer never arrives, and the
// lookup of the made file finds no file. The person reads today's message, byte for byte; the lookup's error is on the
// error's Cause for logs and tests, and no output prints it.
func TestPutLostAnswerKeepsTheLookupFailureAsCause(t *testing.T) {
	isolate(t, testAccountKey)
	noWait(t)
	data := []byte("hello")
	nodeID, fx := lostFixture("cause", data)
	s := &lostAnswerServer{list: []reply{page("")}, stat: []reply{ok(fx)}}
	upl := id.Derive("upl", "cause")
	srv := s.start(t, upl, nodeID, fx)
	local := writeLocal(t, "hello.txt", data)
	c, err := Dial(conn.Global{URL: srv.URL, Timeout: time.Minute, ConnectTimeout: time.Second,
		HeaderTimeout: 5 * time.Second}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(local)
	if err != nil {
		t.Fatal(err)
	}
	rec := uploadRecord{Local: local, Size: fi.Size(), LocalModified: fi.ModTime(), Name: "hello.txt",
		OnConflict: "fail", Folder: testFolder}
	_, err = sendFile(context.Background(), c, sendRequest{rec: rec, piece: 1 << 20, jobs: 1, stall: time.Minute, stderr: io.Discard}, nil)

	wantMsg := fmt.Sprintf("the upload %s of %s is no longer on the server; if its last piece arrived, the file was "+
		"made, so look for hello.txt with selfcloud ls; otherwise send it again", upl, local)
	var ee *exitcode.Error
	if !errors.As(err, &ee) {
		t.Fatalf("error %v is not an exitcode.Error", err)
	}
	if ee.Message != wantMsg {
		t.Errorf("message:\n%q\nwant:\n%q", ee.Message, wantMsg)
	}
	if ee.Exit != exitcode.NotFound || ee.Name != "not_found" {
		t.Errorf("exit %d name %q, want %d not_found", ee.Exit, ee.Name, exitcode.NotFound)
	}
	if ee.Cause == nil || ee.Cause.Error() != "the path names nothing in the folder" {
		t.Errorf("cause %v, want the lookup's error", ee.Cause)
	}
	if errors.Unwrap(err) != nil {
		t.Errorf("the error unwraps to %v; the cause must stay out of errors.Is and errors.As", errors.Unwrap(err))
	}

	// output.Fail writes what it wrote before the cause existed: the same error without one.
	plain := &exitcode.Error{Exit: ee.Exit, Name: ee.Name, Message: ee.Message}
	for _, asJSON := range []bool{false, true} {
		var got, base bytes.Buffer
		gc, bc := output.Fail(&got, asJSON, err), output.Fail(&base, asJSON, plain)
		if gc != bc || got.String() != base.String() {
			t.Errorf("json=%v: output.Fail wrote %d %q, want %d %q", asJSON, gc, got.String(), bc, base.String())
		}
		if bytes.Contains(got.Bytes(), []byte("path names nothing")) {
			t.Errorf("json=%v: the cause reached the output: %q", asJSON, got.String())
		}
	}
}
