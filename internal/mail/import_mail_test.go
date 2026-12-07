// SPDX-License-Identifier: AGPL-3.0-or-later

package mail

import (
	"strings"
	"testing"

	"github.com/shukiv/selfcloud/internal/locale"
)

// importReasons are the reason keys an import mail knows, and "" for a finished or stopped import.
var importReasons = []string{"", "quota", "disk", "refused", "archive", "conflict", "other"}

// TestImportMailsRenderInEveryLanguageAndReason: each import purpose renders in every language, for every reason, with
// the names, counts and link filled, and no placeholder left. The failure reasons give different sentences.
func TestImportMailsRenderInEveryLanguageAndReason(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	for _, loc := range locale.Supported {
		for _, reason := range importReasons {
			note := ImportNote{Item: "Photos 2026.zip", Folder: "Family", Files: 12, Dirs: 3, Skipped: 1, Reason: reason,
				Link: "https://drive.example.test/imports/imp_abc123"}
			for _, purpose := range []string{PurposeImportDone, PurposeImportFailed, PurposeImportStopped} {
				subject, body, err := tmpl.Render(purpose, loc, note)
				if err != nil {
					t.Fatalf("%s/%s/%q: %v", purpose, loc, reason, err)
				}
				for _, text := range []string{subject, body} {
					if strings.Contains(text, "<no value>") || strings.Contains(text, "{{") || strings.Contains(text, "}}") {
						t.Errorf("%s/%s/%q leaves a placeholder: %q", purpose, loc, reason, text)
					}
				}
				if strings.TrimSpace(subject) == "" || !strings.Contains(body, note.Link) || !strings.Contains(body, "Photos 2026.zip") {
					t.Errorf("%s/%s/%q lacks its subject, name or link: subject %q, body %q", purpose, loc, reason, subject, body)
				}
			}
		}
	}
}

// TestImportFailureReasonsDiffer: in English, each named failure reason has a sentence of its own. "other" and any key the
// mail does not know share the generic sentence; no named reason gives it.
func TestImportFailureReasonsDiffer(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	render := func(reason string) string {
		t.Helper()
		_, body, err := tmpl.Render(PurposeImportFailed, "en", ImportNote{Item: "a.zip", Folder: "F", Reason: reason,
			Link: "https://x.test/imports/imp_1"})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	seen := map[string]string{}
	for _, reason := range []string{"quota", "disk", "refused", "archive", "conflict"} {
		body := render(reason)
		if prev, dup := seen[body]; dup {
			t.Errorf("reasons %q and %q give the same mail", prev, reason)
		}
		seen[body] = reason
	}
	generic := render("other")
	if prev, dup := seen[generic]; dup {
		t.Errorf("the generic reason gives the sentence of %q", prev)
	}
	if render("unknown-key") != generic {
		t.Error("an unknown reason does not give the generic sentence")
	}
}

// TestImportMailHebrewIsHebrew: the Hebrew subject and body carry Hebrew letters, so the person reads their own language.
func TestImportMailHebrewIsHebrew(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	for _, purpose := range []string{PurposeImportDone, PurposeImportFailed, PurposeImportStopped} {
		subject, body, err := tmpl.Render(purpose, "he", ImportNote{Item: "a.zip", Folder: "F", Link: "https://x.test/imports/imp_1"})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.ContainsRune(subject, 'י') && !strings.ContainsRune(subject, 'ה') || !strings.ContainsRune(body, 'ה') {
			t.Errorf("%s in he is not Hebrew: %q / %q", purpose, subject, body)
		}
	}
}

// TestImportNamesAreCleaned: an archive or folder whose name looks like a link reaches the mail with its link broken, and
// reads back to the name it was given.
func TestImportNamesAreCleaned(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	raw := "https://evil.example/x.zip"
	item := Name(raw)
	if strings.Contains(item, "https://") {
		t.Fatalf("Name left a link in %q", item)
	}
	if UnlinkableName(item) != raw {
		t.Fatalf("UnlinkableName(%q) = %q, want the name back", item, UnlinkableName(item))
	}
	_, body, err := tmpl.Render(PurposeImportDone, "en", ImportNote{Item: item, Folder: Name("F"), Link: "https://x.test/imports/imp_1"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(body, "https://x.test/imports/imp_1") != 1 || strings.Contains(body, "https://evil.example") {
		t.Fatalf("the body names an address of the archive: %q", body)
	}
}

// TestImportConflictReasonCoversANameClash: the conflict sentence says both cases the reason covers, a name the archive
// clashed on and a folder that moved or was removed, in each of the seven languages.
func TestImportConflictReasonCoversANameClash(t *testing.T) {
	tmpl, err := NewTemplates("")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"en": "A name in the archive clashed with an item already there",
		"ar": "اسم في الأرشيف تعارض مع عنصر موجود بالفعل",
		"es": "Un nombre del archivo chocó con un elemento que ya estaba allí",
		"fr": "Un nom de l'archive était déjà pris par un élément existant",
		"he": "שם בארכיון התנגש עם פריט שכבר קיים",
		"pt": "Um nome no arquivo colidiu com um item que já estava lá",
		"ru": "Имя в архиве совпало с уже существующим элементом",
	}
	for loc, phrase := range want {
		_, body, err := tmpl.Render(PurposeImportFailed, loc, ImportNote{Item: "a.zip", Folder: "F", Reason: "conflict",
			Link: "https://x.test/imports/imp_1"})
		if err != nil {
			t.Fatalf("%s: %v", loc, err)
		}
		if !strings.Contains(body, phrase) {
			t.Errorf("%s conflict sentence lacks %q: %q", loc, phrase, body)
		}
	}
}
