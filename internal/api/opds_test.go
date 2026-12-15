// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/base64"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/mail"
	"github.com/shukiv/selfcloud/internal/store"
)

func setOPDSConfig(s *Server, mutate func(*config.Config)) {
	c := *s.snap.Load()
	mutate(&c)
	s.snap.Store(&c)
}

func opdsBasic(t *testing.T, s *Server, method, path, email, secret string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, nil)
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(email+":"+secret)))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func TestOPDSOffPrecedesAuthentication(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t)
	setOPDSConfig(fx.s, func(c *config.Config) { c.Dav.Enabled = false; c.Opds.Enabled = false })
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/", fx.u.Email, fx.secret)
	if w.Code != http.StatusNotFound || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("disabled catalog = %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
}

func TestOPDSAuthenticationChallengeAndMethods(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t)
	setOPDSConfig(fx.s, func(c *config.Config) { c.Opds.Enabled = true })
	w := httptest.NewRecorder()
	fx.s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/opds/", nil))
	if w.Code != http.StatusUnauthorized || w.Header().Get("WWW-Authenticate") != `Basic realm="Selfcloud"` || w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("anonymous answer = %d headers %v body %q", w.Code, w.Header(), w.Body.String())
	}
	w = opdsBasic(t, fx.s, http.MethodPost, "/opds/", fx.u.Email, fx.secret)
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("POST answer = %d, Allow %q", w.Code, w.Header().Get("Allow"))
	}
}

func TestOPDSAuthVariantsAndFailedSignInBudget(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t)
	setOPDSConfig(fx.s, func(c *config.Config) { c.Opds.Enabled = true })
	for _, secret := range []string{"scp_wrong", testPassword} {
		w := opdsBasic(t, fx.s, http.MethodGet, "/opds/", fx.u.Email, secret)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("refused credential answered %d: %s", w.Code, w.Body.String())
		}
	}
	_, device := approvedToken(t, fx.s, fx.sess)
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/opds/", nil)
	r.Header.Set("Authorization", "Bearer "+device)
	fx.s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("device token = %d: %s", w.Code, w.Body.String())
	}

	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Opds.Enabled = true })
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	_, sess := verifiedUser(t, s, key, acc.ID, "ann@example.com")
	secret := makeAppPassword(t, s, sess, "catalog", "read").Secret
	for i := 0; i < 30; i++ {
		w := opdsBasic(t, s, http.MethodGet, "/opds/", "ann@example.com", "scp_wrong")
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("failed sign-in %d = %d", i, w.Code)
		}
	}
	if w := opdsBasic(t, s, http.MethodGet, "/opds/", "ann@example.com", "scp_wrong"); w.Code != http.StatusTooManyRequests {
		t.Fatalf("budget answer = %d", w.Code)
	}
	if w := opdsBasic(t, s, http.MethodGet, "/opds/", "ann@example.com", secret); w.Code != http.StatusTooManyRequests {
		t.Fatalf("exhausted budget answer = %d", w.Code)
	}
}

func TestOPDSBasicRefusesPlainHTTPFromRemoteAddress(t *testing.T) {
	t.Parallel()
	s := newAuthServer(t, &mail.Recorder{}, func(c *config.Config) { c.Opds.Enabled = true })
	admin := adminKey(t, s)
	acc, key := newAccount(t, s, admin, "Acme")
	u, sess := verifiedUser(t, s, key, acc.ID, "ann@example.com")
	secret := makeAppPassword(t, s, sess, "catalog", "read").Secret
	r := httptest.NewRequest(http.MethodGet, "/opds/", nil)
	r.RemoteAddr = "203.0.113.9:4000"
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.Email+":"+secret)))
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("remote Basic over HTTP = %d", w.Code)
	}
}

func TestOPDSRootFolderAndDownload(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t, func(c *config.Config) { c.Opds.Enabled = true; c.Search.Enabled = true })
	folder := personalFolderOf(t, fx.s, fx.sess)
	team := newFolder(t, fx.s, fx.key, fx.acc.ID, "Team shelf")
	teamRoot, err := fx.s.store.RootNode(context.Background(), fx.acc.ID, team.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, call(t, fx.s, http.MethodPut, "/api/v1/nodes/"+teamRoot.ID+"/permissions/"+fx.u.ID, fx.key, map[string]any{"role": "viewer", "notify": false}), 200)
	book := putNode(t, fx.s, fx.key, folder.ID, "Book.PDF", "abcdefghij")
	_ = putNode(t, fx.s, fx.key, folder.ID, `A<&">.epub`, "epub")
	textFile := putNode(t, fx.s, fx.key, folder.ID, "hidden.txt", "text")
	subfolder := mkdirs(t, fx.s, fx.key, folder.ID, "Sub")
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/", fx.u.Email, fx.secret)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "kind=navigation") {
		t.Fatalf("root = %d %q %s", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	var root atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &root); err != nil {
		t.Fatalf("decode root feed: %v", err)
	}
	for _, want := range []string{"My files", "Team shelf", "Shared with me", "Recently added"} {
		found := false
		for _, entry := range root.Entries {
			if entry.Title == want {
				found = true
			}
		}
		if !found {
			t.Errorf("root misses %q: %+v", want, root.Entries)
		}
	}
	if len(root.Links) < 3 {
		t.Errorf("search link missing: %+v", root.Links)
	}
	var folderHref string
	for _, entry := range root.Entries {
		if entry.Title == "My files" {
			folderHref = entry.Links[0].Href
		}
	}
	path := strings.TrimPrefix(folderHref, fx.s.origin)
	w = opdsBasic(t, fx.s, http.MethodGet, path, fx.u.Email, fx.secret)
	if w.Code != 200 {
		t.Fatalf("folder = %d %s", w.Code, w.Body.String())
	}
	var feed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
		t.Fatalf("decode folder feed: %v", err)
	}
	var sawEscaped, sawPDF, sawText, sawFolder bool
	for i, entry := range feed.Entries {
		if i == 0 && entry.Title == "Sub" && entry.Links[0].Rel == "subsection" {
			sawFolder = true
		}
		sawEscaped = sawEscaped || entry.Title == `A<&">.epub`
		sawPDF = sawPDF || entry.Title == "Book.PDF"
		sawText = sawText || entry.Title == "hidden.txt"
	}
	if !sawFolder || !sawEscaped || !sawPDF || sawText {
		t.Errorf("folder entries = %+v", feed.Entries)
	}
	if got := opdsBasic(t, fx.s, http.MethodGet, "/opds/file/"+textFile.ID, fx.u.Email, fx.secret); got.Code != http.StatusNotFound {
		t.Errorf("text file = %d", got.Code)
	}
	w = opdsBasic(t, fx.s, http.MethodGet, "/opds/file/"+book.ID, fx.u.Email, fx.secret)
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/pdf" || w.Body.String() != "abcdefghij" {
		t.Fatalf("book = %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Body.String())
	}
	r := httptest.NewRequest(http.MethodGet, "/opds/file/"+book.ID, nil)
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(fx.u.Email+":"+fx.secret)))
	r.Header.Set("Range", "bytes=2-4")
	w = httptest.NewRecorder()
	fx.s.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusPartialContent || w.Body.String() != "cde" {
		t.Errorf("range = %d %q", w.Code, w.Body.String())
	}
	r = httptest.NewRequest(http.MethodHead, "/opds/file/"+book.ID, nil)
	r.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(fx.u.Email+":"+fx.secret)))
	w = httptest.NewRecorder()
	fx.s.Handler().ServeHTTP(w, r)
	body, _ := io.ReadAll(w.Result().Body)
	if w.Code != 200 || len(body) != 0 {
		t.Errorf("HEAD = %d body %q", w.Code, body)
	}
	_ = subfolder
}

func TestOPDSRootOmitsSearchEntriesWhenSearchIsOff(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t, func(c *config.Config) { c.Opds.Enabled = true; c.Search.Enabled = false })
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/", fx.u.Email, fx.secret)
	var feed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	for _, entry := range feed.Entries {
		if entry.Title == "Recently added" {
			t.Fatal("recent entry appears while search is off")
		}
	}
	for _, link := range feed.Links {
		if link.Rel == "search" {
			t.Fatal("search link appears while search is off")
		}
	}
	if got := opdsBasic(t, fx.s, http.MethodGet, "/opds/recent", fx.u.Email, fx.secret); got.Code != http.StatusNotFound {
		t.Fatalf("recent with search off = %d", got.Code)
	}
	if got := opdsBasic(t, fx.s, http.MethodGet, "/opds/opensearch.xml", fx.u.Email, fx.secret); got.Code != http.StatusNotFound {
		t.Fatalf("OpenSearch with search off = %d", got.Code)
	}
}

func TestOPDSAppPasswordGateUsesEitherSetting(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t)
	setOPDSConfig(fx.s, func(c *config.Config) { c.Dav.Enabled = false; c.Opds.Enabled = true })
	rec := callSession(t, fx.s, fx.sess, http.MethodPost, "/api/v1/me/app-passwords", map[string]any{"name": "catalog"})
	wantStatus(t, rec, http.StatusCreated)
	setOPDSConfig(fx.s, func(c *config.Config) { c.Opds.Enabled = false })
	rec = callSession(t, fx.s, fx.sess, http.MethodPost, "/api/v1/me/app-passwords", map[string]any{"name": "off"})
	wantStatus(t, rec, http.StatusNotFound)
}

func TestOPDSSearchAndRecentOnlyListBooks(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t, func(c *config.Config) { c.Opds.Enabled = true; c.Search.Enabled = true })
	folder := personalFolderOf(t, fx.s, fx.sess)
	epub := putNode(t, fx.s, fx.key, folder.ID, "Alpha.epub", "epub")
	pdf := putNode(t, fx.s, fx.key, folder.ID, "Beta.PDF", "pdf")
	_ = putNode(t, fx.s, fx.key, folder.ID, "Gamma.txt", "text")
	if err := fx.s.store.SearchRebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	for {
		done, err := fx.s.store.SearchIndexStep(context.Background(), store.SearchBatch)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
	}
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/search?q=Alpha", fx.u.Email, fx.secret)
	if w.Code != 200 {
		t.Fatalf("search = %d %s", w.Code, w.Body.String())
	}
	var searchFeed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &searchFeed); err != nil {
		t.Fatal(err)
	}
	if len(searchFeed.Entries) != 1 || searchFeed.Entries[0].ID != "urn:selfcloud:node:"+epub.ID {
		t.Fatalf("search results = %+v", searchFeed.Entries)
	}
	w = opdsBasic(t, fx.s, http.MethodGet, "/opds/recent", fx.u.Email, fx.secret)
	if w.Code != 200 {
		t.Fatalf("recent = %d %s", w.Code, w.Body.String())
	}
	var recentFeed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &recentFeed); err != nil {
		t.Fatal(err)
	}
	if len(recentFeed.Entries) != 2 || recentFeed.Entries[0].ID != "urn:selfcloud:node:"+pdf.ID || recentFeed.Entries[1].ID != "urn:selfcloud:node:"+epub.ID {
		t.Fatalf("recent results = %+v", recentFeed.Entries)
	}
}

func TestOPDSReachAndNoDownload(t *testing.T) {
	t.Parallel()
	fx := newSharingFixture(t)
	setOPDSConfig(fx.s, func(c *config.Config) { c.Opds.Enabled = true })
	fx.s.origin = "https://drive.example.com"
	book := putNode(t, fx.s, fx.key, fx.fld.ID, "/a/b/private.epub", "book")
	fx.setPerm(t, fx.a.ID, fx.bob.ID, "viewer")
	fx.flag(t, fx.a.ID, map[string]any{"no_download": true})
	secret := makeAppPassword(t, fx.s, fx.bobSess, "catalog", "read").Secret
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/folder/"+fx.b.ID, "bob@example.com", secret)
	if w.Code != 200 {
		t.Fatalf("reached folder = %d %s", w.Code, w.Body.String())
	}
	var feed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	for _, entry := range feed.Entries {
		if entry.Title == "private.epub" {
			t.Fatal("restricted book was listed")
		}
	}
	w = opdsBasic(t, fx.s, http.MethodGet, "/opds/file/"+book.ID, "bob@example.com", secret)
	if w.Code != http.StatusForbidden {
		t.Fatalf("restricted download = %d %s", w.Code, w.Body.String())
	}
	other, otherKey := newAccount(t, fx.s, fx.admin, "Other")
	otherFolder := newFolder(t, fx.s, otherKey, other.ID, "Other")
	root, err := fx.s.store.RootNode(context.Background(), other.ID, otherFolder.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherFile := putNode(t, fx.s, otherKey, otherFolder.ID, "foreign.epub", "book")
	if w = opdsBasic(t, fx.s, http.MethodGet, "/opds/folder/"+root.ID, "bob@example.com", secret); w.Code != http.StatusNotFound {
		t.Fatalf("foreign folder = %d", w.Code)
	}
	if w = opdsBasic(t, fx.s, http.MethodGet, "/opds/file/"+otherFile.ID, "bob@example.com", secret); w.Code != http.StatusNotFound {
		t.Fatalf("foreign file = %d", w.Code)
	}
}

func TestOPDSFolderPaging(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t, func(c *config.Config) { c.Opds.Enabled = true })
	folder := personalFolderOf(t, fx.s, fx.sess)
	for i := 0; i < 120; i++ {
		putNode(t, fx.s, fx.key, folder.ID, "book-"+strconv.Itoa(i)+".epub", "x")
	}
	root, err := fx.s.store.RootNode(context.Background(), fx.acc.ID, folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	for page, count := range map[int]int{1: 50, 2: 50, 3: 20, 4: 0} {
		w := opdsBasic(t, fx.s, http.MethodGet, "/opds/folder/"+root.ID+"?page="+strconv.Itoa(page), fx.u.Email, fx.secret)
		if w.Code != 200 {
			t.Fatalf("page %d = %d %s", page, w.Code, w.Body.String())
		}
		var feed atomFeed
		if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
			t.Fatal(err)
		}
		if len(feed.Entries) != count {
			t.Errorf("page %d has %d entries, want %d", page, len(feed.Entries), count)
		}
		if page == 1 && !hasAtomRel(feed.Links, "next") {
			t.Error("page 1 has no next link")
		}
		if page == 2 && (!hasAtomRel(feed.Links, "previous") || !hasAtomRel(feed.Links, "next")) {
			t.Error("page 2 links are incomplete")
		}
		if page == 3 && !hasAtomRel(feed.Links, "previous") {
			t.Error("page 3 has no previous link")
		}
	}
}

func TestOPDSFolderSortLargeListing(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t, func(c *config.Config) { c.Opds.Enabled = true })
	folder := personalFolderOf(t, fx.s, fx.sess)
	root, err := fx.s.store.RootNode(context.Background(), fx.acc.ID, folder.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.s.store.Write(context.Background(), func(tx *store.Tx) error {
		for i := 0; i < 2000; i++ {
			name := "dir-" + strconv.Itoa(2000-i)
			if err := tx.InsertNodeNoIndex(context.Background(), &store.Node{
				ID: id.New("nod"), AccountID: fx.acc.ID, FolderID: folder.ID, ParentID: root.ID, Name: name, NameKey: name,
				Kind: store.KindDir, CreatedAt: store.Now(), ModifiedAt: store.Now(), CreatedBy: fx.u.ID,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/folder/"+root.ID, fx.u.Email, fx.secret)
	if w.Code != http.StatusOK {
		t.Fatalf("large listing = %d %s", w.Code, w.Body.String())
	}
	var feed atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &feed); err != nil {
		t.Fatal(err)
	}
	if len(feed.Entries) != opdsPageSize {
		t.Fatalf("large listing has %d entries", len(feed.Entries))
	}
}

func TestOPDSSearchUsesOneCursorPage(t *testing.T) {
	t.Parallel()
	fx := newDavFix(t, func(c *config.Config) { c.Opds.Enabled = true; c.Search.Enabled = true })
	folder := personalFolderOf(t, fx.s, fx.sess)
	for i := 0; i < 60; i++ {
		putNode(t, fx.s, fx.key, folder.ID, "CursorBook-"+strconv.Itoa(i)+".epub", "x")
	}
	if err := fx.s.store.SearchRebuild(context.Background()); err != nil {
		t.Fatal(err)
	}
	for {
		done, err := fx.s.store.SearchIndexStep(context.Background(), store.SearchBatch)
		if err != nil {
			t.Fatal(err)
		}
		if done {
			break
		}
	}
	w := opdsBasic(t, fx.s, http.MethodGet, "/opds/search?q=CursorBook", fx.u.Email, fx.secret)
	if w.Code != http.StatusOK {
		t.Fatalf("first search page = %d %s", w.Code, w.Body.String())
	}
	var first atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Entries) != opdsPageSize {
		t.Fatalf("first search page has %d entries", len(first.Entries))
	}
	next, ok := findAtomRel(first.Links, "next")
	if !ok {
		t.Fatal("first search page has no next link")
	}
	u, err := url.Parse(next.Href)
	if err != nil {
		t.Fatal(err)
	}
	if u.Query().Get("cursor") == "" || u.Query().Has("page") {
		t.Fatalf("next link query = %q", u.RawQuery)
	}
	w = opdsBasic(t, fx.s, http.MethodGet, u.RequestURI(), fx.u.Email, fx.secret)
	if w.Code != http.StatusOK {
		t.Fatalf("second search page = %d %s", w.Code, w.Body.String())
	}
	var second atomFeed
	if err := xml.Unmarshal(w.Body.Bytes(), &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Entries) != 10 {
		t.Fatalf("second search page has %d entries", len(second.Entries))
	}
	if _, ok := findAtomRel(second.Links, "next"); ok {
		t.Fatal("last page has a next link")
	}
}

func hasAtomRel(links []atomLink, rel string) bool { _, ok := findAtomRel(links, rel); return ok }
func findAtomRel(links []atomLink, rel string) (atomLink, bool) {
	for _, l := range links {
		if l.Rel == rel {
			return l, true
		}
	}
	return atomLink{}, false
}
