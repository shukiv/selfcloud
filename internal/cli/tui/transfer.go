// SPDX-License-Identifier: AGPL-3.0-or-later

package tui

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/files"
	"github.com/shukiv/selfcloud/internal/cli/progress"
	"github.com/shukiv/selfcloud/internal/names"
)

// Transfer is one copy between this computer and the drive.
type Transfer struct {
	// Upload copies the local item Local into the drive directory Remote; otherwise the drive item Remote is copied
	// into the local directory Local.
	Upload bool
	// Dir copies a folder with everything in it.
	Dir bool
	// Local is the local item of an upload, or the local directory a download goes in.
	Local string
	// SpaceID is the drive folder; Remote is the drive directory of an upload, or the drive item of a download.
	SpaceID, Remote string
	// Size is a file's size as listed.
	Size int64
	// Move downloads the drive item ID to the local directory and then moves it to the Trash; Local holds the
	// directory and Remote the item, as for a download.
	Move bool
	ID   string
	// Name is the server name of the item a download or move listed; the job fails if the drive names it otherwise.
	Name string
	// GuardID is the node id of the drive item a download reads, for the rename and Trash guards only: a folder
	// pane's download has no ID of its own. GuardSpaceID and GuardPath are where a by-id job's item sits when that
	// is known. The download itself still goes by ID.
	GuardID      string
	GuardSpaceID string
	GuardPath    string
	// Replace makes new versions of taken names (upload) or overwrites local files (download). Rename lets the server
	// take free names (upload).
	Replace, Rename bool
}

// Progress is how far a transfer got.
type Progress struct {
	// Done and Total are bytes; Total is zero until it is known. Moved counts only the bytes this run moved, without
	// what a resumed file already held, and gives the speed.
	Done, Total, Moved int64
	// Files, Failed, Skipped and Renamed count the files copied, failed and left alone, and the names changed.
	Files, Failed, Skipped, Renamed int
	// Name is the name a copied file has where it went, when it is not the one it had.
	Name string
	// VerifiedID and VerifiedETag identify the node and version a move's Fetch verified, set only on success.
	VerifiedID, VerifiedETag string
}

const (
	// speedWindow is how far back the speed and the time left look.
	speedWindow = 5 * time.Second
	// progressEvery is the least time between two progress messages from one job.
	progressEvery = 100 * time.Millisecond
	// messageHold is how long a message stays over the transfer line of a running job.
	messageHold = 3 * time.Second
	// quitWait bounds the wait for a stopped job when quitting.
	quitWait = 5 * time.Second
	// barCells is the width of the progress bar.
	barCells = 12
)

// job is one queued copy of one item.
type job struct {
	id       int
	name     string
	transfer Transfer
	dest     string
	destPane int
	// guardChain holds the node ids from the opened folder of a node place down to and including the item this
	// by-id job copies, so a rename or Trash of a folder above it is refused while the copy runs.
	guardChain []string
}

// runningJob is the job being copied.
type runningJob struct {
	job
	cancel   context.CancelFunc
	progress Progress
	samples  []sample
	stopping bool
}

type sample struct {
	at    time.Time
	moved int64
}

type jobProgressMsg struct {
	id       int
	progress Progress
	at       time.Time
}

type jobDoneMsg struct {
	id       int
	progress Progress
	err      error
	// changed means Fetch could not confirm the same node and version or Trash refused that version.
	changed bool
	// trashErr is a move job's Trash failure after its download verified: the file is here, the drive keeps it too.
	trashErr error
}

type quitTimeoutMsg struct{}

// reporter sends a job's progress to the model as messages, at most every progressEvery. A send never blocks: while
// the model has not read the last message, a newer one is dropped, and the job's end comes as its own message.
func reporter(events chan<- tea.Msg, id int, now func() time.Time) func(Progress) {
	var mu sync.Mutex
	var last time.Time
	return func(p Progress) {
		mu.Lock()
		defer mu.Unlock()
		at := now()
		if !last.IsZero() && at.Sub(last) < progressEvery {
			return
		}
		last = at
		select {
		case events <- jobProgressMsg{id: id, progress: p, at: at}:
		default:
		}
	}
}

func waitEvent(events <-chan tea.Msg) tea.Cmd {
	return func() tea.Msg { return <-events }
}

// say shows a message; over a running job's transfer line it stays for messageHold.
func (m *model) say(text string) {
	m.message = text
	m.messageUntil = m.now().Add(messageHold)
}

// copyKey answers the F5 key: it copies the marked items of the active pane, or the item under the cursor, to the
// other pane's place.
func (m *model) copyKey() tea.Cmd {
	if m.quitting {
		return nil
	}
	src := m.active
	sp, dp := m.panes[src], m.panes[1-src]
	switch {
	case sp.places:
		m.say("Choose a folder first")
		return nil
	case dp.isNode() || sp.isNode() && !dp.local && !dp.places:
		m.say("Copying into a shared folder opened by itself is not available yet")
		return nil
	case sp.local && dp.local:
		m.say("Use your file manager to copy between local folders")
		return nil
	case !sp.local && !dp.local:
		m.say("Copy between drive folders comes in a later version")
		return nil
	case !sp.loaded:
		// The listing is of the place the pane had before: its names may not be in the place it shows now.
		m.say("Wait for this pane to load")
		return nil
	case dp.places || (!dp.local && dp.spaceID == ""):
		m.say("Open a folder in the other pane first")
		return nil
	case !dp.loaded:
		m.say("Wait for the other pane to load")
		return nil
	}
	items := m.selection(src)
	if len(items) == 0 {
		m.say("Choose a file or folder to copy")
		return nil
	}
	if sp.list != "" {
		// A list row has no path: find its folder so the job can carry it for the rename and Trash guards.
		m.say("Finding where it is…")
		return m.locate(locateCopy, items)
	}
	if items = m.notQueued(items, src, false); len(items) == 0 {
		return nil
	}
	conflicts := m.conflicts(items, src)
	if len(conflicts) == 0 {
		return m.queueCopy(items, src, nil, false, false, false, copyGuard{})
	}
	m.dlg = m.conflictDialog(items, conflicts, src, false, copyGuard{})
	return nil
}

// moveKey answers F6 or m: it moves the marked items of the active pane, or the item under the cursor, to the other
// pane's place. A drive item goes to the server's own move; a drive item downloaded to this computer is verified and
// only then moved to the Trash.
func (m *model) moveKey() tea.Cmd {
	if m.quitting {
		return nil
	}
	src := m.active
	sp, dp := m.panes[src], m.panes[1-src]
	switch {
	case sp.places:
		m.say("Choose a folder first")
		return nil
	case sp.isNode() || dp.isNode():
		m.say("Moving with a shared folder opened by itself is not available yet")
		return nil
	case sp.list != "":
		m.say("Go to its folder first: press Enter")
		return nil
	case sp.local && !dp.local:
		m.say("The TUI does not delete local files: use F5 to copy")
		return nil
	case sp.local && dp.local:
		m.say("Use your file manager to move between local folders")
		return nil
	case !sp.loaded:
		m.say("Wait for this pane to load")
		return nil
	case dp.places || (!dp.local && dp.spaceID == ""):
		m.say("Open a folder in the other pane first")
		return nil
	case !dp.loaded:
		m.say("Wait for the other pane to load")
		return nil
	case !sp.local && !dp.local && sp.spaceID == dp.spaceID && sp.path == dp.path:
		m.say("Choose another folder in the other pane")
		return nil
	}
	items := m.selection(src)
	if len(items) == 0 {
		m.say("Choose a file or folder to move")
		return nil
	}
	if !sp.local && !dp.local {
		if why := m.copying(items); why != "" {
			m.say(why)
			return nil
		}
		conflicts := m.conflicts(items, src)
		if len(conflicts) == 0 {
			return m.moveDrive(items, src, nil, files.ConflictFail)
		}
		m.dlg = m.conflictDialog(items, conflicts, src, true, copyGuard{})
		return nil
	}
	// Drive to local: the queue F5 fills, with each job marked as a move. An item already queued for a move is
	// dropped first, so notQueued says so; a copy that touches the item is refused before this.
	if items = m.notQueued(items, src, true); len(items) == 0 {
		return nil
	}
	if why := m.copying(items); why != "" {
		m.say(why)
		return nil
	}
	conflicts := m.conflicts(items, src)
	if len(conflicts) == 0 {
		return m.queueCopy(items, src, nil, false, false, true, copyGuard{})
	}
	m.dlg = m.conflictDialog(items, conflicts, src, true, copyGuard{})
	return nil
}

// moveDrive moves the items into the other drive pane's folder with the server's own move, one after another, and
// stops at the first error. Conflicting items named in choice take the policy on; every other item refuses a taken
// name. The server moves between folders of one account itself, so no copy and no delete is ever made here.
func (m *model) moveDrive(items []Item, src int, choice map[string]bool, on files.Conflict) tea.Cmd {
	ctx, drive := m.ctx, m.drive
	destPane := 1 - src
	srcAt, dstAt := m.panes[src].location(), m.panes[destPane].location()
	dest := placeLabel(m.panes[destPane])
	spaceID, dir := m.panes[destPane].spaceID, m.panes[destPane].path
	return func() tea.Msg {
		done := organiseDone{pane: src, at: srcAt, reloadDest: true, destPane: destPane, destAt: dstAt}
		for i, item := range items {
			policy := files.ConflictFail
			if choice[item.Name] {
				policy = on
			}
			if err := drive.Move(ctx, item.ID, spaceID, dir, policy); err != nil {
				done.text = fmt.Sprintf("Moved %d of %d: %s", i, len(items), safeError(err))
				done.reload, done.reloadDest = i > 0, i > 0
				return done
			}
		}
		done.text = "Moved " + countText(len(items), "item") + " to " + dest
		done.reload, done.unmark = true, true
		return done
	}
}

// selection is what F5 copies: the marked items still in the pane's listing, or the item under the cursor.
func (m model) selection(index int) []Item {
	p := m.panes[index]
	var out []Item
	for _, item := range p.items {
		if p.marks[item.Name] {
			out = append(out, item)
		}
	}
	if len(out) > 0 {
		return out
	}
	rows := m.rows(p)
	if p.cursor >= 0 && p.cursor < len(rows) && !rows[p.cursor].parent {
		return []Item{rows[p.cursor].item}
	}
	return nil
}

// conflicts returns the items whose names are taken at the destination: in the drive pane's listing, compared as the
// server compares names, or on the local disk.
func (m model) conflicts(items []Item, src int) []Item {
	dp := m.panes[1-src]
	var out []Item
	if dp.local {
		for _, item := range items {
			// The name get writes under; one get refuses is not written, so it takes no name.
			name, err := files.LocalName(item.Name)
			if err != nil {
				continue
			}
			exists, err := m.local.Exists(filepath.Join(dp.path, name))
			if exists || err != nil {
				out = append(out, item)
			}
		}
		return out
	}
	taken := map[string]bool{}
	for _, item := range dp.items {
		taken[nameKey(item.Name)] = true
	}
	for _, item := range items {
		if taken[nameKey(item.Name)] {
			out = append(out, item)
		}
	}
	return out
}

// nameKey is the key the server compares names by, or the name itself when the server would refuse it.
func nameKey(name string) string {
	if _, key, err := names.Clean(name); err == nil {
		return key
	}
	return name
}

// transferOf is the copy of one item of the pane src to the other pane's place, with no conflict choice. A move is a
// download that also carries the item's id, for the Trash after it is verified.
func (m model) transferOf(item Item, src int, move bool) Transfer {
	sp, dp := m.panes[src], m.panes[1-src]
	t := Transfer{Upload: sp.local, Dir: item.Dir, Size: item.Size, Move: move}
	switch {
	case sp.local:
		t.Local, t.SpaceID, t.Remote = filepath.Join(sp.path, item.Name), dp.spaceID, dp.path
	case sp.isNode():
		// A node place's row has no path here: the copy reads the item by its node id, guarded by its whole chain.
		t.ID, t.Local = item.ID, dp.path
	case sp.list != "":
		// A list row has no path here: the copy reads the item by its node id.
		t.ID, t.Local = item.ID, dp.path
	default:
		t.SpaceID, t.Remote, t.Local = sp.spaceID, path.Join(sp.path, item.Name), dp.path
	}
	if !sp.local {
		t.GuardID, t.Name = item.ID, item.Name
	}
	if move {
		t.ID = item.ID
	}
	return t
}

// copyGuard is where a list row sits when it is copied: the space and the folder its name is in. A job queued from a
// list carries them so a rename or Trash of the item, or of a folder above it, is refused while the copy runs.
type copyGuard struct {
	spaceID, parentPath string
}

// sameCopy reports whether two transfers copy or move the same item to the same place, whatever their conflict choice.
func sameCopy(a, b Transfer) bool {
	if a.ID != "" || b.ID != "" {
		// A drive item is the node, not a path: a list row's copy has no path at all.
		return a.Move == b.Move && a.Upload == b.Upload && a.Local == b.Local && a.ID == b.ID
	}
	return a.Move == b.Move && a.Upload == b.Upload && a.Local == b.Local && a.SpaceID == b.SpaceID && a.Remote == b.Remote
}

// notQueued drops the items whose copy (or move) to the same place is already queued or running, and says so.
func (m *model) notQueued(items []Item, src int, move bool) []Item {
	var queued []job
	if m.busy {
		queued = append(queued, m.running.job)
	}
	queued = append(queued, m.queue...)
	var out, dropped []Item
	for _, item := range items {
		t := m.transferOf(item, src, move)
		found := false
		for _, j := range queued {
			if sameCopy(j.transfer, t) {
				found = true
				break
			}
		}
		if found {
			dropped = append(dropped, item)
		} else {
			out = append(out, item)
		}
	}
	switch {
	case len(dropped) == 1:
		m.say("Already in the queue: " + displayName(dropped[0].Name, dropped[0].Dir, 40))
	case len(dropped) > 1:
		m.say(fmt.Sprintf("%d items already in the queue", len(dropped)))
	}
	return out
}

// queueCopy queues one job for each item, clears the pane's marks and starts the queue. The conflict choice, replace
// or rename, applies only to the items named in choice; every other item copies with no choice, so a name taken
// meanwhile ends as a conflict rather than being replaced. A move is the same queue, marked so its job downloads,
// verifies and then moves the item to the Trash.
func (m *model) queueCopy(items []Item, src int, choice map[string]bool, replace, rename, move bool, guard copyGuard) tea.Cmd {
	dest := placeLabel(m.panes[1-src])
	queue := append([]job(nil), m.queue...)
	for _, item := range items {
		t := m.transferOf(item, src, move)
		if t.ID != "" && guard.parentPath != "" {
			t.GuardSpaceID, t.GuardPath = guard.spaceID, path.Join(guard.parentPath, item.Name)
		}
		if choice[item.Name] {
			t.Replace, t.Rename = replace, rename && t.Upload
		}
		m.jobSerial++
		j := job{id: m.jobSerial, name: item.Name, transfer: t, dest: dest, destPane: 1 - src}
		if m.panes[src].isNode() {
			j.guardChain = m.panes[src].nodeChain(item.ID)
		}
		queue = append(queue, j)
	}
	m.queue = queue
	m.panes[src].marks = map[string]bool{}
	return m.startNext()
}

// placeLabel names a pane's place in the transfer line: its last folder, with a slash.
func placeLabel(p pane) string {
	if p.local {
		base := filepath.Base(p.path)
		if base == string(filepath.Separator) || base == "." {
			return p.path
		}
		return base + "/"
	}
	if p.path == "/" {
		name := p.spaceName
		if name == "" {
			name = "My files"
		}
		return name + "/"
	}
	return path.Base(p.path) + "/"
}

// startNext starts the next queued job when none runs. The job runs in its own command; its progress comes back as
// messages on the model's event channel, and its end as the command's message.
func (m *model) startNext() tea.Cmd {
	if m.busy || m.quitting || len(m.queue) == 0 {
		return nil
	}
	j := m.queue[0]
	m.queue = append([]job(nil), m.queue[1:]...)
	ctx, cancel := context.WithCancel(m.ctx)
	m.busy = true
	m.running = runningJob{job: j, cancel: cancel}
	d, t, report := m.drive, j.transfer, reporter(m.events, j.id, m.now)
	run := func() tea.Msg {
		defer cancel()
		if t.Move {
			p, err := d.Fetch(ctx, t, report)
			if err != nil {
				if errors.Is(err, errChangedOnDrive) {
					return jobDoneMsg{id: j.id, progress: p, changed: true}
				}
				return jobDoneMsg{id: j.id, progress: p, err: err}
			}
			if ctx.Err() != nil {
				return jobDoneMsg{id: j.id, progress: p, err: ctx.Err()}
			}
			if p.VerifiedID != t.ID || strings.TrimSpace(p.VerifiedETag) == "" {
				return jobDoneMsg{id: j.id, progress: p, changed: true}
			}
			// A folder's ETag guards the folder itself. Its children were last checked by Fetch.
			if terr := d.Trash(ctx, t.ID, p.VerifiedETag); terr != nil {
				var ae *client.APIError
				if errors.As(terr, &ae) && ae.Status == http.StatusPreconditionFailed {
					return jobDoneMsg{id: j.id, progress: p, changed: true}
				}
				return jobDoneMsg{id: j.id, progress: p, trashErr: terr}
			}
			return jobDoneMsg{id: j.id, progress: p}
		}
		p, err := d.Copy(ctx, t, report)
		return jobDoneMsg{id: j.id, progress: p, err: err}
	}
	if m.listening {
		return run
	}
	m.listening = true
	return tea.Batch(run, waitEvent(m.events))
}

func (m *model) jobProgress(msg jobProgressMsg) tea.Cmd {
	m.listening = false
	if m.busy && msg.id == m.running.id {
		r := &m.running
		r.progress = msg.progress
		r.samples = append(append([]sample(nil), r.samples...), sample{at: msg.at, moved: msg.progress.Moved})
		for len(r.samples) > 2 && msg.at.Sub(r.samples[1].at) >= speedWindow {
			r.samples = r.samples[1:]
		}
	}
	if !m.busy {
		return nil
	}
	m.listening = true
	return waitEvent(m.events)
}

func (m *model) jobDone(msg jobDoneMsg) (tea.Model, tea.Cmd) {
	if !m.busy || msg.id != m.running.id {
		return *m, nil
	}
	r := m.running
	m.busy = false
	r.cancel()
	if m.quitting {
		return m.exit()
	}
	if msg.progress.Done < r.progress.Done {
		msg.progress.Done = r.progress.Done
	}
	if msg.progress.Total == 0 {
		msg.progress.Total = r.progress.Total
	}
	m.say(outcomeText(r, msg))
	return *m, tea.Batch(m.reloadDestination(r.job), m.reloadMoveSource(r.job), m.startNext())
}

// reloadDestination lists the destination pane again when it still shows the place the job copied to.
func (m *model) reloadDestination(j job) tea.Cmd {
	p := m.panes[j.destPane]
	if p.places {
		return nil
	}
	t := j.transfer
	if (t.Upload && !p.local && p.spaceID == t.SpaceID && p.path == t.Remote) || (!t.Upload && p.local && p.path == t.Local) {
		return m.requestList(j.destPane)
	}
	return nil
}

// reloadMoveSource lists a move job's source pane again when it still shows the folder the item came from.
func (m *model) reloadMoveSource(j job) tea.Cmd {
	if !j.transfer.Move {
		return nil
	}
	index := 1 - j.destPane
	p := m.panes[index]
	if p.local || p.places {
		return nil
	}
	if p.spaceID == j.transfer.SpaceID && p.path == path.Dir(j.transfer.Remote) {
		return m.requestList(index)
	}
	return nil
}

// stopKey is x: stop the running job. Its upload record or part file is kept, so copying it again resumes.
func (m *model) stopKey() {
	if !m.busy {
		m.say("No copy is running")
		return
	}
	if !m.running.stopping {
		m.running.stopping = true
		m.running.cancel()
	}
}

// stopAndQuit stops the running job, drops the queue and quits once the job has stopped, or after quitWait.
func (m *model) stopAndQuit() (tea.Model, tea.Cmd) {
	m.dlg = dialog{}
	m.queue = nil
	if !m.busy {
		return m.exit()
	}
	m.quitting = true
	m.running.stopping = true
	m.running.cancel()
	return *m, tea.Tick(quitWait, func(time.Time) tea.Msg { return quitTimeoutMsg{} })
}

func (m *model) exit() (tea.Model, tea.Cmd) {
	m.quit = true
	m.cancel()
	return *m, tea.Quit
}

func percent(p Progress) (int, bool) {
	if p.Total <= 0 {
		return 0, false
	}
	return int(min(p.Done, p.Total) * 100 / p.Total), true
}

// displayName is an item's name ready to draw: sanitized, a folder with a slash, at most width cells, keeping the
// extension.
func displayName(name string, dir bool, width int) string {
	name = progress.Sanitize(name)
	if dir {
		name += "/"
	}
	return truncateName(name, width)
}

func outcomeText(r runningJob, msg jobDoneMsg) string {
	name := displayName(r.name, r.transfer.Dir, 40)
	dest := displayName(r.dest, false, 30)
	p := msg.progress
	// The result decides: a job that ended well while x was pressed was copied, not stopped.
	switch {
	case msg.err != nil && (r.stopping || errors.Is(msg.err, context.Canceled)):
		if pct, ok := percent(p); ok && pct < 100 {
			return fmt.Sprintf("Stopped %s · Copy it again to resume at %d%%", name, pct)
		}
		return fmt.Sprintf("Stopped %s · Copy it again to resume", name)
	case msg.err != nil:
		text := fmt.Sprintf("Could not copy %s: %s", name, safeError(msg.err))
		if r.transfer.Move {
			text += " It stays on the drive."
		}
		return text
	}
	if msg.changed {
		return fmt.Sprintf("%s changed on the drive during the move, so it stays on the drive", name)
	}
	if msg.trashErr != nil {
		return fmt.Sprintf("Copied %s to %s, but it stays on the drive: %s", name, dest, safeError(msg.trashErr))
	}
	if r.transfer.Move {
		return fmt.Sprintf("Moved %s to %s", name, dest)
	}
	var text string
	switch {
	case r.transfer.Dir:
		text = fmt.Sprintf("Copied %s → %s", countText(p.Files, "file"), dest)
	case p.Name != "":
		text = fmt.Sprintf("Copied %s → %s", displayName(p.Name, false, 40), dest)
	default:
		text = fmt.Sprintf("Copied %s → %s", name, dest)
	}
	if p.Failed > 0 {
		text += fmt.Sprintf(" · %d failed", p.Failed)
	}
	if p.Skipped > 0 {
		text += fmt.Sprintf(" · %d skipped", p.Skipped)
	}
	if p.Renamed > 0 {
		text += " · " + countText(p.Renamed, "name") + " changed"
	}
	return text
}

func countText(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// speed is the transfer's rate over the last speedWindow, once a second of it is known.
func (r runningJob) speed() (float64, bool) {
	if len(r.samples) < 2 {
		return 0, false
	}
	first, last := r.samples[0], r.samples[len(r.samples)-1]
	seconds := last.at.Sub(first.at).Seconds()
	if seconds < 1 || last.moved < first.moved {
		return 0, false
	}
	return float64(last.moved-first.moved) / seconds, true
}

func etaText(seconds float64) string {
	switch {
	case seconds < 60:
		return fmt.Sprintf("~%d s", max(1, int(seconds+0.5)))
	case seconds < 3600:
		return fmt.Sprintf("~%d min", int(seconds/60+0.5))
	}
	return fmt.Sprintf("~%d h", int(seconds/3600+0.5))
}

const statusBackground = "#142338"

// statusRow is the row above the key bar: a message, or the running job's transfer line.
func (m model) statusRow(width int) string {
	if m.busy && m.running.stopping {
		return statusLine("Stopping "+displayName(m.running.name, m.running.transfer.Dir, 40)+"…", width)
	}
	if m.busy && (m.message == "" || !m.now().Before(m.messageUntil)) {
		return m.transferLine(width)
	}
	return statusLine(progress.Sanitize(m.message), width)
}

// transferLine is the running job: name, destination, bar, percent, bytes, speed, time left and queue. Under 80
// columns it keeps the name, bar, percent and speed.
func (m model) transferLine(width int) string {
	r := m.running
	compact := width < 80
	p := r.progress
	pct, known := percent(p)
	filled := 0
	pctText := "…"
	if known {
		filled = pct * barCells / 100
		pctText = fmt.Sprintf("%d%%", pct)
	}
	var tail []string
	if !compact && p.Total > 0 {
		tail = append(tail, progress.FormatBytes(p.Done)+" of "+progress.FormatBytes(p.Total))
	}
	speed, speedKnown := r.speed()
	if speedKnown {
		tail = append(tail, progress.FormatRate(speed))
	}
	if !compact {
		var last []string
		if speedKnown && speed > 0 && known && p.Done < p.Total {
			last = append(last, etaText(float64(p.Total-p.Done)/speed))
		}
		if len(m.queue) > 0 {
			last = append(last, fmt.Sprintf("%d queued", len(m.queue)))
		}
		if len(last) > 0 {
			tail = append(tail, strings.Join(last, " · "))
		}
	}
	tailText := ""
	if len(tail) > 0 {
		tailText = "  " + strings.Join(tail, "  ")
	}
	dest := ""
	if !compact {
		dest = " → " + displayName(r.dest, false, 24)
	}
	fixed := lipgloss.Width("▶ " + dest + " " + strings.Repeat(" ", barCells) + " " + pctText + tailText)
	name := displayName(r.name, r.transfer.Dir, max(4, width-fixed))
	plain := "▶ " + name + dest + " " + strings.Repeat("█", filled) + strings.Repeat("░", barCells-filled) + " " +
		pctText + tailText
	if lipgloss.Width(plain) > width {
		return statusLine(plain, width)
	}
	seg := func(text, color string, bold bool) string { return colorStyle(text, color, statusBackground, bold) }
	line := seg("▶ ", "#69efbb", true) + seg(name+dest+" ", "#e5edf7", false) +
		seg(strings.Repeat("█", filled), "#69efbb", false) + seg(strings.Repeat("░", barCells-filled), "#33455e", false) +
		seg(" ", "#e5edf7", false) + seg(pctText, "#69efbb", true) + seg(tailText, "#e5edf7", false)
	return line + seg(strings.Repeat(" ", width-lipgloss.Width(plain)), "#e5edf7", false)
}
