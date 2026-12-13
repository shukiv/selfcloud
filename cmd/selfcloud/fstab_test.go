//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/user"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	climount "github.com/shukiv/selfcloud/internal/cli/mount"
)

func TestFstabOptions(t *testing.T) {
	flags, err := fstabFlags([]string{"-o", "ro,profile=work,folder=fld_1,cache=/tmp/cache,cache_size=12G,spool_max=2G,rw,_netdev,nofail,user,x-systemd.automount,lazytime,nolazytime,dirsync,silent,loud,nosymfollow,symfollow,mand,nomand,iversion,noiversion,owner,group,default_permissions,comment=drive,fsname=selfcloud,subtype=fuse", "-oro", "-o", "sync,defaults"})
	want := []string{"--read-only", "--profile", "work", "--folder", "fld_1", "--cache", "/tmp/cache", "--cache-size", "12G", "--spool-max", "2G", "--read-only"}
	if err != nil || !reflect.DeepEqual(flags, want) {
		t.Fatalf("flags=%v err=%v; want %v", flags, err, want)
	}
	for _, tc := range []struct{ option, want string }{
		{"allow_other", "allow_other is not supported: the drive is mounted for its user only"},
		{"allow_root", "allow_root is not supported: the drive is mounted for its user only"},
		{"foo=1", "foo"},
		{"profile=", "profile"},
	} {
		if _, err := fstabFlags([]string{"-o", tc.option}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err=%v, want mention %q", tc.option, err, tc.want)
		}
	}
}

func TestFstabMountValidatesDirectoryAndRoot(t *testing.T) {
	oldUID := fstabEUID
	fstabEUID = func() int { return 1000 }
	t.Cleanup(func() { fstabEUID = oldUID })
	for _, args := range [][]string{nil, {"relative"}} {
		var stderr bytes.Buffer
		if code := fstabMount(args, io.Discard, &stderr); code != 2 {
			t.Errorf("args %v: code=%d stderr=%q", args, code, stderr.String())
		}
	}
	fstabEUID = func() int { return 0 }
	var stderr bytes.Buffer
	if code := fstabMount([]string{"/abs"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "add setuid=USER") {
		t.Fatalf("root refusal code=%d stderr=%q", code, stderr.String())
	}
}

func TestFstabChildEnvironmentUsesRealUIDHomeAndDropsXDG(t *testing.T) {
	home := t.TempDir()
	oldLookup := fstabLookupUser
	fstabLookupUser = func(uid string) (*user.User, error) {
		if uid != strconv.Itoa(os.Getuid()) {
			t.Errorf("lookup uid=%s; want %d", uid, os.Getuid())
		}
		return &user.User{Uid: uid, HomeDir: home}, nil
	}
	t.Cleanup(func() { fstabLookupUser = oldLookup })
	t.Setenv("HOME", "/root")
	t.Setenv("XDG_CONFIG_HOME", "/x")
	t.Setenv("XDG_CACHE_HOME", "/y")
	t.Setenv("XDG_STATE_HOME", "/state")
	t.Setenv("XDG_DATA_HOME", "/data")
	env, err := fstabChildEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	got := envMap(env)
	if got["HOME"] != home {
		t.Errorf("child HOME=%q; want %q", got["HOME"], home)
	}
	for _, key := range []string{"XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME"} {
		if _, ok := got[key]; ok {
			t.Errorf("child environment retained %s", key)
		}
	}
}

func TestFstabChildEnvironmentUsesLookupWithNoParentHome(t *testing.T) {
	home := t.TempDir()
	oldLookup := fstabLookupUser
	fstabLookupUser = func(uid string) (*user.User, error) { return &user.User{Uid: uid, HomeDir: home}, nil }
	t.Cleanup(func() { fstabLookupUser = oldLookup })
	t.Setenv("HOME", "")
	env, err := fstabChildEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(env)["HOME"]; got != home {
		t.Fatalf("child HOME=%q; want %q", got, home)
	}
}

func TestFstabChildEnvironmentAlwaysUsesSystemPATH(t *testing.T) {
	home := t.TempDir()
	oldLookup := fstabLookupUser
	fstabLookupUser = func(uid string) (*user.User, error) { return &user.User{Uid: uid, HomeDir: home}, nil }
	t.Cleanup(func() { fstabLookupUser = oldLookup })
	oldPath, hadPath := os.LookupEnv("PATH")
	t.Cleanup(func() {
		if hadPath {
			_ = os.Setenv("PATH", oldPath)
		} else {
			_ = os.Unsetenv("PATH")
		}
	})
	for _, tc := range []struct {
		name  string
		value string
		unset bool
	}{
		{name: "unset", unset: true},
		{name: "untrusted", value: "/evil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unset {
				if err := os.Unsetenv("PATH"); err != nil {
					t.Fatal(err)
				}
			} else if err := os.Setenv("PATH", tc.value); err != nil {
				t.Fatal(err)
			}
			env, err := fstabChildEnvironment()
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for _, entry := range env {
				if strings.HasPrefix(entry, "PATH=") {
					count++
					if entry != "PATH="+fstabSystemPath {
						t.Errorf("child PATH entry=%q; want PATH=%s", entry, fstabSystemPath)
					}
				}
			}
			if count != 1 {
				t.Errorf("child PATH entries=%d; want exactly one", count)
			}
		})
	}
}

func TestFstabChildEnvironmentFallsBackToOwnedHome(t *testing.T) {
	home := t.TempDir()
	oldLookup := fstabLookupUser
	fstabLookupUser = func(string) (*user.User, error) { return nil, errors.New("not in passwd") }
	t.Cleanup(func() { fstabLookupUser = oldLookup })
	t.Setenv("HOME", home)
	env, err := fstabChildEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	if got := envMap(env)["HOME"]; got != home {
		t.Fatalf("child HOME=%q; want %q", got, home)
	}
}

func TestFstabChildEnvironmentRejectsMissingOrForeignHome(t *testing.T) {
	oldLookup, oldEUID, oldOwned := fstabLookupUser, fstabEUID, fstabHomeOwned
	fstabLookupUser = func(string) (*user.User, error) { return nil, errors.New("not in passwd") }
	fstabEUID = func() int { return os.Getuid() + 1 }
	fstabHomeOwned = func(string, int) bool { return false }
	t.Cleanup(func() { fstabLookupUser, fstabEUID, fstabHomeOwned = oldLookup, oldEUID, oldOwned })
	t.Setenv("HOME", "")
	var stderr bytes.Buffer
	if code := fstabMount([]string{"/abs"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), fmt.Sprintf("cannot find the home directory of uid %d", os.Getuid())) {
		t.Fatalf("missing HOME code=%d stderr=%q", code, stderr.String())
	}
	t.Setenv("HOME", t.TempDir())
	stderr.Reset()
	if code := fstabMount([]string{"/abs"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), fmt.Sprintf("cannot find the home directory of uid %d", os.Getuid())) {
		t.Fatalf("foreign HOME code=%d stderr=%q", code, stderr.String())
	}
}

func envMap(env []string) map[string]string {
	values := make(map[string]string, len(env))
	for _, entry := range env {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			values[key] = value
		}
	}
	return values
}

func TestRunFstabDispatchPreservesLS(t *testing.T) {
	oldUID := fstabEUID
	fstabEUID = func() int { return 0 }
	t.Cleanup(func() { fstabEUID = oldUID })
	var stderr bytes.Buffer
	if code := run([]string{"selfcloud", "/abs"}, io.Discard, &stderr); code != 1 || !strings.Contains(stderr.String(), "add setuid=USER") {
		t.Fatalf("fstab dispatch code=%d stderr=%q", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"ls", "/abs"}, io.Discard, &stderr); code != 2 || !strings.Contains(stderr.String(), "no server address") || strings.Contains(stderr.String(), "setuid=USER") {
		t.Fatalf("ls dispatch code=%d stderr=%q", code, stderr.String())
	}
}

func init() {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}
	switch os.Getenv("GO_FSTAB_CHILD") {
	case "ok":
		_, _ = io.WriteString(os.NewFile(3, "ready"), "ok\n")
		os.Exit(0)
	case "fail":
		_, _ = fmt.Fprintln(os.Stderr, "child mount failed")
		os.Exit(3)
	case "sleep":
		time.Sleep(time.Minute)
		os.Exit(0)
	case "eof-sleep":
		_ = os.NewFile(3, "ready").Close()
		time.Sleep(time.Minute)
		os.Exit(0)
	}
	os.Exit(4)
}

func TestFstabDetachProtocol(t *testing.T) {
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	oldExecutable, oldTimeout := fstabExecutable, fstabTimeout
	fstabExecutable = func() (string, error) { return binary, nil }
	fstabTimeout = 120 * time.Millisecond
	t.Cleanup(func() { fstabExecutable, fstabTimeout = oldExecutable, oldTimeout })
	for _, tc := range []struct {
		mode string
		want int
		text string
	}{
		{"ok", 0, ""},
		{"fail", 1, "child mount failed"},
		{"sleep", 1, "did not become ready"},
		{"eof-sleep", 1, "did not become ready"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			t.Setenv("GO_WANT_HELPER_PROCESS", "1")
			t.Setenv("GO_FSTAB_CHILD", tc.mode)
			var stderr bytes.Buffer
			if code := fstabDetach("/abs", nil, io.Discard, &stderr); code != tc.want || !strings.Contains(stderr.String(), tc.text) {
				t.Fatalf("code=%d stderr=%q; want code=%d containing %q", code, stderr.String(), tc.want, tc.text)
			}
		})
	}
}

type readyFailureServer struct{ unmountCalls int }

func (*readyFailureServer) Wait() {}
func (s *readyFailureServer) Unmount() error {
	s.unmountCalls++
	return nil
}

func TestMountReadyFailureUnmountsAndStopsFeeds(t *testing.T) {
	oldMountFUSE := mountFUSE
	fake := &readyFailureServer{}
	mountFUSE = func(_ *climount.FS, _ string) (mountedServer, error) { return fake, nil }
	t.Cleanup(func() { mountFUSE = oldMountFUSE })
	t.Setenv("SELFCLOUD_MOUNT_READY_FD", "invalid")
	server, err := mountFUSE(nil, "/unused")
	if err != nil {
		t.Fatal(err)
	}
	stopped := false
	var stderr bytes.Buffer
	if mountReadyOrCleanup(server, func() { stopped = true }, &stderr) {
		t.Fatal("invalid ready descriptor unexpectedly succeeded")
	}
	if !stopped || fake.unmountCalls != 1 || !strings.Contains(stderr.String(), "invalid mount-ready file descriptor") {
		t.Fatalf("stopped=%v unmount calls=%d stderr=%q", stopped, fake.unmountCalls, stderr.String())
	}
}

func TestMountReadySignalWritesOnlyAfterFUSEMount(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := syscall.Dup2(int(writer.Fd()), 3); err != nil {
		t.Fatal(err)
	}
	ready, err := mountReadyFile("3")
	if err != nil {
		t.Fatal(err)
	}
	if err := ready.Close(); err != nil {
		t.Fatal(err)
	}
	_ = syscall.Close(3)
	_ = writer.Close()
	got := make([]byte, 3)
	if n, err := reader.Read(got); err != nil || string(got[:n]) != "ok\n" {
		t.Fatalf("ready=%q err=%v", got[:n], err)
	}
}
