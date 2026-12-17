// SPDX-License-Identifier: AGPL-3.0-or-later

package derived

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestReencode runs the real child: a small PNG becomes a JPEG, and garbage is refused as unusable.
func TestReencode(t *testing.T) {
	f := newFixture(t, 1)
	dir := t.TempDir()

	var pngBytes bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 10, 10))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	if err := png.Encode(&pngBytes, img); err != nil {
		t.Fatal(err)
	}
	src := writeFile(t, filepath.Join(dir, "src.png"), pngBytes.Bytes())
	defer src.Close()
	var out bytes.Buffer
	if err := f.pool.Reencode(context.Background(), src, 500, &out); err != nil {
		t.Fatalf("a PNG: %v", err)
	}
	if b := out.Bytes(); len(b) < 2 || b[0] != 0xff || b[1] != 0xd8 {
		t.Fatalf("the output is not a JPEG: %x", b[:min(len(b), 8)])
	}

	bad := writeFile(t, filepath.Join(dir, "bad.png"), []byte("not an image"))
	defer bad.Close()
	if err := f.pool.Reencode(context.Background(), bad, 500, &bytes.Buffer{}); !errors.Is(err, ErrUnusableReencode) {
		t.Fatalf("garbage = %v, want ErrUnusableReencode", err)
	}
}

func TestReencodeTimeoutHasTransientError(t *testing.T) {
	f := newFixture(t, 1)
	f.pool.o.Timeout = time.Nanosecond
	src := writeFile(t, filepath.Join(t.TempDir(), "src.png"), []byte("image"))
	defer src.Close()
	err := f.pool.Reencode(context.Background(), src, 500, &bytes.Buffer{})
	if !errors.Is(err, ErrReencodeTimeout) || errors.Is(err, ErrUnusableReencode) {
		t.Fatalf("timeout = %v, want ErrReencodeTimeout and not ErrUnusableReencode", err)
	}
}

func writeFile(t *testing.T, path string, b []byte) *os.File {
	t.Helper()
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}
