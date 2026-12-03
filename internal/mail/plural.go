// SPDX-License-Identifier: AGPL-3.0-or-later

package mail

import "strconv"

// A count in a mail is the number with its noun in the form the number takes in the language: "1 file" and "2 files",
// and the three Russian forms. The categories are the CLDR plural categories for whole numbers, for the seven languages the
// mail is written in. Each template gets the count function bound to its own locale (templates.go).

// pluralCategory is the CLDR plural category of the whole number n in the locale loc. A locale the mail does not write in
// is read as English.
func pluralCategory(loc string, n int) string {
	switch loc {
	case "ar":
		switch {
		case n == 0:
			return "zero"
		case n == 1:
			return "one"
		case n == 2:
			return "two"
		case n%100 >= 3 && n%100 <= 10:
			return "few"
		case n%100 >= 11 && n%100 <= 99:
			return "many"
		}
		return "other"
	case "ru":
		switch {
		case n%10 == 1 && n%100 != 11:
			return "one"
		case n%10 >= 2 && n%10 <= 4 && (n%100 < 12 || n%100 > 14):
			return "few"
		}
		return "many"
	case "he":
		switch {
		case n == 1:
			return "one"
		case n == 2:
			return "two"
		case n > 10 && n%10 == 0:
			return "many"
		}
		return "other"
	case "fr", "pt":
		if n == 0 || n == 1 {
			return "one"
		}
		return "other"
	}
	if n == 1 {
		return "one"
	}
	return "other"
}

// countNouns is the form of each counted noun in each language, by plural category. Every language has "other" for the
// categories it does not name, so a count always finds its form.
var countNouns = map[string]map[string]map[string]string{
	"files": {
		"en": {"one": "file", "other": "files"},
		"es": {"one": "archivo", "other": "archivos"},
		"fr": {"one": "fichier", "other": "fichiers"},
		"pt": {"one": "arquivo", "other": "arquivos"},
		"he": {"one": "קובץ", "two": "קבצים", "many": "קבצים", "other": "קבצים"},
		"ru": {"one": "файл", "few": "файла", "many": "файлов", "other": "файла"},
		"ar": {"zero": "ملفات", "one": "ملف", "two": "ملفان", "few": "ملفات", "many": "ملفًا", "other": "ملف"},
	},
	"folders": {
		"en": {"one": "folder", "other": "folders"},
		"es": {"one": "carpeta", "other": "carpetas"},
		"fr": {"one": "dossier", "other": "dossiers"},
		"pt": {"one": "pasta", "other": "pastas"},
		"he": {"one": "תיקייה", "two": "תיקיות", "many": "תיקיות", "other": "תיקיות"},
		"ru": {"one": "папка", "few": "папки", "many": "папок", "other": "папки"},
		"ar": {"zero": "مجلدات", "one": "مجلد", "two": "مجلدان", "few": "مجلدات", "many": "مجلدًا", "other": "مجلد"},
	},
	"entries": {
		"en": {"one": "entry", "other": "entries"},
		"es": {"one": "elemento", "other": "elementos"},
		"fr": {"one": "élément", "other": "éléments"},
		"pt": {"one": "item", "other": "itens"},
		"he": {"one": "פריט", "two": "פריטים", "many": "פריטים", "other": "פריטים"},
		"ru": {"one": "элемент", "few": "элемента", "many": "элементов", "other": "элемента"},
		"ar": {"zero": "عناصر", "one": "عنصر", "two": "عنصران", "few": "عناصر", "many": "عنصرًا", "other": "عنصر"},
	},
}

// Count is the number n with its noun in the locale loc, in the noun's form for n: "2 files". A noun the mail does not count
// is written as the bare number, so a template never shows an empty count.
func Count(loc string, n int, noun string) string {
	forms, ok := countNouns[noun]
	if !ok {
		return strconv.Itoa(n)
	}
	byLang, ok := forms[loc]
	if !ok {
		byLang = forms["en"]
	}
	text, ok := byLang[pluralCategory(loc, n)]
	if !ok {
		text = byLang["other"]
	}
	return strconv.Itoa(n) + " " + text
}
