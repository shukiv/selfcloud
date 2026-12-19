// SPDX-License-Identifier: AGPL-3.0-or-later
package config

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/shukiv/selfcloud/internal/id"
)

func validMount(t *testing.T) Mount {
	t.Helper()
	mountID, e := NewID()
	if e != nil {
		t.Fatal(e)
	}
	m := Mount{ID: mountID, What: "drive", Name: "Selfcloud", AutoMount: true, CacheGiB: 10}
	if runtime.GOOS == "windows" {
		m.Letter = "R:"
	} else {
		m.What = "folder"
		m.FolderID = id.New("fld")
		m.Path = filepath.Join(t.TempDir(), "mount")
	}
	return m
}
func TestNewIDFormat(t *testing.T) {
	value, err := NewID()
	if err != nil {
		t.Fatal(err)
	}
	if len(value) != 12 {
		t.Fatalf("mount ID length = %d, want 12", len(value))
	}
	for _, c := range value {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			t.Fatalf("mount ID contains non-hex character %q", c)
		}
	}
}
func TestRoundTripAndMode(t *testing.T) {
	p := filepath.Join(t.TempDir(), "Selfcloud", "desktop.json")
	f := File{Version: 1, Server: "https://cloud.example", Language: "en", Theme: "dark", Mounts: []Mount{validMount(t)}}
	if e := Save(p, f); e != nil {
		t.Fatal(e)
	}
	g, e := Load(p)
	if e != nil {
		t.Fatal(e)
	}
	if g.Server != f.Server || len(g.Mounts) != 1 || g.Mounts[0] != f.Mounts[0] {
		t.Fatalf("round trip = %#v", g)
	}
	st, e := os.Stat(p)
	if e != nil {
		t.Fatal(e)
	}
	if st.Mode().Perm() != 0600 {
		t.Fatalf("file mode %o", st.Mode().Perm())
	}
	d, e := os.Stat(filepath.Dir(p))
	if e != nil {
		t.Fatal(e)
	}
	if d.Mode().Perm() != 0700 {
		t.Fatalf("directory mode %o", d.Mode().Perm())
	}
}
func TestUnknownVersionRefusedAndUntouched(t *testing.T) {
	p := filepath.Join(t.TempDir(), "desktop.json")
	old := []byte(`{"version":97,"private":"keep"}`)
	if e := os.WriteFile(p, old, 0600); e != nil {
		t.Fatal(e)
	}
	if _, e := Load(p); e == nil || !strings.Contains(e.Error(), "unsupported settings version") {
		t.Fatalf("Load error %v", e)
	}
	if e := Save(p, File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{}}); e == nil {
		t.Fatal("Save overwrote an unknown version")
	}
	got, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	if string(got) != string(old) {
		t.Fatalf("file changed: %s", got)
	}
}

func TestDriveLetterShape(t *testing.T) {
	for c := byte('A'); c <= 'Z'; c++ {
		got := driveLetter.MatchString(string([]byte{c, ':'}))
		want := c >= 'D'
		if got != want {
			t.Errorf("letter %c: accepted=%v, want %v", c, got, want)
		}
	}
}
func TestValidationSettingsAndCacheBounds(t *testing.T) {
	base := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{}}
	for _, language := range []string{"ar", "en", "es", "fr", "he", "pt", "ru"} {
		f := base
		f.Language = language
		if err := Validate(f); err != nil {
			t.Errorf("language %q rejected: %v", language, err)
		}
	}
	for _, theme := range []string{"light", "dark", "system"} {
		f := base
		f.Theme = theme
		if err := Validate(f); err != nil {
			t.Errorf("theme %q rejected: %v", theme, err)
		}
	}
	for _, size := range []int{1, 1024} {
		m := validMount(t)
		m.CacheGiB = size
		if err := Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}); err != nil {
			t.Errorf("cache size %d rejected: %v", size, err)
		}
	}
	for _, tc := range []struct {
		name   string
		change func(*File)
	}{
		{"language", func(f *File) { f.Language = "xx" }},
		{"theme", func(f *File) { f.Theme = "blue" }},
		{"cache below minimum", func(f *File) { m := validMount(t); m.CacheGiB = 0; f.Mounts = []Mount{m} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			tc.change(&f)
			if Validate(f) == nil {
				t.Fatal("invalid settings accepted")
			}
		})
	}
}
func TestWindowsRejectsDuplicateAndOccupiedDriveLetters(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows drive letters are platform-specific")
	}
	used, err := usedDrives()
	if err != nil {
		t.Fatal(err)
	}
	free := ""
	occupied := ""
	for c := byte('D'); c <= 'Z'; c++ {
		letter := string([]byte{c, ':'})
		if used&(uint32(1)<<uint(c-'A')) == 0 && free == "" {
			free = letter
		}
		if used&(uint32(1)<<uint(c-'A')) != 0 && occupied == "" {
			occupied = letter
		}
	}
	if free != "" {
		m1 := validMount(t)
		m1.Letter = free
		m2 := validMount(t)
		m2.Letter = free
		f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m1, m2}}
		assertFieldError(t, Validate(f), "letter", "mount 2: drive letter is already used by another mount")
	}
	if occupied != "" {
		m := validMount(t)
		m.Letter = occupied
		f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}
		assertFieldError(t, ValidateTarget(f, m, ""), "letter", "drive letter is already in use")
	}
}
func TestAtomicWritePreservesOldFileOnRenameFailure(t *testing.T) {
	p := filepath.Join(t.TempDir(), "desktop.json")
	old := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{}}
	if e := Save(p, old); e != nil {
		t.Fatal(e)
	}
	before, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	renameFile = func(string, string) error { return os.ErrPermission }
	defer func() { renameFile = os.Rename }()
	next := old
	next.Theme = "dark"
	if e = Save(p, next); e == nil {
		t.Fatal("expected failed rename")
	}
	after, e := os.ReadFile(p)
	if e != nil {
		t.Fatal(e)
	}
	if string(after) != string(before) {
		t.Fatal("old file changed")
	}
}
func TestValidation(t *testing.T) {
	t.Run("server", func(t *testing.T) {
		f := File{Version: 1, Server: "http://example.test", Language: "en", Theme: "system"}
		if Validate(f) == nil {
			t.Fatal("accepted remote http")
		}
	})
	t.Run("loopback server", func(t *testing.T) {
		f := File{Version: 1, Server: "http://localhost:8080", Language: "en", Theme: "system", Mounts: []Mount{}}
		if err := Validate(f); err != nil {
			t.Fatalf("rejected loopback HTTP: %v", err)
		}
	})
	t.Run("cache", func(t *testing.T) {
		m := validMount(t)
		m.CacheGiB = 1025
		f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}
		if Validate(f) == nil {
			t.Fatal("accepted invalid cache")
		}
	})
	t.Run("folder id", func(t *testing.T) {
		m := validMount(t)
		m.What = "folder"
		m.FolderID = "bad"
		if runtime.GOOS == "windows" {
			m.What = "drive"
		}
		f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}
		if Validate(f) == nil {
			t.Fatal("accepted invalid folder id")
		}
	})
	if runtime.GOOS != "windows" {
		t.Run("empty directory path", func(t *testing.T) {
			m := validMount(t)
			m.Path = t.TempDir()
			if err := ValidateTarget(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}, m, ""); err != nil {
				t.Fatalf("rejected empty directory: %v", err)
			}
		})
		t.Run("relative path", func(t *testing.T) {
			m := validMount(t)
			m.Path = "mount"
			if Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}) == nil {
				t.Fatal("accepted relative path")
			}
		})
		t.Run("unclean path", func(t *testing.T) {
			m := validMount(t)
			m.Path = t.TempDir() + string(filepath.Separator) + "a" + string(filepath.Separator) + ".." + string(filepath.Separator) + "b"
			if Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}) == nil {
				t.Fatal("accepted unclean path")
			}
		})
		t.Run("home directory", func(t *testing.T) {
			home, e := os.UserHomeDir()
			if e != nil {
				t.Fatal(e)
			}
			m := validMount(t)
			m.Path = filepath.Clean(home)
			if Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}) == nil {
				t.Fatal("accepted home directory")
			}
		})
		t.Run("file path", func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "file")
			if e := os.WriteFile(p, []byte("x"), 0600); e != nil {
				t.Fatal(e)
			}
			m := validMount(t)
			m.Path = p
			if ValidateTarget(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}, m, "") == nil {
				t.Fatal("accepted file path")
			}
		})
		t.Run("root path", func(t *testing.T) {
			m := validMount(t)
			m.Path = "/"
			if Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}) == nil {
				t.Fatal("accepted root path")
			}
		})
		t.Run("nonempty path", func(t *testing.T) {
			p := t.TempDir()
			if e := os.WriteFile(filepath.Join(p, "file"), []byte("x"), 0600); e != nil {
				t.Fatal(e)
			}
			m := validMount(t)
			m.Path = p
			if ValidateTarget(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}, m, "") == nil {
				t.Fatal("accepted nonempty directory")
			}
		})
		t.Run("overlapping paths", func(t *testing.T) {
			root := t.TempDir()
			a := filepath.Join(root, "a")
			b := filepath.Join(a, "b")
			m1 := validMount(t)
			m1.Path = a
			m2 := validMount(t)
			m2.Path = b
			f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m1, m2}}
			if Validate(f) == nil {
				t.Fatal("accepted nested mount path")
			}
			f.Mounts[0], f.Mounts[1] = f.Mounts[1], f.Mounts[0]
			if Validate(f) == nil {
				t.Fatal("accepted containing mount path")
			}
		})
	}
}

func TestLoadAllowsMountsWhoseTargetsAreInUse(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("path test is Unix-specific")
	}
	path := filepath.Join(t.TempDir(), "existing")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, "user-file"), []byte("x"), 0600); err != nil {
		t.Fatal(err)
	}
	m := validMount(t)
	m.Path = path
	f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}
	settings := filepath.Join(t.TempDir(), "desktop.json")
	if err := Save(settings, f); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(settings); err != nil {
		t.Fatalf("Load rejected an existing mount target: %v", err)
	}
}

func TestValidateRefusesDuplicateMountIDs(t *testing.T) {
	one := validMount(t)
	two := validMount(t)
	two.ID = one.ID
	f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{one, two}}
	err := Validate(f)
	if err == nil {
		t.Fatal("duplicate mount ids accepted")
	}
	var fieldErr *FieldError
	if errors.As(err, &fieldErr) {
		t.Fatalf("duplicate mount id error unexpectedly identifies field %q", fieldErr.Field)
	}
}

func TestValidationFieldErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		field string
		text  string
		mount func() Mount
	}{
		{"invalid folder id", "folder_id", "mount 1: folder id is invalid", func() Mount {
			m := validMount(t)
			m.What, m.FolderID = "folder", "bad"
			return m
		}},
		{"drive folder id", "folder_id", "mount 1: whole drive cannot have a folder id", func() Mount {
			m := validMount(t)
			m.What, m.FolderID = "drive", id.New("fld")
			return m
		}},
		{"name required", "name", "mount 1: name is required", func() Mount {
			m := validMount(t)
			m.Name = "  "
			return m
		}},
		{"cache size", "cache_gib", "mount 1: cache size must be 1..1024 GiB", func() Mount {
			m := validMount(t)
			m.CacheGiB = 0
			return m
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{tc.mount()}})
			assertFieldError(t, err, tc.field, tc.text)
		})
	}

	t.Run("letter", func(t *testing.T) {
		m := validMount(t)
		want := "mount 1: drive letter is not used on this OS"
		if runtime.GOOS == "windows" {
			m.Letter = "C:"
			want = "mount 1: letter must be D: through Z:"
		} else {
			m.Letter = "D:"
		}
		err := Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}})
		assertFieldError(t, err, "letter", want)
	})

	if runtime.GOOS != "windows" {
		t.Run("path", func(t *testing.T) {
			m := validMount(t)
			m.Path = "relative"
			err := Validate(File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}})
			assertFieldError(t, err, "path", "mount 1: path must be absolute")
		})
		t.Run("target path is not a directory", func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(p, []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
			m := validMount(t)
			m.Path = p
			f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}
			assertFieldError(t, ValidateTarget(f, m, ""), "path", "mount path is not a directory")
		})
		t.Run("target path is not empty", func(t *testing.T) {
			p := t.TempDir()
			if err := os.WriteFile(filepath.Join(p, "file"), []byte("x"), 0600); err != nil {
				t.Fatal(err)
			}
			m := validMount(t)
			m.Path = p
			f := File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{m}}
			assertFieldError(t, ValidateTarget(f, m, ""), "path", "mount directory is not empty")
		})
	}
}

func assertFieldError(t *testing.T, err error, field, text string) {
	t.Helper()
	var fieldErr *FieldError
	if !errors.As(err, &fieldErr) {
		t.Fatalf("error %v is not a FieldError", err)
	}
	if fieldErr.Field != field {
		t.Errorf("field = %q, want %q", fieldErr.Field, field)
	}
	if err.Error() != text {
		t.Errorf("error text = %q, want %q", err.Error(), text)
	}
}

func TestChangePreservesConcurrentIndependentUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "desktop.json")
	if err := Save(path, File{Version: 1, Language: "en", Theme: "system", Mounts: []Mount{}}); err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	var workers sync.WaitGroup
	workers.Add(2)
	for _, update := range []func(*File) error{
		func(f *File) error { f.Server = "https://cloud.example"; time.Sleep(10 * time.Millisecond); return nil },
		func(f *File) error { f.Language = "he"; time.Sleep(10 * time.Millisecond); return nil },
	} {
		go func(update func(*File) error) {
			defer workers.Done()
			<-start
			if err := Change(path, update); err != nil {
				t.Error(err)
			}
		}(update)
	}
	close(start)
	workers.Wait()
	f, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if f.Server != "https://cloud.example" || f.Language != "he" {
		t.Fatalf("concurrent update lost: server=%q language=%q", f.Server, f.Language)
	}
}
