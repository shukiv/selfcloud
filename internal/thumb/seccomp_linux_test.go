// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func seccompTestHelper() int {
	dir := os.Getenv("VTH_TMPDIR")
	path := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
		return 1
	}
	fd, err := unix.Open(path, unix.O_RDWR, 0)
	if err != nil {
		return 2
	}
	defer unix.Close(fd)
	if err := setNoNewPrivs(); err != nil {
		return 3
	}
	if err := installVideoSeccomp(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 4
	}
	check := func(name string, err error, want error) bool {
		if !errors.Is(err, want) {
			fmt.Fprintf(os.Stderr, "%s error = %v, want %v\n", name, err, want)
			return false
		}
		fmt.Fprintf(os.Stdout, "%s=denied\n", name)
		return true
	}
	if !check("truncate", unix.Truncate(path, 0), unix.EPERM) {
		return 5
	}
	if !check("ftruncate", unix.Ftruncate(fd, 0), unix.EPERM) {
		return 6
	}
	if !check("open-trunc", openWithTrunc(path), unix.EPERM) {
		return 7
	}
	if !check("openat-trunc", openatWithTrunc(path), unix.EPERM) {
		return 8
	}
	if runtime.GOARCH == "amd64" && !check("creat", checkCreat(path), unix.EPERM) {
		return 9
	}
	if !check("openat2", checkOpenat2(), unix.ENOSYS) {
		return 10
	}
	if !check("socket-inet", socketErr(unix.AF_INET, unix.SOCK_DGRAM), unix.EPERM) {
		return 11
	}
	if !check("socket-unix", socketErr(unix.AF_UNIX, unix.SOCK_STREAM), unix.EPERM) {
		return 12
	}
	if !check("socketpair", socketpairErr(), unix.EPERM) {
		return 13
	}
	if !check("io-uring", ioUringErr(), unix.EPERM) {
		return 14
	}
	if _, err := unix.Seek(fd, 0, 0); err != nil {
		return 15
	}
	if err := openPlain(path); err != nil {
		return 24
	}
	plainAtFD, err := unix.Openat(unix.AT_FDCWD, path, unix.O_RDONLY, 0)
	if err != nil {
		return 25
	}
	_ = unix.Close(plainAtFD)
	if _, err := unix.Write(fd, []byte("keep")); err != nil {
		return 16
	}
	if _, err := unix.Seek(fd, 0, 0); err != nil {
		return 17
	}
	buf := make([]byte, 4)
	if _, err := unix.Read(fd, buf); err != nil || string(buf) != "keep" {
		return 18
	}
	newPath := filepath.Join(dir, "new.txt")
	newFD, err := unix.Open(newPath, unix.O_CREAT|unix.O_EXCL|unix.O_WRONLY, 0o600)
	if err != nil {
		return 19
	}
	_, err = unix.Write(newFD, []byte("new"))
	_ = unix.Close(newFD)
	if err != nil {
		return 20
	}
	pipe := [2]int{}
	if err := unix.Pipe2(pipe[:], 0); err != nil {
		return 21
	}
	defer unix.Close(pipe[0])
	defer unix.Close(pipe[1])
	if _, err := unix.Write(pipe[1], []byte("p")); err != nil {
		return 22
	}
	b := make([]byte, 1)
	if _, err := unix.Read(pipe[0], b); err != nil || string(b) != "p" {
		return 23
	}
	fmt.Fprintln(os.Stdout, "read-write-open-pipe=allowed")
	return 0
}

func socketErr(domain, typ int) error {
	fd, err := unix.Socket(domain, typ, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return err
}

func openatWithTrunc(path string) error {
	fd, err := unix.Openat(unix.AT_FDCWD, path, unix.O_WRONLY|unix.O_TRUNC, 0)
	if fd >= 0 {
		_ = unix.Close(fd)
	}
	return err
}

func socketpairErr() error {
	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		_ = unix.Close(fds[0])
		_ = unix.Close(fds[1])
	}
	return err
}
func ioUringErr() error {
	_, _, errno := unix.Syscall(unix.SYS_IO_URING_SETUP, 1, 0, 0)
	if errno != 0 {
		return errno
	}
	return nil
}
func checkOpenat2() error {
	_, _, errno := unix.Syscall6(unix.SYS_OPENAT2, ^uintptr(0), 0, 0, 0, 0, 0)
	return errno
}

func TestVideoSeccompFilterBlocksDangerousSyscalls(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skipf("SKIP: no seccomp audit architecture for %s", runtime.GOARCH)
	}
	cmd := exec.Command(os.Args[0], "seccomp-probe")
	cmd.Env = []string{"VTH_TMPDIR=" + t.TempDir()}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("seccomp helper: %v, output %s", err, out)
	}
	names := []string{"truncate", "ftruncate", "open-trunc", "openat-trunc", "openat2", "socket-inet", "socket-unix", "socketpair", "io-uring", "read-write-open-pipe=allowed"}
	if runtime.GOARCH == "amd64" {
		names = append(names, "creat")
	}
	for _, name := range names {
		if !strings.Contains(string(out), name) {
			t.Errorf("filter helper output misses %q: %s", name, out)
		}
	}
	data, err := os.ReadFile(filepath.Join(cmd.Env[0][len("VTH_TMPDIR="):], "keep.txt"))
	if err != nil || string(data) != "keep" {
		t.Errorf("truncation changed file: %q, %v", data, err)
	}
}

func TestVideoSeccompProgramStartsWithArchCheck(t *testing.T) {
	if runtime.GOARCH != "amd64" && runtime.GOARCH != "arm64" {
		t.Skipf("SKIP: no seccomp audit architecture for %s", runtime.GOARCH)
	}
	arch := uint32(unix.AUDIT_ARCH_X86_64)
	wantLen := 35
	if runtime.GOARCH == "arm64" {
		arch, wantLen = unix.AUDIT_ARCH_AARCH64, 26
	}
	program := videoSeccompProgram(arch)
	if len(program) != wantLen {
		t.Fatalf("BPF instruction count = %d, want %d", len(program), wantLen)
	}
	if program[0].Code != unix.BPF_LD|unix.BPF_W|unix.BPF_ABS || program[0].K != 4 || program[1].K != arch || program[2].K != unix.SECCOMP_RET_KILL_PROCESS {
		t.Fatalf("BPF program does not check architecture first: %#v", program[:3])
	}
}
