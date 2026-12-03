// SPDX-License-Identifier: AGPL-3.0-or-later

package mail

import (
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/locale"
)

// TestCountFormsOneAndMany: a count takes the noun's form for its number in each language: one for 1, and the other forms
// for the many (and, where the language has them, the few, two, zero and many forms).
func TestCountFormsOneAndMany(t *testing.T) {
	cases := []struct {
		loc  string
		n    int
		noun string
		want string
	}{
		{"en", 1, "files", "1 file"}, {"en", 2, "files", "2 files"}, {"en", 0, "folders", "0 folders"},
		{"en", 1, "folders", "1 folder"}, {"en", 11, "entries", "11 entries"},
		{"es", 1, "files", "1 archivo"}, {"es", 5, "files", "5 archivos"},
		{"fr", 0, "files", "0 fichier"}, {"fr", 1, "files", "1 fichier"}, {"fr", 2, "files", "2 fichiers"},
		{"pt", 0, "folders", "0 pasta"}, {"pt", 1, "folders", "1 pasta"}, {"pt", 3, "folders", "3 pastas"},
		{"he", 1, "files", "1 קובץ"}, {"he", 2, "files", "2 קבצים"}, {"he", 3, "files", "3 קבצים"},
		{"he", 20, "folders", "20 תיקיות"},
		{"ru", 1, "files", "1 файл"}, {"ru", 2, "files", "2 файла"}, {"ru", 5, "files", "5 файлов"},
		{"ru", 21, "files", "21 файл"}, {"ru", 11, "files", "11 файлов"}, {"ru", 22, "folders", "22 папки"},
		{"ar", 0, "files", "0 ملفات"}, {"ar", 1, "files", "1 ملف"}, {"ar", 2, "files", "2 ملفان"},
		{"ar", 3, "files", "3 ملفات"}, {"ar", 11, "files", "11 ملفًا"}, {"ar", 100, "files", "100 ملف"},
		{"en", 1, "unknown", "1"},
	}
	for _, c := range cases {
		if got := Count(c.loc, c.n, c.noun); got != c.want {
			t.Errorf("Count(%s, %d, %s) = %q, want %q", c.loc, c.n, c.noun, got, c.want)
		}
	}
}

// TestImportWithoutArchiveNameReadsAsASentence: an import that ran before the upgrade has no archive name. Its mail
// names the archive by a label of its language instead, and no mail reads "of  is done" with the name missing.
func TestImportWithoutArchiveNameReadsAsASentence(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	for _, loc := range locale.Supported {
		label := ArchiveLabel(loc)
		if label == "" {
			t.Fatalf("%s: no archive label", loc)
		}
		for _, purpose := range []string{PurposeImportDone, PurposeImportFailed, PurposeImportStopped} {
			note := ImportNote{Item: "", Folder: "Family", Files: 1, Dirs: 1, Skipped: 0, Reason: "quota",
				Link: "https://drive.example.test/imports/imp_abc123"}
			subject, body, err := tmpl.Render(purpose, loc, note)
			if err != nil {
				t.Fatalf("%s/%s: %v", purpose, loc, err)
			}
			if strings.Contains(subject, "  ") || strings.Contains(body, "  ") {
				t.Errorf("%s/%s: a missing name leaves a double space: subject %q", purpose, loc, subject)
			}
			if !strings.Contains(subject, label) {
				t.Errorf("%s/%s: subject %q lacks the label %q", purpose, loc, subject, label)
			}
		}
	}
	_, body, err := tmpl.Render(PurposeImportDone, "en", ImportNote{Folder: "Family", Files: 2, Dirs: 1,
		Link: "https://drive.example.test/imports/imp_abc123"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(body, "Your import of an archive into Family is done.") {
		t.Errorf("english body without a name: %q", body)
	}
}

// TestImportDoneCountsAreNounsInEveryLanguage: the finished mail counts its files, folders and skipped entries with the
// noun's form in its language. A count of one reads as one noun, and a count of many as the other form.
func TestImportDoneCountsAreNounsInEveryLanguage(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	for _, loc := range locale.Supported {
		for _, sizes := range [][3]int{{1, 1, 1}, {2, 5, 11}} {
			note := ImportNote{Item: "Photos 2026.zip", Folder: "Family", Files: sizes[0], Dirs: sizes[1], Skipped: sizes[2],
				Link: "https://drive.example.test/imports/imp_abc123"}
			_, body, err := tmpl.Render(PurposeImportDone, loc, note)
			if err != nil {
				t.Fatalf("%s: %v", loc, err)
			}
			for _, want := range []string{Count(loc, note.Files, "files"), Count(loc, note.Dirs, "folders"),
				Count(loc, note.Skipped, "entries")} {
				if !strings.Contains(body, want) {
					t.Errorf("%s with %d/%d/%d: body lacks %q: %q", loc, sizes[0], sizes[1], sizes[2], want, body)
				}
			}
		}
	}
	// English, written out: the bug was "1 folders" and "2 files and 1 folders".
	_, body, err := tmpl.Render(PurposeImportDone, "en", ImportNote{Item: "a", Folder: "b", Files: 1, Dirs: 1, Skipped: 1,
		Link: "https://x.test/imports/imp_1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "1 file and 1 folder.") || strings.Contains(body, "1 folders") {
		t.Errorf("english count of one: %q", body)
	}
}
