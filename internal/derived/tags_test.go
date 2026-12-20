// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"bytes"
	"encoding/binary"
	"os"
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/id"
	"github.com/shukiv/selfcloud/internal/store"
)

// audioBytes reads a test file of the audio reader (internal/audio/testdata, ffmpeg made).
func audioBytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("../audio/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// tagsPool is a pool on the fixture's store with the audio source limit set to max.
func (f *fixture) tagsPool(max int64) *Pool {
	return f.newPool(func(o *Options) { o.AudioMaxSourceBytes = max })
}

// putNode makes a file node of blobID in a new folder of accountID, so a test can read the tags as the routes do, by node.
func (f *fixture) putNode(accountID, blobID string) string {
	f.t.Helper()
	now := store.Now()
	fo := &store.Folder{ID: id.New("fld"), AccountID: accountID, Name: "Music", NameKey: "music", CreatedAt: now, UpdatedAt: now}
	if err := f.st.Write(f.ctx, func(tx *store.Tx) error { return tx.InsertFolder(f.ctx, fo, "usr_test") }); err != nil {
		f.t.Fatal(err)
	}
	root, err := f.st.RootNode(f.ctx, accountID, fo.ID)
	if err != nil {
		f.t.Fatal(err)
	}
	n := &store.Node{ID: id.New("nod"), AccountID: accountID, FolderID: fo.ID, ParentID: root.ID, Name: "song.flac",
		NameKey: "song.flac", Kind: store.KindFile, BlobID: blobID, Size: 1, CreatedAt: now, ModifiedAt: now,
		CreatedBy: "usr_test", ModifiedBy: "usr_test", OwnerID: "usr_test"}
	if err := f.st.Write(f.ctx, func(tx *store.Tx) error { return tx.InsertNodeNoIndex(f.ctx, n) }); err != nil {
		f.t.Fatal(err)
	}
	return n.ID
}

// tagsState returns the tags row of a blob under a pool's converter, as the pool stored it.
func (f *fixture) tagsState(p *Pool, accountID, blobID string) *store.Derived {
	f.t.Helper()
	d, err := f.cache.Lookup(f.ctx, accountID, blobID, KindTags, p.TagsConverter())
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

func TestTagsReadMarksTheRowReady(t *testing.T) {
	f := newFixture(t, 8)
	p := f.tagsPool(1 << 30)
	bl := f.putBlob(f.acc, audioBytes(t, "tag.flac"))

	ans, err := p.RequestTags(f.ctx, f.acc, bl, nil)
	if err != nil || ans.State != "pending" {
		t.Fatalf("first request: %+v %v, want pending", ans, err)
	}
	f.runOn(p)
	if d := f.tagsState(p, f.acc, bl); d == nil || d.State != "ready" {
		t.Fatalf("after the read: %+v, want ready", d)
	}
	// A ready read answers ready and queues nothing: it has no file to check, and its values are in the table.
	ans, err = p.RequestTags(f.ctx, f.acc, bl, nil)
	if err != nil || ans.State != "ready" || p.queuedJobs() != 0 {
		t.Fatalf("second request: %+v %v, queued %d; want ready, nothing queued", ans, err, p.queuedJobs())
	}
}

// While a file waits for its read under the current reader, the previous reader's values are served and a new read is
// queued; once the new read is done, its values are served (the values of a deploy do not vanish until the re-read).
func TestPreviousTagsAreServedWhileANewReadIsQueued(t *testing.T) {
	f := newFixture(t, 8)
	p := f.tagsPool(1 << 30)
	bl := f.putBlob(f.acc, audioBytes(t, "tag.flac"))
	nod := f.putNode(f.acc, bl)
	if err := f.st.Write(f.ctx, func(tx *store.Tx) error {
		if _, err := tx.InsertDerivedPending(f.ctx, &store.Derived{ID: "drv_previous", AccountID: f.acc, BlobID: bl, Kind: KindTags,
			Converter: "tags-go-1+old", CreatedAt: f.clock}); err != nil {
			return err
		}
		if _, err := tx.CompleteDerived(f.ctx, f.acc, "drv_previous", 0, "", f.clock); err != nil {
			return err
		}
		return tx.UpsertAudioTags(f.ctx, f.acc, bl, store.AudioTags{Title: "Previous title"})
	}); err != nil {
		t.Fatal(err)
	}
	served := func() store.AudioTags {
		t.Helper()
		vals, err := f.st.AudioTagsFor(f.ctx, f.acc, []string{nod}, p.TagsConverter())
		if err != nil {
			t.Fatal(err)
		}
		return vals[nod]
	}
	if got := served(); got.Title != "Previous title" || !got.Stale || got.HasLyrics {
		t.Fatalf("before the new read: %+v, want the previous title, stale, no lyrics", got)
	}
	ans, err := p.RequestTags(f.ctx, f.acc, bl, nil)
	if err != nil || ans.State != store.DerivedPending || p.queuedJobs() != 1 {
		t.Fatalf("request: %+v %v queued=%d, want pending and one read queued", ans, err, p.queuedJobs())
	}
	f.runOn(p)
	if d := f.tagsState(p, f.acc, bl); d == nil || d.State != store.DerivedReady {
		t.Fatalf("new read: %+v", d)
	}
	if got := served(); got.Title != "Flac Title" || got.Stale {
		t.Fatalf("after the new read: %+v, want the file's own title, not stale", got)
	}
}

// flacWithComments is a FLAC stream with no audio: STREAMINFO for one second at 44.1 kHz, then a Vorbis comment block with
// the given NAME=value entries.
func flacWithComments(entries ...string) []byte {
	info := make([]byte, 34)
	info[10], info[11], info[12] = 0x0A, 0xC4, 0x40 // 44100 Hz
	binary.BigEndian.PutUint32(info[14:18], 44100)
	block := binary.LittleEndian.AppendUint32(nil, 0)
	block = binary.LittleEndian.AppendUint32(block, uint32(len(entries)))
	for _, e := range entries {
		block = binary.LittleEndian.AppendUint32(block, uint32(len(e)))
		block = append(block, e...)
	}
	b := append([]byte("fLaC\x00\x00\x00\x22"), info...)
	b = append(b, 0x84, byte(len(block)>>16), byte(len(block)>>8), byte(len(block)))
	return append(b, block...)
}

// Lyrics whose JSON would pass the child's output cap (32 KiB of "<", each escaped to six bytes) are left out: the read
// is ready and keeps the other values, rather than failing whole.
func TestLyricsOverTheOutputCapAreLeftOut(t *testing.T) {
	f := newFixture(t, 8)
	p := f.tagsPool(1 << 30)
	bl := f.putBlob(f.acc, flacWithComments("TITLE=Kept", "LYRICS="+strings.Repeat("<", 32<<10)))
	nod := f.putNode(f.acc, bl)
	if _, err := p.RequestTags(f.ctx, f.acc, bl, nil); err != nil {
		t.Fatal(err)
	}
	f.runOn(p)
	if d := f.tagsState(p, f.acc, bl); d == nil || d.State != store.DerivedReady {
		t.Fatalf("the read: %+v, want ready", d)
	}
	vals, err := f.st.AudioTagsFor(f.ctx, f.acc, []string{nod}, p.TagsConverter())
	if got := vals[nod]; err != nil || got.Title != "Kept" || got.HasLyrics {
		t.Fatalf("values: %+v %v, want the title and no lyrics", got, err)
	}
}

func TestTagsOverTheAudioLimitAreRefused(t *testing.T) {
	f := newFixture(t, 8)
	p := f.tagsPool(100) // the fixture is a few kilobytes
	bl := f.putBlob(f.acc, audioBytes(t, "tag.flac"))
	if _, err := p.RequestTags(f.ctx, f.acc, bl, nil); err != nil {
		t.Fatal(err)
	}
	f.runOn(p)
	d := f.tagsState(p, f.acc, bl)
	if d == nil || d.State != "failed" || d.Error != msgSourceSize || !d.RetryAt.IsZero() {
		t.Fatalf("over the limit: %+v, want a sticky failure with the size message", d)
	}
}

func TestTagsOfNotAudioAreRefusedStickily(t *testing.T) {
	f := newFixture(t, 8)
	p := f.tagsPool(1 << 30)
	bl := f.putBlob(f.acc, []byte(strings.Repeat("plain text, not audio. ", 200)))
	if _, err := p.RequestTags(f.ctx, f.acc, bl, nil); err != nil {
		t.Fatal(err)
	}
	f.runOn(p)
	d := f.tagsState(p, f.acc, bl)
	if d == nil || d.State != "failed" || d.Error != msgNotAudio || !d.RetryAt.IsZero() {
		t.Fatalf("not audio: %+v, want a sticky failure with the not-audio message", d)
	}
}

func TestTagsCorruptFileIsRefusedStickily(t *testing.T) {
	f := newFixture(t, 8)
	p := f.tagsPool(1 << 30)
	// A FLAC whose STREAMINFO block is too short: the reader refuses the header.
	bad := []byte("fLaC\x80\x00\x00\x10" + strings.Repeat("\x00", 16))
	bl := f.putBlob(f.acc, bad)
	if _, err := p.RequestTags(f.ctx, f.acc, bl, nil); err != nil {
		t.Fatal(err)
	}
	f.runOn(p)
	d := f.tagsState(p, f.acc, bl)
	if d == nil || d.State != "failed" || d.Error != msgTagsCorrupt {
		t.Fatalf("corrupt header: %+v, want the corrupt-tags message", d)
	}
}

// A duration out of range is given up, and the title and artist are kept: a bad length is not a bad title.
func TestCheckedTagsKeepsTextWhenDurationIsBad(t *testing.T) {
	for _, in := range []string{`{"title":"Keep","artist":"Me","duration_ms":-1}`, `{"title":"Keep","artist":"Me","duration_ms":604800001}`} {
		got, ok := checkedTags([]byte(in))
		if !ok {
			t.Fatalf("%s was refused; the title and artist should be kept", in)
		}
		if got.Title != "Keep" || got.Artist != "Me" || got.DurationMS != 0 {
			t.Fatalf("%s gave %+v, want the title and artist with duration 0", in, got)
		}
	}
}

// The child is given a small input cap in tags mode. The file is read by seeking, so the cap is for a stdin that cannot
// seek, and it must not be the audio file's own size limit.
func TestTagsModeIsGivenASmallInputCap(t *testing.T) {
	p := &Pool{o: Options{MaxPixels: 1, MemoryBytes: 1, CPUSeconds: 1, AudioMaxSourceBytes: 100 << 30}}
	args := tagsArgs(p.o)
	want := "-max-input=1048576"
	found := false
	for _, a := range args {
		if a == want {
			found = true
		}
		if strings.HasPrefix(a, "-max-input=") && a != want {
			t.Fatalf("tags mode passes %s, want %s", a, want)
		}
	}
	if !found {
		t.Fatalf("tags mode args %v have no %s", args, want)
	}
}

// A raised audio limit makes new thumbnail rows: an audio file refused under the old limit is not kept for the new one.
func TestThumbConverterKeyIncludesTheAudioLimit(t *testing.T) {
	base := Options{MaxPixels: 1, MaxSourceBytes: 5, MemoryBytes: 1, CPUSeconds: 1, MaxOutputBytes: 1, AudioMaxSourceBytes: 10}
	raised := base
	raised.AudioMaxSourceBytes = 20
	if converterFor(base) == converterFor(raised) {
		t.Fatal("raising the audio source limit kept the same converter key: refusals under the old limit would be served")
	}
}

func TestImageConverterKeyStaysAtItsPreviousValue(t *testing.T) {
	base := Options{MaxPixels: 50_000_000, MaxSourceBytes: 50 << 20, AudioMaxSourceBytes: 100 << 30,
		MemoryBytes: 1 << 30, CPUSeconds: 30, MaxOutputBytes: 16 << 20}
	if got, want := converterFor(base), "thumb-go-2+bcb6529e4c1c"; got != want {
		t.Fatalf("image converter key %q, want unchanged key %q", got, want)
	}
}

func TestVideoConverterKeyIncludesHEVCButNotNetworkNamespace(t *testing.T) {
	base := Options{FFmpegVersion: "ffmpeg 7.1.5", MaxPixels: 50_000_000, VideoMaxSourceBytes: 100 << 30, VideoMemoryBytes: 1 << 30, VideoCPUSeconds: 30, MaxOutputBytes: 16 << 20}
	withoutHEVC := videoConverterFor(base)
	withHEVC := base
	withHEVC.HEVC = true
	if withoutHEVC == videoConverterFor(withHEVC) {
		t.Fatal("video converter key does not include HEVC")
	}
	withNetNS := base
	withNetNS.VideoNetNS = true
	if withoutHEVC != videoConverterFor(withNetNS) {
		t.Fatal("video converter key includes network namespace choice")
	}
}

func TestCheckedTagsRefusesWhatTheChildMustNotSend(t *testing.T) {
	good := `{"title":"Song","artist":"A","album":"B","duration_ms":1000}`
	if _, ok := checkedTags([]byte(good)); !ok {
		t.Fatalf("a good output was refused: %s", good)
	}
	bad := map[string]string{
		"not json":          `{`,
		"unknown field":     `{"title":"x","cover":"yes"}`,
		"trailing value":    `{"title":"x"} {"title":"y"}`,
		"control character": `{"title":"a\u0007b"}`,
		"bidi override":     `{"title":"a‮b"}`,
		"newline":           `{"artist":"a\nb"}`,
		"over the length":   `{"album":"` + strings.Repeat("a", 257) + `"}`,
	}
	for name, in := range bad {
		if _, ok := checkedTags([]byte(in)); ok {
			t.Errorf("%s: %s was accepted", name, in)
		}
	}
	// The zero-width joiner is kept: Arabic and Persian need it.
	if _, ok := checkedTags([]byte(`{"title":"a` + "‍" + `b"}`)); !ok {
		t.Error("a zero-width joiner was refused")
	}
}

// The newer values are checked as the reader leaves them: lyrics keep line breaks and zero-width joiners and nothing else
// of the control and format characters; genres, numbers and the year stay in their ranges. One bad value refuses the read.
func TestCheckedTagsChecksTheNewerValues(t *testing.T) {
	good := `{"album_artist":"V","genres":["Rock","Jazz"],"track":3,"track_total":12,"disc":1,"disc_total":2,"year":2024,` +
		`"lyrics":"<script>x</script>\nزن\u200cها\n\nend\u200d"}`
	got, ok := checkedTags([]byte(good))
	if !ok || got.Lyrics != "<script>x</script>\nزن\u200cها\n\nend\u200d" || got.Track != 3 || len(got.Genres) != 2 {
		t.Fatalf("a good output: %+v %v", got, ok)
	}
	if _, ok := checkedTags([]byte(`{"lyrics":"` + strings.Repeat("a", 32768) + `"}`)); !ok {
		t.Error("lyrics of exactly 32 KiB were refused")
	}
	bad := map[string]string{
		"lyrics with CR":           `{"lyrics":"a\rb"}`,
		"lyrics with a tab":        `{"lyrics":"a\tb"}`,
		"lyrics with NUL":          `{"lyrics":"a\u0000b"}`,
		"lyrics with bidi":         `{"lyrics":"a\u202eb"}`,
		"lyrics over 32 KiB":       `{"lyrics":"` + strings.Repeat("a", 32769) + `"}`,
		"five genres":              `{"genres":["a","b","c","d","e"]}`,
		"empty genre":              `{"genres":[""]}`,
		"long genre":               `{"genres":["` + strings.Repeat("g", 65) + `"]}`,
		"genre with a newline":     `{"genres":["a\nb"]}`,
		"album artist newline":     `{"album_artist":"a\nb"}`,
		"track over 9999":          `{"track":10000}`,
		"negative disc total":      `{"disc_total":-1}`,
		"three-digit year":         `{"year":999}`,
		"five-digit year":          `{"year":10000}`,
		"genres of the wrong type": `{"genres":"Rock"}`,
	}
	for name, in := range bad {
		if _, ok := checkedTags([]byte(in)); ok {
			t.Errorf("%s: %.60s was accepted", name, in)
		}
	}
}

func TestLimitWriterCutsAtTheLimit(t *testing.T) {
	var buf bytes.Buffer
	w := &limitWriter{w: &buf, max: 10}
	for i := 0; i < 5; i++ {
		if n, err := w.Write(bytes.Repeat([]byte{'x'}, 4)); n != 4 || err != nil {
			t.Fatalf("write %d: %d %v", i, n, err)
		}
	}
	// One byte past the limit is kept, so the caller can tell the output was over it.
	if buf.Len() != 11 {
		t.Fatalf("kept %d bytes, want 11", buf.Len())
	}
}

// The store serves another tags reader's ready values as stale by their converter prefix (store's tagsReaders, "tags-go-").
func TestTagsVersionKeepsTheStoresReaderPrefix(t *testing.T) {
	if !strings.HasPrefix(TagsVersion, "tags-go-") {
		t.Fatalf("TagsVersion %q: the store's stale fallback (tagsReaders in internal/store/audio_tags.go) needs the tags-go- prefix", TagsVersion)
	}
}
