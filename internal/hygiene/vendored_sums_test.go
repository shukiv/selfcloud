// SPDX-License-Identifier: AGPL-3.0-or-later

package hygiene

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const manifestName = "SHA256SUMS"

var manifestLine = regexp.MustCompile(`^([0-9a-f]{64}) [ *](.+)$`)

// TestVendoredManifestsMatch checks every vendored build against its pinned SHA256SUMS manifest.
func TestVendoredManifestsMatch(t *testing.T) {
	root := moduleRoot(t)
	for _, pattern := range []string{"web/public/reader/foliate-*", "web/public/player/lm-*"} {
		dirs, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pattern)))
		if err != nil {
			t.Fatalf("glob %s: %v", pattern, err)
		}
		var found int
		for _, dir := range dirs {
			if info, err := os.Stat(dir); err != nil || !info.IsDir() {
				continue
			}
			found++
			for _, p := range checkVendoredDir(dir) {
				t.Errorf("%s: %s", pattern, p)
			}
		}
		if found == 0 {
			t.Errorf("no directory matches %s: was it renamed?", pattern)
		}
	}
}

func TestCheckVendoredDir(t *testing.T) {
	sum := func(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }
	zero := strings.Repeat("0", 64)
	tests := []struct {
		name  string
		files map[string]string // path -> content; "link" entries are made by setup
		sums  string
		setup func(t *testing.T, dir string)
		want  string // substring of the expected problem; empty means none
	}{
		{name: "good", files: map[string]string{"a.js": "a", "d/b.js": "b"},
			sums: sum("a") + "  ./a.js\n" + sum("b") + " *d/b.js\n"},
		{name: "changed byte", files: map[string]string{"a.js": "a"},
			sums: sum("A") + "  a.js\n", want: "a.js: sha256 " + sum("a") + ", manifest " + sum("A")},
		{name: "missing file", files: map[string]string{},
			sums: sum("a") + "  a.js\n", want: "a.js: listed file"},
		{name: "unlisted file", files: map[string]string{"a.js": "a", "b.js": "b"},
			sums: sum("a") + "  a.js\n", want: "b.js: not listed"},
		{name: "unlisted top-level notes", files: map[string]string{"a.js": "a", "SOURCES.md": "s", "BUILDINFO": "i", "LICENSE.x": "l", "COPYING.y": "c"},
			sums: sum("a") + "  a.js\n"},
		{name: "unlisted top-level LICENSE.js", files: map[string]string{"a.js": "a", "LICENSE.js": "l"},
			sums: sum("a") + "  a.js\n", want: "LICENSE.js: not listed"},
		{name: "unlisted top-level COPYING.WASM", files: map[string]string{"a.js": "a", "COPYING.WASM": "c"},
			sums: sum("a") + "  a.js\n", want: "COPYING.WASM: not listed"},
		{name: "unlisted nested SOURCES.md", files: map[string]string{"a.js": "a", "d/SOURCES.md": "s"},
			sums: sum("a") + "  a.js\n", want: "d/SOURCES.md: not listed"},
		{name: "dotdot path", files: map[string]string{"a.js": "a"},
			sums: sum("a") + "  a.js\n" + sum("x") + "  ../x\n", want: "line 2"},
		{name: "absolute path", files: map[string]string{"a.js": "a"},
			sums: sum("a") + "  a.js\n" + sum("x") + "  /etc/x\n", want: "line 2"},
		{name: "malformed line", files: map[string]string{"a.js": "a"},
			sums: sum("a") + "  a.js\nnot a sum line\n", want: "line 2"},
		{name: "short sum", files: map[string]string{"a.js": "a"},
			sums: zero[:63] + "  a.js\n", want: "line 1"},
		{name: "directory listed", files: map[string]string{"d/b.js": "b"},
			sums: sum("b") + "  d/b.js\n" + sum("x") + "  d\n", want: "d: listed file: not a regular file"},
		{name: "symlink", files: map[string]string{"a.js": "a"}, sums: sum("a") + "  a.js\n",
			setup: func(t *testing.T, dir string) {
				if err := os.Symlink("a.js", filepath.Join(dir, "l.js")); err != nil {
					t.Skipf("symlink: %v", err)
				}
			}, want: "l.js: symlink"},
		{name: "no manifest", files: map[string]string{"a.js": "a"}, sums: "", want: "open manifest"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range tc.files {
				p := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.name != "no manifest" {
				if err := os.WriteFile(filepath.Join(dir, manifestName), []byte(tc.sums), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setup != nil {
				tc.setup(t, dir)
			}
			problems := checkVendoredDir(dir)
			if tc.want == "" {
				if len(problems) != 0 {
					t.Fatalf("unexpected problems: %v", problems)
				}
				return
			}
			if !strings.Contains(strings.Join(problems, "\n"), tc.want) {
				t.Fatalf("problems %q do not contain %q", problems, tc.want)
			}
		})
	}
}

// checkVendoredDir returns the problems found between dir and its SHA256SUMS manifest.
func checkVendoredDir(dir string) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	f, err := os.Open(filepath.Join(dir, manifestName))
	if err != nil {
		return []string{fmt.Sprintf("open manifest: %v", err)}
	}
	defer f.Close()

	listed := map[string]bool{}
	scanner := bufio.NewScanner(f)
	for n := 1; scanner.Scan(); n++ {
		line := scanner.Text()
		if strings.TrimSpace(line) == "" {
			continue
		}
		m := manifestLine.FindStringSubmatch(line)
		if m == nil {
			add("%s line %d: malformed: %q", manifestName, n, line)
			continue
		}
		rel := strings.TrimPrefix(m[2], "./")
		if !fs.ValidPath(rel) || rel == "." || strings.Contains(rel, `\`) {
			add("%s line %d: path %q is absolute, contains .. or leaves the directory", manifestName, n, m[2])
			continue
		}
		listed[rel] = true
		got, err := sumRegularFile(filepath.Join(dir, filepath.FromSlash(rel)))
		switch {
		case err != nil:
			add("%s: listed file: %v", rel, err)
		case got != m[1]:
			add("%s: sha256 %s, manifest %s", rel, got, m[1])
		}
	}
	if err := scanner.Err(); err != nil {
		add("read manifest: %v", err)
	}

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		relOS, _ := filepath.Rel(dir, path)
		rel := filepath.ToSlash(relOS)
		switch {
		case d.Type()&fs.ModeSymlink != 0:
			add("%s: symlink", rel)
		case d.IsDir(), rel == manifestName:
		case !d.Type().IsRegular():
			add("%s: not a regular file", rel)
		case !listed[rel] && !topLevelNote(rel):
			add("%s: not listed in %s", rel, manifestName)
		}
		return nil
	})
	if err != nil {
		add("walk: %v", err)
	}
	return problems
}

// noteName is a licence text's name: LICENSE or COPYING, with an optional suffix such as .GPLv3 or .assjs.
var noteName = regexp.MustCompile(`^(LICENSE|COPYING)([.-][A-Za-z0-9.]+)?$`)

// servedExt are the extensions a browser runs or renders. A licence-like name with one of them is content served from
// the tree, not a note, so it must be listed.
var servedExt = map[string]bool{".js": true, ".mjs": true, ".cjs": true, ".wasm": true, ".html": true, ".htm": true,
	".css": true, ".json": true, ".svg": true, ".map": true}

// topLevelNote reports our own notes and licence texts, which a manifest may list or leave out.
func topLevelNote(rel string) bool {
	if strings.Contains(rel, "/") {
		return false
	}
	if rel == "SOURCES.md" || rel == "BUILDINFO" {
		return true
	}
	return noteName.MatchString(rel) && !servedExt[strings.ToLower(filepath.Ext(rel))]
}

func sumRegularFile(path string) (string, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("not a regular file")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
