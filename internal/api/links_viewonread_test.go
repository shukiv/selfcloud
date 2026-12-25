// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/store"
)

// recentLists reports whether the session's Recent list names the node.
func recentLists(t *testing.T, s *Server, sess testSession, nodeID string) bool {
	t.Helper()
	rec := callSession(t, s, sess, "GET", "/api/v1/recent", nil)
	wantStatus(t, rec, 200)
	return strings.Contains(rec.Body.String(), nodeID)
}

// linkPayloadOf returns the decoded payload and the MAC part of a link URL's token.
func linkPayloadOf(t *testing.T, url string) (payload []string, mac string) {
	t.Helper()
	p64, mac, ok := strings.Cut(tokenOf(urlPath(t, url)), ".")
	if !ok {
		t.Fatalf("link %q has no MAC", url)
	}
	raw, err := base64.RawURLEncoding.DecodeString(p64)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(string(raw), "|"), mac
}

// tokenWith joins a payload's fields and a MAC into the path of a link.
func tokenWith(fields []string, mac string) string {
	return linkPrefix + base64.RawURLEncoding.EncodeToString([]byte(strings.Join(fields, "|"))) + "." + mac
}

func mintAhead(t *testing.T, fx *activityFixture, nodeID string) linkJSON {
	t.Helper()
	rec := callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+nodeID+"/links",
		map[string]any{"disposition": "inline", "view_on_read": true})
	wantStatus(t, rec, 201)
	return decode[linkJSON](t, rec)
}

// TestViewOnReadRecordsTheViewOnTheFirstRead: a link minted ahead (view_on_read) records no view, in Recent or in
// who-viewed, until its bytes are read; the first read records one, range reads add none, and a link never read records
// none (decisions 51 and 266).
func TestViewOnReadRecordsTheViewOnTheFirstRead(t *testing.T) {
	t.Parallel()
	fx := newActivityFixture(t)
	f := fx.deep.ID
	viewersSwitch(t, fx, true)
	never := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/never.txt", "never read")

	link := mintAhead(t, fx, f)
	mintAhead(t, fx, never.ID)
	flushViews(t, fx.s)
	if recentLists(t, fx.s, fx.annSess, f) || recentLists(t, fx.s, fx.annSess, never.ID) {
		t.Fatal("a view-on-read mint put a file in Recent")
	}
	if l := viewersList(t, fx.ownerDo, f, ""); len(l.Items) != 0 {
		t.Fatalf("who-viewed after a view-on-read mint is %v, want nobody", viewersOf(l))
	}

	path := urlPath(t, link.URL)
	wantStatus(t, rawCall(t, fx.s, "GET", path, "", "", nil), 200)
	flushViews(t, fx.s)
	if !recentLists(t, fx.s, fx.annSess, f) {
		t.Fatal("the first read did not put the file in Recent")
	}
	first := viewersList(t, fx.ownerDo, f, "")
	if !slices.Equal(viewersOf(first), []string{fx.ann.ID}) {
		t.Fatalf("who-viewed after the first read is %v, want ann", viewersOf(first))
	}

	for _, rng := range []string{"bytes=0-0", "bytes=1-1", "bytes=2-"} {
		wantStatus(t, rawCall(t, fx.s, "GET", path, "", "", map[string]string{"Range": rng}), 206)
	}
	if n := len(fx.s.views.ch); n != 0 {
		t.Fatalf("range reads queued %d more views", n)
	}
	flushViews(t, fx.s)
	again := viewersList(t, fx.ownerDo, f, "")
	if len(again.Items) != 1 || !again.Items[0].ViewedAt.Equal(first.Items[0].ViewedAt) {
		t.Fatalf("range reads changed who-viewed: %+v then %+v", first.Items, again.Items)
	}
	if recentLists(t, fx.s, fx.annSess, never.ID) {
		t.Fatal("a link that was never read is in Recent")
	}
	// A HEAD request is not a view: a fresh file, probed by HEAD only, stays out of Recent.
	head := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/head.txt", "head only")
	wantStatus(t, rawCall(t, fx.s, "HEAD", urlPath(t, mintAhead(t, fx, head.ID).URL), "", "", nil), 200)
	flushViews(t, fx.s)
	if recentLists(t, fx.s, fx.annSess, head.ID) {
		t.Fatal("a HEAD request recorded a view")
	}
}

// TestViewOnReadCountsOnlyWhereAMintViewWould: a delegated token and a sign-in-as record no view at mint, and the field
// adds no claim and no view at read either; a plain mint still records the view at once.
func TestViewOnReadCountsOnlyWhereAMintViewWould(t *testing.T) {
	t.Parallel()
	t.Run("delegated token", func(t *testing.T) {
		fx := newActivityFixture(t)
		tok := mintToken(t, fx.s, fx.key, fx.acc.ID, fx.fld.ID, fx.ann.ID)
		link := makeLink(t, fx.s, tok, fx.deep.ID, `{"disposition":"inline","view_on_read":true}`)
		if f, _ := linkPayloadOf(t, link.URL); len(f) != 6 {
			t.Fatalf("a token's view-on-read link has %d payload fields, want 6 (no claim)", len(f))
		}
		wantStatus(t, rawCall(t, fx.s, "GET", urlPath(t, link.URL), "", "", nil), 200)
		flushViews(t, fx.s)
		if recentLists(t, fx.s, fx.annSess, fx.deep.ID) {
			t.Fatal("a token's view-on-read link recorded a view")
		}
	})
	t.Run("sign-in-as", func(t *testing.T) {
		fx := newImpFix(t, true)
		imp, _ := fx.signedInAsMember(t)
		fld := newFolder(t, fx.s, fx.accKey, fx.acc.ID, "One")
		a := putNode(t, fx.s, fx.accKey, fld.ID, "/a.txt", "aaa")
		root := decode[folderJSON](t, call(t, fx.s, "GET", "/api/v1/accounts/"+fx.acc.ID+"/folders/"+fld.ID, fx.accKey, nil)).RootNodeID
		wantStatus(t, call(t, fx.s, "PUT", "/api/v1/nodes/"+root+"/permissions/"+fx.member.ID, fx.accKey,
			map[string]any{"role": "viewer", "notify": false}), 200)
		rec := callSession(t, fx.s, imp, "POST", "/api/v1/nodes/"+a.ID+"/links", map[string]any{"disposition": "inline", "view_on_read": true})
		wantStatus(t, rec, 201)
		url := decode[linkJSON](t, rec).URL
		if f, _ := linkPayloadOf(t, url); len(f) != 6 {
			t.Fatalf("an impersonated view-on-read link has %d payload fields, want 6 (no claim)", len(f))
		}
		wantStatus(t, rawCall(t, fx.s, "GET", urlPath(t, url), "", "", nil), 200)
		flushViews(t, fx.s)
		if recentLists(t, fx.s, fx.memSess, a.ID) {
			t.Fatal("an impersonated view-on-read link recorded a view")
		}
	})
	t.Run("plain mint", func(t *testing.T) {
		fx := newActivityFixture(t)
		wantStatus(t, callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+fx.deep.ID+"/links", map[string]any{"disposition": "inline"}), 201)
		flushViews(t, fx.s)
		if !recentLists(t, fx.s, fx.annSess, fx.deep.ID) {
			t.Fatal("a mint without view_on_read no longer records its view")
		}
	})
	t.Run("device token", func(t *testing.T) {
		now := time.Now()
		dev := &auth.Principal{Kind: auth.KindUser, UserID: "usr_x", Token: &auth.TokenScope{Device: "device-id", IssuedAt: now, ExpiresAt: now.Add(time.Hour)}}
		if viewCounts(dev, &store.Node{Kind: store.KindFile}) {
			t.Fatal("a device token's view counts")
		}
	})
}

// TestViewOnReadClaimIsSigned: a link without the field keeps the old payload; the claim is a seventh field under the
// MAC, so a payload with it added or dropped by hand is not found, and a link in the old six- or four-field form serves.
func TestViewOnReadClaimIsSigned(t *testing.T) {
	t.Parallel()
	fx := newActivityFixture(t)
	f := fx.deep.ID
	rec := callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+f+"/links", map[string]any{"disposition": "inline"})
	wantStatus(t, rec, 201)
	plain := decode[linkJSON](t, rec).URL
	plainFields, plainMAC := linkPayloadOf(t, plain)
	if len(plainFields) != 6 {
		t.Fatalf("a link without the field has %d payload fields, want 6", len(plainFields))
	}
	wantStatus(t, rawCall(t, fx.s, "GET", urlPath(t, plain), "", "", nil), 200)
	flushViews(t, fx.s)

	ahead := mintAhead(t, fx, f).URL
	aheadFields, aheadMAC := linkPayloadOf(t, ahead)
	if len(aheadFields) != 7 || aheadFields[6] != "v" {
		t.Fatalf("a view-on-read link's payload is %v, want a seventh field v", aheadFields)
	}
	wantStatus(t, rawCall(t, fx.s, "GET", urlPath(t, ahead), "", "", nil), 200)

	wantError(t, rawCall(t, fx.s, "GET", tokenWith(append(slices.Clone(plainFields), "v"), plainMAC), "", "", nil), 404, apierr.NotFound)
	wantError(t, rawCall(t, fx.s, "GET", tokenWith(aheadFields[:6], aheadMAC), "", "", nil), 404, apierr.NotFound)
	wantError(t, rawCall(t, fx.s, "GET", tokenWith(append(slices.Clone(aheadFields[:6]), "x"), aheadMAC), "", "", nil), 404, apierr.NotFound)

	// A link signed in the old forms still serves: six fields without the claim, four without a maker.
	tag := contentTagOf(t, fx.s, fx.acc.ID, f)
	exp := time.Now().Add(time.Hour).Unix()
	claims := linkClaims{nod: f, acc: fx.acc.ID, disp: dispInline, exp: exp}
	wantStatus(t, rawCall(t, fx.s, "GET", linkPrefix+fx.s.links.sign(claims, tag), "", "", nil), 200)
}

// linkAnswer is what a request for a link shows a caller: the status, the error code and the headers that name the answer.
func linkAnswer(rec *httptest.ResponseRecorder) string {
	h := rec.Header()
	out := []string{rec.Result().Status, h.Get("Content-Disposition"), h.Get("Content-Range"),
		h.Get("Content-Length"), h.Get("Accept-Ranges"), h.Get("Content-Type")}
	if rec.Code >= 300 {
		out = append(out, errorCodeOf(rec))
	}
	return strings.Join(out, "|")
}

// TestViewOnReadAnswersLikeAnyOtherLink: the same requests answer the same with the claim and without it: a trashed
// file, an expired link, a maker who lost access, a no-download file, and a Range request.
func TestViewOnReadAnswersLikeAnyOtherLink(t *testing.T) {
	t.Parallel()
	scenarios := map[string]func(t *testing.T, fx *activityFixture, vor bool) string{
		"trashed": func(t *testing.T, fx *activityFixture, vor bool) string {
			path := urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "inline", vor))
			wantStatus(t, fx.keyDo("DELETE", "/api/v1/nodes/"+fx.deep.ID, nil), 204)
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", nil))
		},
		"expired": func(t *testing.T, fx *activityFixture, vor bool) string {
			claims, _, _, err := parseLinkToken(tokenOf(urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "inline", vor))))
			if err != nil {
				t.Fatal(err)
			}
			claims.exp = time.Now().Add(-time.Minute).Unix()
			path := linkPrefix + fx.s.links.sign(claims, contentTagOf(t, fx.s, fx.acc.ID, fx.deep.ID))
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", nil))
		},
		"maker lost access": func(t *testing.T, fx *activityFixture, vor bool) string {
			path := urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "inline", vor))
			wantStatus(t, fx.keyDo("DELETE", "/api/v1/nodes/"+fx.b.ID+"/permissions/"+fx.ann.ID, nil), 204)
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", nil))
		},
		"no-download, attachment": func(t *testing.T, fx *activityFixture, vor bool) string {
			path := urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "attachment", vor))
			fx.noDownload(t, fx.deep.ID, true)
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", nil))
		},
		"no-download, inline": func(t *testing.T, fx *activityFixture, vor bool) string {
			fx.setPerm(t, fx.deep.ID, fx.bob.ID, store.RoleViewer)
			fx.noDownload(t, fx.deep.ID, true)
			path := urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "inline", vor))
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", nil))
		},
		"range": func(t *testing.T, fx *activityFixture, vor bool) string {
			path := urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "inline", vor))
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", map[string]string{"Range": "bytes=2-3"}))
		},
		"range out of bounds": func(t *testing.T, fx *activityFixture, vor bool) string {
			path := urlPath(t, mintLinkAs(t, fx, fx.deep.ID, "inline", vor))
			return linkAnswer(rawCall(t, fx.s, "GET", path, "", "", map[string]string{"Range": "bytes=9999999-"}))
		},
	}
	for name, run := range scenarios {
		t.Run(name, func(t *testing.T) {
			without := run(t, newActivityFixture(t), false)
			with := run(t, newActivityFixture(t), true)
			if without != with {
				t.Fatalf("the claim changed the answer:\nwithout %s\nwith    %s", without, with)
			}
		})
	}
}

// errorCodeOf is the error code in an answer's body, which is what two answers must share (the request ID differs).
func errorCodeOf(rec *httptest.ResponseRecorder) string {
	var e struct {
		Error struct{ Code string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &e)
	return e.Error.Code
}

// mintLinkAs mints a signed link to the node as ann, with the view-on-read field set or not, and returns its URL.
func mintLinkAs(t *testing.T, fx *activityFixture, nodeID, disp string, vor bool) string {
	t.Helper()
	body := map[string]any{"disposition": disp}
	if vor {
		body["view_on_read"] = true
	}
	rec := callSession(t, fx.s, fx.annSess, "POST", "/api/v1/nodes/"+nodeID+"/links", body)
	wantStatus(t, rec, 201)
	return decode[linkJSON](t, rec).URL
}
