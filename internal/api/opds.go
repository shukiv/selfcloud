// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"context"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/shukiv/selfcloud/internal/apierr"
	"github.com/shukiv/selfcloud/internal/auth"
	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/search"
	"github.com/shukiv/selfcloud/internal/store"
)

const (
	opdsPrefix   = "/opds/"
	opdsReadRate = "opds.read"
	opdsPageSize = 50
)

var opdsExtensions = map[string]bool{".epub": true, ".mobi": true, ".azw3": true, ".fb2": true, ".cbz": true, ".pdf": true}

func isOPDSBook(n *store.Node) bool {
	return n != nil && n.Kind == store.KindFile && opdsExtensions[strings.ToLower(path.Ext(n.Name))]
}

type atomFeed struct {
	XMLName xml.Name    `xml:"http://www.w3.org/2005/Atom feed"`
	XMLNSDC string      `xml:"xmlns:dc,attr,omitempty"`
	ID      string      `xml:"id"`
	Title   string      `xml:"title"`
	Updated string      `xml:"updated"`
	Links   []atomLink  `xml:"link"`
	Entries []atomEntry `xml:"entry"`
}
type atomLink struct {
	Rel   string `xml:"rel,attr,omitempty"`
	Href  string `xml:"href,attr"`
	Type  string `xml:"type,attr,omitempty"`
	Title string `xml:"title,attr,omitempty"`
}
type atomEntry struct {
	ID      string     `xml:"id"`
	Title   string     `xml:"title"`
	Updated string     `xml:"updated"`
	Summary string     `xml:"summary,omitempty"`
	Extent  string     `xml:"http://purl.org/dc/terms/ extent,omitempty"`
	Links   []atomLink `xml:"link"`
}

func (s *Server) opdsHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if info := infoFrom(r.Context()); info != nil {
			info.route = "OPDS /opds/"
		}
		if err := s.serveOPDS(w, r); err != nil {
			s.writeOPDSError(w, r, err)
		}
	})
}

func (s *Server) writeOPDSError(w http.ResponseWriter, r *http.Request, err error) {
	e := apierr.From(err)
	if info := infoFrom(r.Context()); info != nil {
		info.err = e
		if info.wroteHeader() {
			return
		}
	}
	if e.Code == apierr.Unauthenticated {
		w.Header().Set("WWW-Authenticate", `Basic realm="Selfcloud"`)
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(e.RetryAfter.Seconds()+0.5)))
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(e.Code.Status())
	_, _ = fmt.Fprintln(w, e.Message)
}

func (s *Server) opdsHref(p string) string {
	if s.cfg.PublicURL == "" {
		return p
	}
	u, err := url.Parse(s.cfg.PublicURL)
	if err != nil {
		return p
	}
	return u.Scheme + "://" + u.Host + strings.TrimRight(u.Path, "/") + p
}

func (s *Server) serveOPDS(w http.ResponseWriter, r *http.Request) error {
	if !s.settings().Opds.Enabled {
		return apierr.New(apierr.NotFound, "OPDS is turned off")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(405)
		_, _ = fmt.Fprintln(w, "the OPDS catalog is read-only")
		return nil
	}
	p, apw, err := s.davAuthorize(r, opdsReadRate)
	if err != nil {
		return err
	}
	return s.opdsRoute(w, r, p, apw)
}

func opdsFeedPage(v url.Values) (int, error) {
	n := 1
	if raw := v.Get("page"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 10000 {
			return 0, apierr.New(apierr.InvalidRequest, "page must be a positive integer")
		}
		n = parsed
	}
	return n, nil
}

func (s *Server) opdsRoute(w http.ResponseWriter, r *http.Request, p *auth.Principal, apw *store.AppPassword) error {
	prefix := strings.TrimPrefix(r.URL.Path, opdsPrefix)
	switch {
	case prefix == "":
		return s.opdsRoot(w, r, p)
	case prefix == "opensearch.xml":
		if !s.settings().Search.Enabled {
			return notFound("search")
		}
		return s.opdsOpenSearch(w, r)
	case prefix == "recent":
		return s.opdsRecent(w, r, p)
	case prefix == "shared":
		return s.opdsShared(w, r, p)
	case strings.HasPrefix(prefix, "folder/"):
		return s.opdsFolder(w, r, p, strings.TrimPrefix(prefix, "folder/"))
	case strings.HasPrefix(prefix, "file/"):
		return s.opdsFile(w, r, p, apw, strings.TrimPrefix(prefix, "file/"))
	case prefix == "search":
		if !s.settings().Search.Enabled {
			return notFound("search")
		}
		return s.opdsSearch(w, r, p)
	default:
		return notFound("path")
	}
}

func (s *Server) opdsBaseFeed(r *http.Request, id, title, kind string) atomFeed {
	base := s.opdsHref(r.URL.String())
	feed := atomFeed{XMLNSDC: "http://purl.org/dc/terms/", ID: "urn:selfcloud:" + id, Title: title, Updated: s.store.Clock().UTC().Format(time.RFC3339),
		Links: []atomLink{{Rel: "self", Href: base, Type: "application/atom+xml;profile=opds-catalog;kind=" + kind}, {Rel: "start", Href: s.opdsHref(opdsPrefix), Type: "application/atom+xml;profile=opds-catalog;kind=navigation"}}}
	return feed
}

func (s *Server) writeOPDS(w http.ResponseWriter, r *http.Request, f atomFeed, kind string) error {
	w.Header().Set("Content-Type", "application/atom+xml;profile=opds-catalog;kind="+kind)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return nil
	}
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	if err := enc.Encode(f); err != nil {
		return fmt.Errorf("encode OPDS feed: %w", err)
	}
	return nil
}

func (s *Server) opdsRoot(w http.ResponseWriter, r *http.Request, p *auth.Principal) error {
	f := s.opdsBaseFeed(r, "catalog", "Selfcloud", "navigation")
	spaces, err := s.davSpaces(r.Context(), p)
	if err != nil {
		return err
	}
	for _, sp := range spaces {
		href := s.opdsHref(opdsPrefix + "folder/")
		entryID := "urn:selfcloud:shared"
		if sp.shared {
			href = s.opdsHref(opdsPrefix + "shared")
		} else {
			root, e := s.store.RootNode(r.Context(), p.AccountID, sp.folder.ID)
			if e != nil {
				return e
			}
			href = s.opdsHref(opdsPrefix + "folder/" + root.ID)
			entryID = "urn:selfcloud:folder:" + root.ID
		}
		f.Entries = append(f.Entries, atomEntry{ID: entryID, Title: sp.name, Updated: f.Updated, Links: []atomLink{{Rel: "subsection", Href: href, Type: "application/atom+xml;profile=opds-catalog;kind=navigation"}}})
	}
	if s.settings().Search.Enabled {
		f.Entries = append(f.Entries, atomEntry{ID: "urn:selfcloud:recent", Title: "Recently added", Updated: f.Updated, Links: []atomLink{{Rel: "subsection", Href: s.opdsHref(opdsPrefix + "recent"), Type: "application/atom+xml;profile=opds-catalog;kind=acquisition"}}})
		f.Links = append(f.Links, atomLink{Rel: "search", Href: s.opdsHref(opdsPrefix + "opensearch.xml"), Type: "application/opensearchdescription+xml"})
	}
	return s.writeOPDS(w, r, f, "navigation")
}

func (s *Server) opdsOpenSearch(w http.ResponseWriter, r *http.Request) error {
	type description struct {
		XMLName   xml.Name `xml:"http://a9.com/-/spec/opensearch/1.1/ OpenSearchDescription"`
		ShortName string   `xml:"ShortName"`
		URL       struct {
			Type     string `xml:"type,attr"`
			Template string `xml:"template,attr"`
		} `xml:"Url"`
	}
	d := description{ShortName: "Selfcloud"}
	d.URL.Type = "application/atom+xml;profile=opds-catalog;kind=acquisition"
	d.URL.Template = s.opdsHref(opdsPrefix + "search?q={searchTerms}")
	w.Header().Set("Content-Type", "application/opensearchdescription+xml; charset=utf-8")
	w.WriteHeader(200)
	if r.Method == http.MethodHead {
		return nil
	}
	return xml.NewEncoder(w).Encode(d)
}

func (s *Server) opdsReachNode(ctx context.Context, p *auth.Principal, nodeID string) (*store.Node, string, error) {
	roles, err := reachRoles(ctx, s.store, p, []string{nodeID})
	if err != nil {
		return nil, "", err
	}
	role := roles[nodeID]
	if role == "" {
		return nil, "", notFound("node")
	}
	ns, err := s.store.NodesByID(ctx, p.AccountID, []string{nodeID})
	if err != nil {
		return nil, "", storeErr(err)
	}
	n := ns[nodeID]
	if n == nil {
		return nil, "", notFound("node")
	}
	return n, role, nil
}

func (s *Server) opdsFolder(w http.ResponseWriter, r *http.Request, p *auth.Principal, nodeID string) error {
	if !id.Valid("nod", nodeID) {
		return notFound("folder")
	}
	n, role, err := s.opdsReachNode(r.Context(), p, nodeID)
	if err != nil {
		return err
	}
	if n.Kind != store.KindDir {
		return notFound("folder")
	}
	page, err := opdsFeedPage(r.URL.Query())
	if err != nil {
		return err
	}
	loc := &davLoc{node: n, role: role, href: opdsPrefix + "folder/" + nodeID}
	var children []*davLoc
	err = s.davEachChild(r.Context(), p, loc, func(c *davLoc) error {
		children = append(children, c)
		if len(children) > s.davChildrenLimit {
			return apierr.New(apierr.Forbidden, "too many items to list at once; open a narrower folder")
		}
		return nil
	})
	if err != nil {
		return err
	}
	sortOPDSChildren(children)
	var visible []*davLoc
	for _, c := range children {
		if c.node == nil {
			continue
		}
		if c.node.Kind == store.KindDir {
			visible = append(visible, c)
			continue
		}
		if !isOPDSBook(c.node) {
			continue
		}
		restricted, e := s.downloadRestricted(r.Context(), c.node, c.role)
		if e != nil {
			return e
		}
		if !restricted {
			visible = append(visible, c)
		}
	}
	start := (page - 1) * opdsPageSize
	end := min(start+opdsPageSize, len(visible))
	f := s.opdsBaseFeed(r, "folder:"+nodeID, n.Name, "acquisition")
	addOPDSPageLinks(s, r, &f, page, (len(visible)+opdsPageSize-1)/opdsPageSize)
	for _, c := range visible[min(start, len(visible)):end] {
		if c.node.Kind == store.KindDir {
			f.Entries = append(f.Entries, atomEntry{ID: "urn:selfcloud:folder:" + c.node.ID, Title: c.node.Name, Updated: c.node.ModifiedAt.UTC().Format(time.RFC3339), Links: []atomLink{{Rel: "subsection", Href: s.opdsHref(opdsPrefix + "folder/" + c.node.ID), Type: "application/atom+xml;profile=opds-catalog;kind=navigation"}}})
			continue
		}
		f.Entries = append(f.Entries, s.opdsBookEntry(c.node))
	}
	return s.writeOPDS(w, r, f, "acquisition")
}

func sortOPDSChildren(a []*davLoc) {
	type sortableChild struct {
		loc   *davLoc
		key   string
		isDir bool
	}
	children := make([]sortableChild, len(a))
	for i, child := range a {
		children[i] = sortableChild{loc: child, key: strings.ToLower(child.node.Name), isDir: child.node.Kind == store.KindDir}
	}
	slices.SortStableFunc(children, func(a, b sortableChild) int {
		if a.isDir != b.isDir {
			if a.isDir {
				return -1
			}
			return 1
		}
		return strings.Compare(a.key, b.key)
	})
	for i := range children {
		a[i] = children[i].loc
	}
}
func addOPDSPageLinks(s *Server, r *http.Request, f *atomFeed, page, pages int) {
	if page > 1 {
		u := *r.URL
		q := u.Query()
		q.Set("page", strconv.Itoa(page-1))
		u.RawQuery = q.Encode()
		f.Links = append(f.Links, atomLink{Rel: "previous", Href: s.opdsHref(u.String())})
	}
	if pages > 0 {
		u := *r.URL
		q := u.Query()
		q.Set("page", "1")
		u.RawQuery = q.Encode()
		f.Links = append(f.Links, atomLink{Rel: "first", Href: s.opdsHref(u.String())})
		if page < pages {
			q.Set("page", strconv.Itoa(page+1))
			u.RawQuery = q.Encode()
			f.Links = append(f.Links, atomLink{Rel: "next", Href: s.opdsHref(u.String())})
		}
	}
}
func (s *Server) opdsBookEntry(n *store.Node) atomEntry {
	mt := opdsMimeType(n)
	return atomEntry{ID: "urn:selfcloud:node:" + n.ID, Title: n.Name, Updated: n.ModifiedAt.UTC().Format(time.RFC3339), Extent: strconv.FormatInt(n.Size, 10), Links: []atomLink{{Rel: "http://opds-spec.org/acquisition", Href: s.opdsHref(opdsPrefix + "file/" + n.ID), Type: mt}}}
}

func (s *Server) opdsFile(w http.ResponseWriter, r *http.Request, p *auth.Principal, apw *store.AppPassword, nodeID string) error {
	if !id.Valid("nod", nodeID) {
		return notFound("file")
	}
	n, role, err := s.opdsReachNode(r.Context(), p, nodeID)
	if err != nil {
		return err
	}
	if !isOPDSBook(n) {
		return notFound("file")
	}
	restricted, err := s.downloadRestricted(r.Context(), n, role)
	if err != nil {
		return err
	}
	if restricted {
		return errDownloadRestricted()
	}
	if r.Method == http.MethodGet {
		vp := p
		if apw != nil {
			vp = &auth.Principal{Kind: auth.KindUser, ID: p.UserID, AccountID: p.AccountID, UserID: p.UserID, Role: p.Role}
		}
		s.noteView(vp, n)
	}
	file := *n
	file.MimeType = opdsMimeType(&file)
	return s.serveFile(w, r, &file, false, corpSameOrigin)
}

func opdsMimeType(n *store.Node) string {
	if strings.EqualFold(path.Ext(n.Name), ".pdf") {
		return "application/pdf"
	}
	if mt, ok := ebookMimeTypes[strings.ToLower(path.Ext(n.Name))]; ok {
		return mt
	}
	return n.MimeType
}

func (s *Server) opdsShared(w http.ResponseWriter, r *http.Request, p *auth.Principal) error {
	page, err := opdsFeedPage(r.URL.Query())
	if err != nil {
		return err
	}
	roots, err := s.davSharedRoots(r.Context(), p)
	if err != nil {
		return err
	}
	ids := make([]string, len(roots))
	for i, root := range roots {
		ids[i] = root.node.ID
	}
	roles, err := reachRoles(r.Context(), s.store, p, ids)
	if err != nil {
		return err
	}
	type sharedItem struct {
		node *store.Node
		name string
	}
	visible := make([]sharedItem, 0, len(roots))
	for _, root := range roots {
		n := root.node
		role := roles[n.ID]
		if n.Kind == store.KindDir {
			visible = append(visible, sharedItem{node: n, name: root.name})
			continue
		}
		if !isOPDSBook(n) {
			continue
		}
		restricted, e := s.downloadRestricted(r.Context(), n, role)
		if e != nil {
			return e
		}
		if !restricted {
			visible = append(visible, sharedItem{node: n, name: root.name})
		}
	}
	start := (page - 1) * opdsPageSize
	end := min(start+opdsPageSize, len(visible))
	f := s.opdsBaseFeed(r, "shared", "Shared with me", "acquisition")
	addOPDSPageLinks(s, r, &f, page, (len(visible)+opdsPageSize-1)/opdsPageSize)
	for _, item := range visible[min(start, len(visible)):end] {
		n := item.node
		if n.Kind == store.KindDir {
			f.Entries = append(f.Entries, atomEntry{ID: "urn:selfcloud:folder:" + n.ID, Title: item.name, Updated: n.ModifiedAt.UTC().Format(time.RFC3339), Links: []atomLink{{Rel: "subsection", Href: s.opdsHref(opdsPrefix + "folder/" + n.ID), Type: "application/atom+xml;profile=opds-catalog;kind=navigation"}}})
		} else {
			entry := s.opdsBookEntry(n)
			entry.Title = item.name
			f.Entries = append(f.Entries, entry)
		}
	}
	return s.writeOPDS(w, r, f, "acquisition")
}

func (s *Server) opdsSearch(w http.ResponseWriter, r *http.Request, p *auth.Principal) error {
	q := r.URL.Query()
	ps, err := parseSearchParams(q)
	if err != nil {
		return err
	}
	ps.kind = store.KindFile
	ps.exts = []string{"epub", "mobi", "azw3", "fb2", "cbz", "pdf"}
	ps.limit = opdsPageSize
	got, ctx, cancel, err := s.runSearchCore(r.Context(), p, ps)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return err
	}
	defer cancel()
	entries, err := s.opdsSearchEntries(ctx, p, got.Items)
	if err != nil {
		return err
	}
	f := s.opdsBaseFeed(r, "search", "Search results", "acquisition")
	f.Entries = entries
	if got.NextCursor != "" {
		u := *r.URL
		v := u.Query()
		v.Del("page")
		v.Set("cursor", got.NextCursor)
		u.RawQuery = v.Encode()
		f.Links = append(f.Links, atomLink{Rel: "next", Href: s.opdsHref(u.String())})
	}
	return s.writeOPDS(w, r, f, "acquisition")
}

func (s *Server) opdsSearchEntries(ctx context.Context, p *auth.Principal, hits []searchHit) ([]atomEntry, error) {
	if len(hits) == 0 {
		return nil, nil
	}
	ids := make([]string, len(hits))
	for i, hit := range hits {
		ids[i] = hit.ID
	}
	roles, err := reachRoles(ctx, s.store, p, ids)
	if err != nil {
		return nil, err
	}
	nodes, err := s.store.NodesByID(ctx, p.AccountID, ids)
	if err != nil {
		return nil, storeErr(err)
	}
	entries := make([]atomEntry, 0, len(hits))
	for _, hit := range hits {
		n, role := nodes[hit.ID], roles[hit.ID]
		if n == nil || role == "" || !isOPDSBook(n) {
			continue
		}
		restricted, err := s.downloadRestricted(ctx, n, role)
		if err != nil {
			return nil, err
		}
		if !restricted {
			entries = append(entries, s.opdsBookEntry(n))
		}
	}
	return entries, nil
}

func (s *Server) opdsRecent(w http.ResponseWriter, r *http.Request, p *auth.Principal) error {
	if !s.settings().Search.Enabled {
		return notFound("search")
	}
	after := s.store.Clock().Add(-30 * 24 * time.Hour).UnixMilli()
	ps := searchParams{kind: store.KindFile, exts: []string{"epub", "mobi", "azw3", "fb2", "cbz", "pdf"}, order: search.OrderNewest,
		mFrom: -1, mTo: -1, cFrom: after, cTo: -1, sMin: -1, sMax: -1, limit: 100}
	got, ctx, cancel, err := s.runSearchCore(r.Context(), p, ps)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return err
	}
	defer cancel()
	entries, err := s.opdsSearchEntries(ctx, p, got.Items)
	if err != nil {
		return err
	}
	f := s.opdsBaseFeed(r, "recent", "Recently added", "acquisition")
	f.Entries = entries
	return s.writeOPDS(w, r, f, "acquisition")
}
