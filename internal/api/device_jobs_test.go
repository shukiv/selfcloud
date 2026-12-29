// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// A job a terminal starts runs for a device token (audience cli, Token.Device set). The jobs are judged at each turn
// and in their final write by the device's row and the key its approving session started from (decision 125), so they
// run while the device is live and stop when it is revoked or expires, or when that key has expired.

// devJobFixture is an account with a document, a user who holds a device, and a second user and a second account the
// device must never be taken for.
type devJobFixture struct {
	*officeFixture
	sess  testSession // the session that approved the device
	user  string      // the user the device belongs to
	keyID string      // the key the approving session started from, or ""
	tok   string      // the device token
	devID string
}

// newDevJobFixture makes the fixture and signs a terminal in. With keyStarted the approving session is a key's sign-in
// link session, so the device depends on that key.
func newDevJobFixture(t *testing.T, keyStarted bool) *devJobFixture {
	t.Helper()
	fx := &devJobFixture{officeFixture: newOfficeFixture(t)}
	fx.useConverter(t)
	fx.s.copySyncNodes = 0 // the copy of one document is a job
	fx.sess, fx.user = fx.annSess, fx.ann.ID
	if keyStarted {
		var key string
		fx.keyID, key = newKey(t, fx.s, fx.admin, fx.acc.ID)
		fx.user = newMemberUser(t, fx.s, fx.key, fx.acc.ID, "keyed@example.com")
		fx.sess = linkSession(t, fx.s, key, fx.acc.ID, fx.user, nil)
	}
	wantStatus(t, call(t, fx.s, "PUT", "/api/v1/accounts/"+fx.acc.ID+"/folders/"+fx.fld.ID+"/grants/"+fx.user, fx.key,
		map[string]any{"level": "write"}), 200)
	_, fx.tok = approvedToken(t, fx.s, fx.sess)
	fx.devID = deviceIDOf(t, fx.officeFixture, fx.sess)
	return fx
}

// devJob is one job type a device can start: how it is queued, run, judged ready and judged refused.
type devJob struct {
	name  string
	queue func(t *testing.T, fx *devJobFixture) string
	run   func(t *testing.T, fx *devJobFixture)
	ready func(t *testing.T, fx *devJobFixture, h string)
	// refused waits until the job is refused for its caller: a failed job, or for a conversion a dropped row.
	refused func(t *testing.T, fx *devJobFixture, h string)
}

func storedJob(t *testing.T, fx *devJobFixture, id string) *store.Job {
	t.Helper()
	j, err := fx.s.store.Job(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func runQueue(t *testing.T, fx *devJobFixture) {
	t.Helper()
	if err := fx.s.jobs.RunPending(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func jobSucceeded(t *testing.T, fx *devJobFixture, id string) {
	t.Helper()
	if j := storedJob(t, fx, id); j.Status != store.JobSucceeded {
		t.Fatalf("job %s = %s %q, want succeeded", id, j.Status, j.Error)
	}
}

func jobRefused(t *testing.T, fx *devJobFixture, id string) {
	t.Helper()
	if j := storedJob(t, fx, id); j.Status != store.JobFailed || !strings.Contains(j.Error, "no longer has access") {
		t.Fatalf("job %s = %s %q, want failed with \"no longer has access\"", id, j.Status, j.Error)
	}
}

// waitDone polls cond until it holds, or fails the test.
func waitDone(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

var devJobs = []devJob{
	{
		name: "zip",
		queue: func(t *testing.T, fx *devJobFixture) string {
			rec := call(t, fx.s, "POST", "/api/v1/zips", fx.tok, map[string]any{"nodes": []string{fx.doc.ID}})
			wantStatus(t, rec, 202)
			return decode[jobJSON](t, rec).ID
		},
		run: runQueue,
		ready: func(t *testing.T, fx *devJobFixture, h string) {
			jobSucceeded(t, fx, h)
			wantStatus(t, call(t, fx.s, "GET", "/api/v1/zips/"+storedJob(t, fx, h).Target, fx.tok, nil), 200)
		},
		refused: func(t *testing.T, fx *devJobFixture, h string) { jobRefused(t, fx, h) },
	},
	{
		name: "chunked copy",
		queue: func(t *testing.T, fx *devJobFixture) string {
			rec := call(t, fx.s, "POST", "/api/v1/nodes/"+fx.doc.ID+"/copy", fx.tok,
				map[string]any{"name": "copy.docx"})
			wantStatus(t, rec, 202)
			return decode[jobJSON](t, rec).ID
		},
		run: runQueue,
		ready: func(t *testing.T, fx *devJobFixture, h string) {
			jobSucceeded(t, fx, h)
			wantStatus(t, call(t, fx.s, "GET", "/api/v1/nodes/"+storedJob(t, fx, h).Target, fx.tok, nil), 200)
		},
		refused: func(t *testing.T, fx *devJobFixture, h string) {
			jobRefused(t, fx, h)
			target := storedJob(t, fx, h).Target
			wantError(t, call(t, fx.s, "GET", "/api/v1/nodes/"+target, fx.key, nil), 404, apierr.NotFound)
		},
	},
	{
		name: "conversion",
		queue: func(t *testing.T, fx *devJobFixture) string {
			rec := call(t, fx.s, "POST", "/api/v1/nodes/"+fx.doc.ID+"/exports", fx.tok, map[string]any{"format": "odt"})
			wantStatus(t, rec, 202)
			return decode[map[string]string](t, rec)["id"]
		},
		run: func(t *testing.T, fx *devJobFixture) { runConversions(t, fx.s) },
		ready: func(t *testing.T, fx *devJobFixture, h string) {
			waitDone(t, "the export is ready", func() bool {
				rec := call(t, fx.s, "GET", "/api/v1/nodes/"+fx.doc.ID+"/exports/"+h, fx.tok, nil)
				if rec.Code != http.StatusOK && rec.Code != http.StatusAccepted {
					t.Fatalf("export answered %d while waiting: %s", rec.Code, rec.Body.String())
				}
				return rec.Code == http.StatusOK
			})
		},
		refused: func(t *testing.T, fx *devJobFixture, _ string) {
			waitDone(t, "the refused conversion's row is dropped", func() bool {
				return rowFor(t, fx.officeFixture, fx.doc, exportKindPrefix+"odt") == nil
			})
		},
	},
}

// A device's job reaches its end while the device is live, for every job a device can start.
func TestDeviceJobsReachReady(t *testing.T) {
	t.Parallel()
	for _, j := range devJobs {
		t.Run(j.name, func(t *testing.T) {
			t.Parallel()
			fx := newDevJobFixture(t, false)
			h := j.queue(t, fx)
			j.run(t, fx)
			j.ready(t, fx, h)
		})
	}
}

// A device's job is refused at its next turn when the device was revoked, when the key its approving session started
// from has expired, and when the device row no longer belongs to the user or the account the job names.
func TestDeviceJobsRefusedAtTheirNextTurn(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name       string
		keyStarted bool
		apply      func(t *testing.T, fx *devJobFixture)
	}{
		{"device revoked", false, func(t *testing.T, fx *devJobFixture) {
			wantStatus(t, callSession(t, fx.s, fx.sess, "DELETE", "/api/v1/auth/cli/devices/"+fx.devID, nil), 204)
		}},
		{"key of the approving session expired", true, func(t *testing.T, fx *devJobFixture) {
			krwExpire(t, fx.s, fx.keyID)
		}},
		{"device of another user", false, func(t *testing.T, fx *devJobFixture) {
			krwExec(t, fx.s, "UPDATE cli_devices SET user_id = ? WHERE id = ?", fx.bob.ID, fx.devID)
		}},
		{"device of another account", false, func(t *testing.T, fx *devJobFixture) {
			other, _ := newAccount(t, fx.s, fx.admin, "Other")
			krwExec(t, fx.s, "UPDATE cli_devices SET account_id = ? WHERE id = ?", other.ID, fx.devID)
		}},
	}
	for _, j := range devJobs {
		for _, c := range cases {
			t.Run(j.name+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				fx := newDevJobFixture(t, c.keyStarted)
				h := j.queue(t, fx)
				c.apply(t, fx)
				j.run(t, fx)
				j.refused(t, fx, h)
			})
		}
	}
}

func devAsUser(p *auth.Principal, user string) *auth.Principal {
	c := *p
	c.ID, c.UserID = user, user
	return &c
}

func wantGone(t *testing.T, name string, err error) {
	t.Helper()
	if e := apierr.From(err); err == nil || e.Code != apierr.Forbidden || e.Message != "gone" {
		t.Errorf("%s: err = %v, want a Forbidden refusal \"gone\"", name, err)
	}
}

// callerActive judges a device by its row and by the key its session started from, in the store form and in the
// in-write form, and refuses with the text the caller passed in.
func TestCallerActiveJudgesADeviceByItsRowAndItsKey(t *testing.T) {
	t.Parallel()
	fx := newDevJobFixture(t, true)
	p := &auth.Principal{Kind: auth.KindUser, ID: fx.user, AccountID: fx.acc.ID, UserID: fx.user,
		Role: store.RoleMember,
		Token: &auth.TokenScope{All: true, Write: true, Audience: auth.CLIAudience, Device: fx.devID,
			IssuedAt: time.Now().Add(-time.Minute), ExpiresAt: time.Now().Add(time.Hour)}}
	ctx := context.Background()
	inWrite := func(p *auth.Principal, acc string) error {
		return fx.s.store.Write(ctx, func(tx *store.Tx) error { return callerActive(ctx, tx, p, acc, "gone") })
	}
	if err := callerActive(ctx, fx.s.store, p, fx.acc.ID, "gone"); err != nil {
		t.Fatalf("live device refused: %v", err)
	}
	if err := inWrite(p, fx.acc.ID); err != nil {
		t.Fatalf("live device refused in a write: %v", err)
	}
	unknown := *p
	scope := *p.Token
	scope.Device = "dev_" + strings.Repeat("a", 26)
	unknown.Token = &scope
	otherAcc := "acc_" + strings.Repeat("b", 26)
	wantGone(t, "unknown device", callerActive(ctx, fx.s.store, &unknown, fx.acc.ID, "gone"))
	wantGone(t, "unknown device, write", inWrite(&unknown, fx.acc.ID))
	wantGone(t, "other account", callerActive(ctx, fx.s.store, p, otherAcc, "gone"))
	wantGone(t, "other account, write", inWrite(p, otherAcc))
	wantGone(t, "other user", callerActive(ctx, fx.s.store, devAsUser(p, fx.bob.ID), fx.acc.ID, "gone"))
	wantGone(t, "other user, write", inWrite(devAsUser(p, fx.bob.ID), fx.acc.ID))
	krwExpire(t, fx.s, fx.keyID)
	wantGone(t, "expired key", callerActive(ctx, fx.s.store, p, fx.acc.ID, "gone"))
	wantGone(t, "expired key, write", inWrite(p, fx.acc.ID))
}

// stubReader answers the reads of a delegationReader with fixed results, to prove what a failed read becomes.
type stubReader struct {
	device *store.Delegation
	devErr error
	keyErr error
}

func (f stubReader) Delegation(context.Context, string, string, string) (*store.Delegation, error) {
	return nil, errors.New("a device is never judged by its delegation")
}

func (f stubReader) DeviceAccess(context.Context, string, string, string) (*store.Delegation, error) {
	return f.device, f.devErr
}

func (f stubReader) AccountAPIKeyByID(context.Context, string, string) (*store.APIKey, error) {
	return nil, f.keyErr
}

// A failed read of the device or of its key is an error, never a refusal; a missing device or key is a refusal.
func TestCallerActiveDeviceReadErrorIsAnError(t *testing.T) {
	t.Parallel()
	now := time.Now()
	p := &auth.Principal{Kind: auth.KindUser, ID: "usr_x", AccountID: "acc_x", UserID: "usr_x",
		Token: &auth.TokenScope{All: true, Audience: auth.CLIAudience, Device: "dev_x",
			IssuedAt: now.Add(-time.Minute)}}
	live := &store.Delegation{AccountStatus: store.AccountActive, UserFound: true, UserStatus: store.UserActive,
		DeviceFound: true, DeviceExpiresAt: now.Add(time.Hour), DeviceKeyID: "key_x"}
	boom := errors.New("disk gone")
	ctx := context.Background()
	for name, r := range map[string]stubReader{
		"device read fails": {devErr: boom},
		"key read fails":    {device: live, keyErr: boom},
	} {
		if err := callerActive(ctx, r, p, "acc_x", "gone"); !errors.Is(err, boom) {
			t.Errorf("%s: err = %v, want the read error itself", name, err)
		}
	}
	wantGone(t, "device missing", callerActive(ctx, stubReader{devErr: store.ErrNotFound}, p, "acc_x", "gone"))
	noKey := stubReader{device: live, keyErr: store.ErrNotFound}
	wantGone(t, "key missing", callerActive(ctx, noKey, p, "acc_x", "gone"))
}
