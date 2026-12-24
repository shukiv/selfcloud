// SPDX-License-Identifier: AGPL-3.0-or-later

package imports

import (
	"archive/tar"
	"fmt"
	"testing"

	"github.com/shukiv/selfcloud/internal/apierr"
)

// tarBlock is one 512-byte tar header, built by hand: archive/tar's Writer drops GNU.sparse records (it writes the
// entry as a plain one), so a sparse archive cannot be made with it. gnu picks the GNU magic, which an old sparse
// header ('S') carries; the others are ustar.
func tarBlock(name string, flag byte, size int, gnu bool) []byte {
	blk := make([]byte, 512)
	copy(blk[0:], name)
	copy(blk[100:], fmt.Sprintf("%07o\x00", 0o644))
	copy(blk[108:], "0000000\x00")
	copy(blk[116:], "0000000\x00")
	copy(blk[124:], fmt.Sprintf("%011o\x00", size))
	copy(blk[136:], "00000000000\x00")
	blk[156] = flag
	if gnu {
		copy(blk[257:], "ustar  \x00")
	} else {
		copy(blk[257:], "ustar\x0000")
	}
	for i := 148; i < 156; i++ {
		blk[i] = ' '
	}
	sum := 0
	for _, b := range blk {
		sum += int(b)
	}
	copy(blk[148:], fmt.Sprintf("%06o\x00 ", sum))
	return blk
}

// paxRecord is one PAX record: its decimal length (counting itself), a space, key=value and a newline.
func paxRecord(key, value string) string {
	body := " " + key + "=" + value + "\n"
	n := len(body)
	for {
		l := len(fmt.Sprint(n)) + len(body)
		if l == n {
			break
		}
		n = l
	}
	return fmt.Sprint(n) + body
}

// sparsePAXTar is a PAX 1.0 sparse tar: an extended header with the GNU.sparse records, then a regular entry whose data
// opens with the sparse map. archive/tar reads the entry's size from GNU.sparse.realsize.
func sparsePAXTar() []byte {
	recs := paxRecord("GNU.sparse.major", "1") + paxRecord("GNU.sparse.minor", "0") +
		paxRecord("GNU.sparse.name", "zeros.bin") + paxRecord("GNU.sparse.realsize", "1073741824")
	var out []byte
	out = append(out, tarBlock("PaxHeaders/zeros.bin", 'x', len(recs), false)...)
	out = append(out, recs...)
	out = append(out, make([]byte, 512-len(recs)%512)...)
	sparseMap := make([]byte, 512)
	copy(sparseMap, "0\n") // no data segments: the whole file is a hole
	out = append(out, tarBlock("zeros.bin", '0', len(sparseMap), false)...)
	out = append(out, sparseMap...)
	return append(out, make([]byte, 1024)...)
}

func wantSparseRefusal(t *testing.T, data []byte) {
	t.Helper()
	_, err := scanBytes(t, data, caps())
	ae := refusedWith(t, err, apierr.InvalidPath)
	if ae.Message != "the archive holds a sparse file, which is not imported" {
		t.Fatalf("message = %q", ae.Message)
	}
}

// A PAX 1.0 sparse entry expands to its real size past every stream cap of a plain tar, so it is refused.
func TestTarPAXSparseEntryIsRefused(t *testing.T) {
	wantSparseRefusal(t, sparsePAXTar())
}

// An old GNU sparse header ('S') is refused too.
func TestTarOldGNUSparseEntryIsRefused(t *testing.T) {
	data := append(tarBlock("zeros.bin", 'S', 0, true), make([]byte, 1024)...)
	wantSparseRefusal(t, data)
}

// An ordinary tar still imports.
func TestTarWithoutSparseRecordsStillImports(t *testing.T) {
	data := tarOf(t, []tarEntry{{hdr: tar.Header{Typeflag: tar.TypeReg, Name: "a.txt", Mode: 0o644}, body: "hello"}}, false)
	sum, err := scanBytes(t, data, caps())
	if err != nil {
		t.Fatal(err)
	}
	if sum.Entries != 1 {
		t.Fatalf("entries = %d, want 1", sum.Entries)
	}
}
