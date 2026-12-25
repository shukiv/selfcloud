// SPDX-License-Identifier: AGPL-3.0-or-later

package mountwrite

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/shukiv/selfcloud/internal/cli/mount"
)

type fakeAPI struct {
	mount.API
	err error
}

func (f fakeAPI) CreateDirectory(context.Context, string, string, string) (mount.Node, error) {
	return mount.Node{}, f.err
}

func TestRecordAPIRecordsOnlyFailures(t *testing.T) {
	ok := newRecordAPI(fakeAPI{})
	if _, err := ok.CreateDirectory(context.Background(), "fld_1", "nod_2", "d"); err != nil {
		t.Fatal(err)
	}
	if got := ok.Dump(); got != "no API call failed" {
		t.Fatalf("success recorded: %q", got)
	}
	bad := newRecordAPI(fakeAPI{err: errors.New("server said 503")})
	if _, err := bad.CreateDirectory(context.Background(), "fld_1", "nod_2", "d"); err == nil {
		t.Fatal("error not passed through")
	}
	got := bad.Dump()
	if strings.Count(got, "\n") != 0 || !strings.Contains(got, "CreateDirectory(folder=fld_1 parent=nod_2 name=\"d\")") || !strings.Contains(got, "server said 503") {
		t.Fatalf("record = %q", got)
	}
}

func TestRecordAPIRedactsTokensAndKeepsLast50Concurrently(t *testing.T) {
	r := newRecordAPI(fakeAPI{err: errors.New("GET /x?token=abcdefghijklmnopqrstuvwxyz0123 failed; Bearer ABCDEFGHIJKLMNOPQRSTUVWXYZ")})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_, _ = r.CreateDirectory(context.Background(), "f", "p", "n")
				_ = r.Dump()
			}
		}()
	}
	wg.Wait()
	got := r.Dump()
	if n := strings.Count(got, "\n") + 1; n != recordKeep {
		t.Fatalf("kept %d lines, want %d", n, recordKeep)
	}
	if strings.Contains(got, "abcdefghijklmnopqrstuvwxyz0123") || strings.Contains(got, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") || !strings.Contains(got, "token=abcd…") {
		t.Fatalf("token printed whole or not shortened: %q", strings.SplitN(got, "\n", 2)[0])
	}
}
