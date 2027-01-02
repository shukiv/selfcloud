// SPDX-License-Identifier: AGPL-3.0-or-later

package api

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// nodeKindSite matches a comparison of a node's kind with one of the kinds, in Go or in SQL. The kinds are dir, file
// and shortcut. Folder kinds (team, personal), job kinds and principal kinds never match.
// Each match is one comparison, so a line with two of them counts twice.
var nodeKindSite = regexp.MustCompile(`(?:\.Kind|\bkind|\bKind)\s*(?:==|!=|<>|=)\s*(?:store\.|')?(?:Kind(?:Dir|File|Shortcut)|dir|file|shortcut)'?` +
	`|(?:==|!=|<>|=)\s*store\.Kind(?:Dir|File|Shortcut)\b`)

// reviewedNodeKindSites is how many node-kind comparisons each file holds, as reviewed for slice p3. Each one was read
// and decided: a check that accepts only a file or a directory refuses a shortcut (fails closed), and an SQL count of
// bytes counts files only, so a shortcut takes no quota. A new comparison, or a moved one, changes a count here, and
// the reviewer decides it again before the count is updated. docs/design.md section 15 (decision 24, p3) records them.
// Slice s1 added two in thumbnails.go, each reviewed: the thumbnail route refuses a node that is not a file (a folder
// or a shortcut fails closed, with not_found), and has_thumbnail is set only on a file, so other kinds stay without it.
// Neither decides access; access is nodeAccess, which runs first. Decision 33 records them.
// Slice j2 added three, each reviewed for event emission and neither an access decision: copyTree reports a file.created for
// each node that is not a directory and counts them for the big-folder rule (transfer.go), the outbox skips a directory
// when it reports a subtree (store/webhook_events.go), and the threshold count excludes directories in SQL
// (store/webhook_events.go countSubtree). Decision 27 records them. Slice l1 and l2 added four in office.go, each
// refusing whatever is not a file (an editor opens a file only, and a shortcut or folder is never sent to it).
// Decision 31 records them. Slice l3 moved the PutFile and the lock operations' comparisons to office_locks.go, which
// refuse whatever is not a file for the same reason (decision 32). Slice l3b added one in store/nodes.go
// (changesLockedPlace: a directory's write passes a lock unless it moves; anything else takes the file rule, so a shortcut
// is guarded as a file, which fails closed) and one in api/lock_break.go (the break refuses whatever is not a file).
// Slice s3 added three in exports.go, one for each conversion route (preview, export create and export download). Each
// refuses whatever is not a file with not_found, which fails closed; access is nodeAccess, which runs first. Decision 37
// records them.
// Slice x4 added two in playlists.go, each reviewed: the read marks an entry unavailable unless the node is a file (a
// folder or a shortcut fails closed), and the add refuses a node that is not a file with the same not_found as a missing
// one. Neither decides access; reachRoles runs first in both. Decision 58 records them.
// The import's node-kind comparisons (decision 92) each have one reason per site. Each one accepts only a directory
// and refuses or skips anything else, so a kind added later fails closed. imports.go handleCreateImport: the parent an
// import is aimed at must be a directory of the folder, else invalid_request; access is requireNodeRole, which runs first.
// import_job.go importMakeDir: an earlier import's directory is reused only when it is a directory of the target folder
// under the expected parent; any other kind is not reused, and a new directory is made. import_job.go checkReusedDirs: a
// reused directory must be a directory of the target folder, else target_moved. import_job.go importPublish: the target
// directory must be a directory of the target folder, else target_moved. Neither import check decides access.
var reviewedNodeKindSites = map[string]int{
	// The import's own item kinds (store/imports.go), and StagedCounts, are reviewed in the store's guard: the
	// item kinds are import_items.kind, not a node's, and StagedCounts counts files of the staging folder, which holds
	// only the files and directories an import writes.
	"internal/api/imports.go":    1,
	"internal/api/import_job.go": 3,
	// Decision 98 added one to store/imports.go: CountDoneDirs counts import_items.kind = 'dir', the import's own
	// item kind rather than a node's, to tell how many folders the import wrote. It decides no access.
	"internal/store/imports.go": 6,
	// Decision 286 added one to store/video_library.go: PosterImagesIn lists poster images only for n.kind = 'file',
	// so a folder or a shortcut is never chosen as a show's or a movie's poster. It decides no access; the route's
	// poster step applies reach to the image itself before naming it.
	"internal/store/video_library.go": 1,

	// Slice ff1 (part 1), decision 110: admitsKind compares a child's kind with the filter's kind, so a listing skips a
	// kind the filter excludes. It narrows the rows that a listing reads and decides no access: every page still passes
	// the access checks of its route, as before.
	"internal/store/listfilter.go": 2,

	"internal/api/access.go":          2,
	"internal/api/playlists.go":       2,
	"internal/api/access_requests.go": 1,
	"internal/api/download.go":        1,
	"internal/api/exports.go":         3,
	"internal/api/links.go":           3,
	"internal/api/lock_break.go":      1,
	// 14th (decision 110): writeChildren's early return compares the request's filter kind with
	// shortcut, not a node's. A link visitor who asks for shortcuts gets an empty page with no cursor, before any SQL.
	// It only narrows what a visitor sees, and access is nodeAccess, which runs first.
	"internal/api/nodes.go": 14, // 13th: mkdirUnder's parent must be a directory (fu2, decision 74); a shortcut or file parent is refused
	// OPDS checks that only directories are traversed and that only supported files are books; node reach is resolved
	// before these checks, and sorting puts directories first without changing access.
	"internal/api/opds.go":         8,
	"internal/api/office.go":       2,
	"internal/api/office_locks.go": 3,
	// Reading positions belong only to files; GET checks after reach, and PUT checks inside its write.
	"internal/api/reading_position.go": 2,
	// Annotations belong only to files; GET checks after reach, and writes check inside their transactions.
	"internal/api/book_annotations.go": 1,
	// Slice l4 added one in office_rename.go: the WOPI RenameFile refuses a folder or a shortcut as not_found, after the
	// token's read-only check and before the rename. It grants nothing; the token already names a file. Decision 73.
	"internal/api/office_rename.go": 1,
	// Uploads require a directory at the parent checks (shortcuts and files fail closed). At completion,
	// if_match compares an ETag only when the taken name is a file; directories and shortcuts continue
	// through the existing conflict handling. None of these comparisons grants access.
	"internal/api/uploads.go": 3,
	// Slice l6 added two in office_documents.go, each refusing whatever is not a directory: the target of a new document must
	// be a folder or a directory (a file or a shortcut is invalid_request, which grants nothing; the caller needs contributor on
	// it either way), checked before the bytes are written and again inside the write. Decision 91.
	// Slice nt1 added one here, after nodeAccess has read the template: a template must be a file (a folder or a shortcut
	// is invalid_request), and the no-download check reads the template's state inside the write (copyRestricted, not a
	// kind test). Decision 105.
	"internal/api/office_documents.go": 3,
	// Slice nt1 added three in templates.go, each failing closed after the read check: the templates folder must be a
	// directory of the account (anything else is none), a setting names a directory (a file is invalid_request), and the
	// listing takes only files of a template's extension (a shortcut is not a template). Decision 105.
	"internal/api/templates.go": 3,
	// Slice l5 added three in office_saveas.go, each reviewed: the copy's directory must be a directory (a file or a
	// shortcut parent is refused as not_found, which grants nothing); an overwrite replaces a file only (a folder or a
	// shortcut is taken as a name clash, answered 409 with a free name, never replaced); and the copy's source must be a
	// file (a folder or a shortcut is not_found). Decision 87.
	"internal/api/office_saveas.go": 3,
	"internal/api/share_links.go":   2,
	"internal/api/shortcuts.go":     5,
	// Slice ac1 (decision 257) added one in album_cover.go: the online cover route refuses a node that is not a file (a
	// folder or a shortcut fails closed, as not_found), after nodeAccess has run. It decides no access.
	"internal/api/album_cover.go":      1,
	"internal/api/thumbnails.go":       2,
	"internal/api/zips.go":             5,
	"internal/api/tokens.go":           1,
	"internal/api/transfer.go":         11,
	"internal/api/versions.go":         3,
	"internal/api/views.go":            1,
	"internal/store/folders.go":        1,
	"internal/store/nodes.go":          6,
	"internal/store/webhook_events.go": 3,
	"internal/store/sharing.go":        2,
	// Only files contribute their size and file count to the usage released by a purge chunk.
	"internal/store/purge.go": 1,
	// Slice st (decision 79) added two in PersonalBreakdown: the trash's file count and its bytes, each "n.kind = 'file'"
	// on the caller's own My files, read for the Storage page. A shortcut holds no bytes and is not counted as a file, so
	// it adds nothing to the figures; no access is decided here (the caller's own folder is its only input).
	"internal/store/storage.go": 3,
	"internal/store/usage.go":   2,
	// Slice r1 added two in comments.go, both the same refusal: commentNode and the create write refuse a shortcut as
	// not_found, since a shortcut has no comments of its own. That is a refusal on a kind the walk already reached, not
	// an access decision: nodeAccessWith runs first, and it already refuses a shortcut to a link visitor. Decision 39.
	"internal/api/comments.go": 2,
	// Slice r4 added one in activity.go: the activity route refuses a shortcut as not_found, as the comment routes do,
	// after nodeAccessWith has run. A refusal that grants nothing. Decision 50.
	"internal/api/activity.go": 1,
	// Slice r5 added one in viewers.go: the who-viewed route refuses a shortcut as not_found, as the activity route does,
	// after nodeAccessWith has run. A refusal that grants nothing. Decision 51.
	"internal/api/viewers.go": 1,
	// Slice x2 added three. media_resume.go: the place is written only for a file, and a folder or a shortcut gets not_found,
	// after nodeAccessWith has run inside the write. subtitles.go: the list gives nothing for a folder or a shortcut, after
	// nodeAccessWith; a sibling that is not a file is skipped, and each sibling listed also passes nodeAccessWith. All three
	// fail closed and grant nothing. Decision 52.
	"internal/api/media_resume.go": 1,
	"internal/api/subtitles.go":    4,
	// Slice mp6a added one in media_bookmarks.go: a bookmark is written only for a file, and a folder or a shortcut gets
	// not_found, after nodeAccessWith has run inside the write (the relabel and delete share the create's check). It fails
	// closed and grants nothing, as the resume place does. Decision 218.
	"internal/api/media_bookmarks.go": 1,
	// Chunked copy (decision 34). copy_jobs.go: a batch's copy of a file (counted in the copies' file total, which the
	// publish reports), the file selectors of the staged totals and the per-file events, and the non-folder selectors of
	// the staged item count and the per-file events (shortcuts included, as the one-write copy reports them). None of
	// these decides access.
	// copy_job.go: the publish's shortcut check, which decides only whether the edit is recorded in Recent, as copyTree's.
	// Slice cje1 added one in copy_jobs.go: a batch gives a copied file a new quoted ETag and a folder keeps the source's,
	// as the one-write copy does. It decides no access.
	"internal/store/copy_jobs.go": 7,
	"internal/api/copy_job.go":    1,
	// Search (decision 40). search.go: the scope check refuses a scope that is not a directory with invalid_request; the
	// reach check of the scope ran first, so this is a refusal of a bad argument, not an access decision. search_index.go:
	// the extension of a file's search row is read from a file's name only. Neither decides access.
	// Slice ff1 part 1 (decision 110). search.go, the type filter: a file group given with a kind other than file
	// (?kind=dir or shortcut) is refused with invalid_request. The comparison reads the request's kind, not a node's.
	// The rows are decided by the SQL: a file group adds "n.kind = 'file'" (search/search.go), so a file matches it, and a
	// folder or a shortcut never does; type=folder and type=shortcut set the kind to dir or shortcut instead. Access is
	// unchanged.
	"internal/api/search.go":         3,
	"internal/store/search_index.go": 1,
	// Slice q3 (decision 46). search.go: a content search (in=content) given a kind other than file is refused with
	// invalid_request, before any candidate is read. An input refusal that grants nothing, so it fails closed.
	// store/nodes.go: two comparisons, "n.Kind == KindFile && n.BlobID != """ before the content row is queued, on an insert
	// and on a new version. A folder or a shortcut queues no content row, which is the fail-closed direction (no text is
	// kept for a non-file). Access is nodeAccess and is not changed.
	// store/search_text.go: two, both "n.kind = 'file'" in SQL: the backfill's read of file nodes that queues rows, and the
	// check that counts the rows a file should have. Neither decides access; a folder or shortcut is simply not queued.
	"internal/store/search_text.go": 2,
	// Slice x3 (decision 56). tags.go: tagsEligible compares a node's kind with a file, and the single route, the batch
	// route and the listing (withTags) all call it. It refuses whatever is not a file (a folder, a shortcut), so it fails
	// closed; access is nodeAccess for the single and batch routes, and the listing's own access for withTags. The thumbnail
	// route's size check reads the audio limit for an audio file and adds no kind comparison.
	"internal/api/tags.go": 1,
	// Decision 280 added one in nodes_check.go: the check of kept files answers only for a file, and a folder or a shortcut
	// is left out like a missing node, after nodeAccessByID has run. It fails closed and grants nothing.
	"internal/api/nodes_check.go": 1,
	// The read-only WebDAV mount (decision 236): twelve comparisons, none an access decision. Access is nodeAccessWith
	// in davResolve, the shared grant's reach in davSharedNodes, or folderAccessWith for a space, each of which runs
	// first. davResolve and davWalk refuse a shortcut with not_found, and a file stood in the way of a deeper segment,
	// so a shortcut is never served (fails closed); davSharedNodes and davChildren skip shortcut children the same way.
	// davGet refuses whatever is not a file with 405, so a directory or shortcut fails closed. The rest only shape the
	// answer: a directory's href ends in "/", resourcetype is a collection for a directory, and getcontentlength and
	// getcontenttype are a file's alone.
	"internal/api/dav.go": 12,
	// Playlist import and export (decision 237) added six in playlists_m3u.go, each reviewed. The import's source must
	// be a file: a folder or a shortcut is not_found, the same body as a missing or unreachable one, after nodeAccess has
	// run. A path segment walked through must be a directory: a file or a shortcut mid-path is not_found, the same body as
	// a missing one, so the walk never reveals what an unreachable place holds. A resolved candidate becomes an entry only
	// when it is a file: a folder or a shortcut is skipped as not_found, after reachRoles, so the skip never tells whether
	// an unreachable file exists. The export's target must be a directory, checked before the bytes are written and again
	// inside the write (a file or a shortcut is invalid_request, which grants nothing; the caller needs contributor on it
	// either way, requireNodeRole first). An export entry is written only for a file of the target's space: a folder or a
	// shortcut is left out and counted, after reachRoles. Each fails closed and grants nothing; access is nodeAccess,
	// requireNodeRole and reachRoles, which run first.
	"internal/api/playlists_m3u.go": 6,
}

// TestNodeKindComparisonsAreReviewed fails when a node-kind comparison appears, moves or goes in internal/api or
// internal/store without the count above being updated by a reviewer. It is the mechanical half of the slice p3 review:
// the decisions are in the design record, and this test keeps them from drifting.
func TestNodeKindComparisonsAreReviewed(t *testing.T) {
	parallelUnlessRace(t)
	root := filepath.Join("..", "..")
	got := map[string]int{}
	for _, dir := range []string{"internal/api", "internal/store"} {
		entries, err := os.ReadDir(filepath.Join(root, dir))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			name := e.Name()
			if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
				continue
			}
			b, err := os.ReadFile(filepath.Join(root, dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if n := len(nodeKindSite.FindAllString(string(b), -1)); n > 0 {
				got[dir+"/"+name] = n
			}
		}
	}
	for file, n := range got {
		if reviewedNodeKindSites[file] != n {
			t.Errorf("%s has %d node-kind comparisons, reviewed %d: review each one, then update reviewedNodeKindSites",
				file, n, reviewedNodeKindSites[file])
		}
	}
	for file, n := range reviewedNodeKindSites {
		if got[file] != n {
			t.Errorf("%s has %d node-kind comparisons now, reviewed %d", file, got[file], n)
		}
	}
}
