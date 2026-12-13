//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"reflect"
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
		{"allow_other", "not supported: the drive is mounted for its user only"},
		{"allow_root", "not supported: the drive is mounted for its user only"},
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
