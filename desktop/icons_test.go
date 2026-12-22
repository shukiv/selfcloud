// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image/png"
	"os"
	"testing"
)

// iconSizes are the PNG sizes make-icons.sh writes to build/icons.
var iconSizes = []int{16, 24, 32, 48, 64, 128, 256, 512}

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

type icoFrame struct {
	width, height int
	data          []byte
}

func readICO(t *testing.T, path string) []icoFrame {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	if len(raw) < 6 {
		t.Fatalf("%s: %d bytes is too short for an ICONDIR", path, len(raw))
	}
	if v := binary.LittleEndian.Uint16(raw[0:]); v != 0 {
		t.Fatalf("%s: reserved field = %d, want 0", path, v)
	}
	if v := binary.LittleEndian.Uint16(raw[2:]); v != 1 {
		t.Fatalf("%s: type = %d, want 1 (icon)", path, v)
	}
	count := int(binary.LittleEndian.Uint16(raw[4:]))
	if len(raw) < 6+16*count {
		t.Fatalf("%s: %d bytes is too short for %d entries", path, len(raw), count)
	}
	frames := make([]icoFrame, 0, count)
	for i := 0; i < count; i++ {
		entry := raw[6+16*i : 6+16*(i+1)]
		width, height := int(entry[0]), int(entry[1])
		if width == 0 {
			width = 256
		}
		if height == 0 {
			height = 256
		}
		size := int(binary.LittleEndian.Uint32(entry[8:]))
		offset := int(binary.LittleEndian.Uint32(entry[12:]))
		if offset+size > len(raw) {
			t.Fatalf("%s: frame %d range [%d,%d) is outside the %d-byte file", path, i, offset, offset+size, len(raw))
		}
		frames = append(frames, icoFrame{width: width, height: height, data: raw[offset : offset+size]})
	}
	return frames
}

func checkFrame(t *testing.T, path string, frame icoFrame) {
	t.Helper()
	if bytes.HasPrefix(frame.data, pngSignature) {
		img, err := png.Decode(bytes.NewReader(frame.data))
		if err != nil {
			t.Errorf("%s %dx%d frame: decode PNG: %v", path, frame.width, frame.height, err)
			return
		}
		if b := img.Bounds(); b.Dx() != frame.width || b.Dy() != frame.height {
			t.Errorf("%s %dx%d frame decodes to %dx%d", path, frame.width, frame.height, b.Dx(), b.Dy())
		}
		return
	}
	if len(frame.data) < 12 {
		t.Errorf("%s %dx%d frame: %d bytes is too short for a BITMAPINFOHEADER", path, frame.width, frame.height, len(frame.data))
		return
	}
	if width := int(int32(binary.LittleEndian.Uint32(frame.data[4:]))); width != frame.width {
		t.Errorf("%s %dx%d BMP frame header has width %d", path, frame.width, frame.height, width)
	}
}

func TestIcoFrames(t *testing.T) {
	const path = "build/icons/selfcloud.ico"
	frames := readICO(t, path)
	want := []int{16, 24, 32, 48, 64, 128, 256}
	if len(frames) != len(want) {
		t.Errorf("%s has %d frames, want %d", path, len(frames), len(want))
	}
	bySize := make(map[int]icoFrame, len(frames))
	for i, frame := range frames {
		if frame.width != frame.height {
			t.Errorf("%s frame %d is %dx%d, want a square", path, i, frame.width, frame.height)
		}
		bySize[frame.width] = frame
	}
	for _, size := range want {
		frame, ok := bySize[size]
		if !ok {
			t.Errorf("%s has no %dx%d frame", path, size, size)
			continue
		}
		checkFrame(t, path, frame)
	}
}

func checkPNG(t *testing.T, path string, size int) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Errorf("open %s: %v", path, err)
		return
	}
	defer file.Close()
	img, err := png.Decode(file)
	if err != nil {
		t.Errorf("decode %s: %v", path, err)
		return
	}
	if b := img.Bounds(); b.Dx() != size || b.Dy() != size {
		t.Errorf("%s is %dx%d, want %dx%d", path, b.Dx(), b.Dy(), size, size)
	}
}

func TestIconPNGs(t *testing.T) {
	checkPNG(t, "icon.png", 64)
	for _, size := range iconSizes {
		checkPNG(t, fmt.Sprintf("build/icons/selfcloud-%d.png", size), size)
	}
}
