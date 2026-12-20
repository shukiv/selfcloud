// SPDX-License-Identifier: AGPL-3.0-or-later

package files

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// These tests pin what single-file put and get print, byte for byte once the parts that change from run to run (ids,
// temporary paths, the server's address and times) are written as placeholders, so a refactor that shares their code
// with the terminal interface cannot change it.

var (
	pinIDs   = regexp.MustCompile(`\b(nod|upl|fld|acc|key)_[0-9a-z]{26}\b`)
	pinTimes = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d:\d\d)`)
	pinETags = regexp.MustCompile(`"etag": "(?:[^"\\]|\\.)*"`)
)

// pinText writes a command's result with its variable parts as placeholders. replace maps each other varying text,
// such as a temporary directory, to its placeholder.
func (l *live) pinText(res result, replace ...string) string {
	l.t.Helper()
	text := fmt.Sprintf("exit %d\n--- stdout\n%s--- stderr\n%s", res.code, res.stdout, res.stderr)
	for i := 0; i+1 < len(replace); i += 2 {
		text = strings.ReplaceAll(text, replace[i], replace[i+1])
	}
	text = strings.ReplaceAll(text, l.url, "URL")
	text = pinIDs.ReplaceAllString(text, "${1}_ID")
	text = pinTimes.ReplaceAllString(text, "TIME")
	return pinETags.ReplaceAllString(text, `"etag": "ETAG"`)
}

// pin compares a command's result with the pinned text. Run with SELFCLOUD_PIN_PRINT set to print the text instead.
func (l *live) pin(name string, res result, want string, replace ...string) {
	l.t.Helper()
	got := l.pinText(res, replace...)
	if os.Getenv("SELFCLOUD_PIN_PRINT") != "" {
		l.t.Logf("%s:\n%s", name, strconv.Quote(got))
		return
	}
	if got != want {
		l.t.Errorf("%s changed\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

const pinData = "pinned payload\n"

// TestPinSingleFilePut pins put of one file: new, replace, rename, a taken name, a name that loses a control character,
// a name the server refuses, and the --json forms.
func TestPinSingleFilePut(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	dir := t.TempDir()
	local := filepath.Join(dir, "pin.txt")
	if err := os.WriteFile(local, []byte(pinData), 0o600); err != nil {
		t.Fatal(err)
	}
	l.pin("new", l.run(Put, local, "--folder", l.folder), "exit 0\n--- stdout\nid=nod_ID\nfolder_id=fld_ID\nparent_id=nod_ID\nname=pin.txt\nkind=file\nsize=15\nmime_type=text/plain\nmodified_at=TIME\nrole=manager\n--- stderr\n")
	l.pin("taken", l.run(Put, local, "--folder", l.folder), "exit 3\n--- stdout\n--- stderr\nselfcloud: conflict: a file or folder with this name already exists here (HTTP 409)\n", dir, "DIR")
	l.pin("replace", l.run(Put, local, "--folder", l.folder, "--replace"), "exit 0\n--- stdout\nid=nod_ID\nfolder_id=fld_ID\nparent_id=nod_ID\nname=pin.txt\nkind=file\nsize=15\nmime_type=text/plain\nmodified_at=TIME\nrole=manager\n--- stderr\n")
	l.pin("rename", l.run(Put, local, "--folder", l.folder, "--rename"), "exit 0\n--- stdout\nid=nod_ID\nfolder_id=fld_ID\nparent_id=nod_ID\nname=pin (1).txt\nkind=file\nsize=15\nmime_type=text/plain\nmodified_at=TIME\nrole=manager\n--- stderr\n")
	l.pin("json new", l.run(Put, local, "--folder", l.folder, "--name", "pin-json.txt", "--json"), "exit 0\n--- stdout\n{\n  \"id\": \"nod_ID\",\n  \"folder_id\": \"fld_ID\",\n  \"parent_id\": \"nod_ID\",\n  \"name\": \"pin-json.txt\",\n  \"kind\": \"file\",\n  \"size\": 15,\n  \"mime_type\": \"text/plain\",\n  \"type\": \"wordprocessing\",\n  \"etag\": \"ETAG\",\n  \"sha256\": \"e46971c0fe4c87c91ab12d79ce0f8f3de03c27b6c283bc485fe920572d87cdd4\",\n  \"created_at\": \"TIME\",\n  \"modified_at\": \"TIME\",\n  \"role\": \"manager\",\n  \"no_download\": false,\n  \"editors_can_share\": false,\n  \"created_by\": \"key_ID\",\n  \"owner_id\": \"key_ID\"\n}\n\n--- stderr\n")
	l.pin("json taken", l.run(Put, local, "--folder", l.folder, "--json"), "exit 3\n--- stdout\n--- stderr\n{\"error\":{\"code\":\"conflict\",\"message\":\"a file or folder with this name already exists here (HTTP 409)\"}}\n", dir, "DIR")
	l.pin("json rename", l.run(Put, local, "--folder", l.folder, "--rename", "--json"), "exit 0\n--- stdout\n{\n  \"id\": \"nod_ID\",\n  \"folder_id\": \"fld_ID\",\n  \"parent_id\": \"nod_ID\",\n  \"name\": \"pin (2).txt\",\n  \"kind\": \"file\",\n  \"size\": 15,\n  \"mime_type\": \"text/plain\",\n  \"type\": \"wordprocessing\",\n  \"etag\": \"ETAG\",\n  \"sha256\": \"e46971c0fe4c87c91ab12d79ce0f8f3de03c27b6c283bc485fe920572d87cdd4\",\n  \"created_at\": \"TIME\",\n  \"modified_at\": \"TIME\",\n  \"role\": \"manager\",\n  \"no_download\": false,\n  \"editors_can_share\": false,\n  \"created_by\": \"key_ID\",\n  \"owner_id\": \"key_ID\"\n}\n\n--- stderr\n")
	control := filepath.Join(dir, "con\x01trol.txt")
	if err := os.WriteFile(control, []byte(pinData), 0o600); err != nil {
		t.Fatal(err)
	}
	l.pin("control name", l.run(Put, control, "--folder", l.folder), "exit 0\n--- stdout\nid=nod_ID\nfolder_id=fld_ID\nparent_id=nod_ID\nname=control.txt\nkind=file\nsize=15\nmime_type=text/plain\nmodified_at=TIME\nrole=manager\n--- stderr\nselfcloud: control characters replaced or removed from the local name; sending it as control.txt\n")
	// A name the mapping leaves as it is but the server refuses: put says to give one with --name.
	refused := filepath.Join(dir, `back\slash.txt`)
	if err := os.WriteFile(refused, []byte(pinData), 0o600); err != nil {
		t.Fatal(err)
	}
	l.pin("refused name", l.run(Put, refused, "--folder", l.folder),
		"exit 2\n--- stdout\n--- stderr\nselfcloud: usage: the local file's name is not one the server takes; give one with --name\n")
	l.pin("json refused name", l.run(Put, refused, "--folder", l.folder, "--json"),
		"exit 2\n--- stdout\n--- stderr\n{\"error\":{\"code\":\"usage\",\"message\":\"the local file's name is not one the server takes; give one with --name\"}}\n")
}

// TestPinSingleFileGet pins get of one file: new, a taken destination, --overwrite, and the --json form.
func TestPinSingleFileGet(t *testing.T) {
	l := newLive(t, nil, nil)
	l.isolate()
	nodeID := l.upload("/", "pin.txt", []byte(pinData), "fail")
	dest := t.TempDir()
	l.pin("new", l.run(Get, nodeID, dest), "exit 0\n--- stdout\npath=DEST/pin.txt\nsize=15\nsha256=e46971c0fe4c87c91ab12d79ce0f8f3de03c27b6c283bc485fe920572d87cdd4\nchecked=sha256\n--- stderr\n", dest, "DEST")
	l.pin("taken", l.run(Get, nodeID, dest), "exit 2\n--- stdout\n--- stderr\nselfcloud: usage: pin.txt exists at the destination; pass --overwrite to replace it\n", dest, "DEST")
	l.pin("overwrite", l.run(Get, nodeID, dest, "--overwrite"), "exit 0\n--- stdout\npath=DEST/pin.txt\nsize=15\nsha256=e46971c0fe4c87c91ab12d79ce0f8f3de03c27b6c283bc485fe920572d87cdd4\nchecked=sha256\n--- stderr\n", dest, "DEST")
	l.pin("by path", l.run(Get, "/pin.txt", filepath.Join(dest, "copy.txt"), "--folder", l.folder), "exit 0\n--- stdout\npath=DEST/copy.txt\nsize=15\nsha256=e46971c0fe4c87c91ab12d79ce0f8f3de03c27b6c283bc485fe920572d87cdd4\nchecked=sha256\n--- stderr\n", dest, "DEST")
	jsonDest := t.TempDir()
	l.pin("json new", l.run(Get, nodeID, jsonDest, "--json"), "exit 0\n--- stdout\n{\n  \"path\": \"DEST/pin.txt\",\n  \"size\": 15,\n  \"sha256\": \"e46971c0fe4c87c91ab12d79ce0f8f3de03c27b6c283bc485fe920572d87cdd4\",\n  \"checked\": \"sha256\"\n}\n--- stderr\n", jsonDest, "DEST")
	l.pin("json taken", l.run(Get, nodeID, jsonDest, "--json"), "exit 2\n--- stdout\n--- stderr\n{\"error\":{\"code\":\"usage\",\"message\":\"pin.txt exists at the destination; pass --overwrite to replace it\"}}\n", jsonDest, "DEST")
}

// TestPinResumedPutAndGet pins the second run of an upload and a download that the first run left part done.
func TestPinResumedPutAndGet(t *testing.T) {
	t.Run("put", func(t *testing.T) {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("json=%v", asJSON), func(t *testing.T) {
				cut := newCutter(false, 0, 3*mib/2)
				l := newLive(t, nil, cut)
				l.isolate()
				noWait(t)
				data := bytes.Repeat([]byte("p"), 3*mib)
				local := writeLocal(t, "resume.bin", data)
				first := l.run(Put, local, "--folder", l.folder, "--piece-size", "1MiB")
				l.wantCode(first, 1)
				upl := uploadIDIn(t, first.stderr)
				cut.setAfter(-1)
				args := []string{"--resume", upl, "--piece-size", "1MiB"}
				if asJSON {
					args = append(args, "--json")
				}
				l.pin("resumed put", l.run(Put, args...), map[bool]string{
					false: "exit 0\n--- stdout\nid=nod_ID\nfolder_id=fld_ID\nparent_id=nod_ID\nname=resume.bin\nkind=file\nsize=3145728\nmime_type=application/octet-stream\nmodified_at=TIME\nrole=manager\n--- stderr\n",
					true:  "exit 0\n--- stdout\n{\n  \"id\": \"nod_ID\",\n  \"folder_id\": \"fld_ID\",\n  \"parent_id\": \"nod_ID\",\n  \"name\": \"resume.bin\",\n  \"kind\": \"file\",\n  \"size\": 3145728,\n  \"mime_type\": \"application/octet-stream\",\n  \"type\": \"\",\n  \"etag\": \"ETAG\",\n  \"sha256\": \"f4cbdc142097d87bbbb292dbde16768323caa1818a0ee995191b63fe55b99d83\",\n  \"created_at\": \"TIME\",\n  \"modified_at\": \"TIME\",\n  \"role\": \"manager\",\n  \"no_download\": false,\n  \"editors_can_share\": false,\n  \"created_by\": \"key_ID\",\n  \"owner_id\": \"key_ID\"\n}\n\n--- stderr\n",
				}[asJSON])
			})
		}
	})
	t.Run("get", func(t *testing.T) {
		for _, asJSON := range []bool{false, true} {
			t.Run(fmt.Sprintf("json=%v", asJSON), func(t *testing.T) {
				cut := newCutter(true, 0, 3*mib/2)
				l := newLive(t, nil, cut)
				l.isolate()
				noWait(t)
				data := bytes.Repeat([]byte("g"), 4*mib)
				nodeID := l.upload("/", "resume.bin", data, "fail")
				dest := t.TempDir()
				first := l.run(Get, nodeID, dest, "--piece-size", "1MiB")
				l.wantCode(first, 1)
				fi, err := os.Stat(filepath.Join(dest, "resume.bin.part"))
				if err != nil {
					t.Fatal(err)
				}
				cut.setAfter(-1)
				args := []string{nodeID, dest, "--piece-size", "1MiB"}
				if asJSON {
					args = append(args, "--json")
				}
				l.pin("resumed get", l.run(Get, args...), map[bool]string{
					false: "exit 0\n--- stdout\npath=DEST/resume.bin\nsize=4194304\nsha256=7d14a820ca69354c4f496a91d87a593674beaaf5641ffbe718225bbd33d9f75d\nchecked=sha256\n--- stderr\nselfcloud: going on from byte HELD of 4194304\n",
					true:  "exit 0\n--- stdout\n{\n  \"path\": \"DEST/resume.bin\",\n  \"size\": 4194304,\n  \"sha256\": \"7d14a820ca69354c4f496a91d87a593674beaaf5641ffbe718225bbd33d9f75d\",\n  \"checked\": \"sha256\"\n}\n--- stderr\nselfcloud: going on from byte HELD of 4194304\n",
				}[asJSON], dest, "DEST",
					"byte "+strconv.FormatInt(fi.Size(), 10)+" of", "byte HELD of")
			})
		}
	})
}
