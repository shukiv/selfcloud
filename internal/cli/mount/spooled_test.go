// SPDX-License-Identifier: AGPL-3.0-or-later

package mount

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSpooledCount(t *testing.T) {
	cache := t.TempDir()
	if n, err := SpooledCount(cache); err != nil || n != 0 {
		t.Fatalf("missing spool = %d, %v; want 0, nil", n, err)
	}
	write := func(parts ...string) {
		t.Helper()
		path := filepath.Join(append([]string{cache, "spool"}, parts...)...)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("aaaa", "one.json")
	write("aaaa", "one.data")
	write("bbbb", "two.json")
	write("legacy.json")
	write("aaaa", "deeper", "nested.json")
	if err := os.MkdirAll(filepath.Join(cache, "spool", "bbbb", "x.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	n, err := SpooledCount(cache)
	if err != nil || n != 3 {
		t.Fatalf("SpooledCount = %d, %v; want 3, nil", n, err)
	}
}
