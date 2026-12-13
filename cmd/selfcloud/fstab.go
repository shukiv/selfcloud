//go:build linux

// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

var fstabEUID = os.Geteuid
var fstabExecutable = os.Executable
var fstabTimeout = 90 * time.Second
var fstabCommand = exec.Command
var fstabLookupUser = user.LookupId

const fstabSystemPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

var fstabHomeOwned = func(home string, uid int) bool {
	info, err := os.Stat(home)
	if err != nil || !info.IsDir() {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Uid == uint32(uid)
}

func fstabMount(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "usage: selfcloud selfcloud DIR [-o OPTS]")
		return 2
	}
	dir := args[0]
	if !filepath.IsAbs(dir) {
		fmt.Fprintln(stderr, "selfcloud: fstab mount directory must be absolute")
		return 2
	}
	flags, err := fstabFlags(args[1:])
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 2
	}
	if fstabEUID() == 0 {
		fmt.Fprintln(stderr, "selfcloud: run it as the drive's user: add setuid=USER to the fstab options")
		return 1
	}
	return fstabDetach(dir, flags, stdout, stderr)
}

func fstabFlags(args []string) ([]string, error) {
	var opts []string
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case arg == "-o":
			i++
			if i == len(args) {
				return nil, errors.New("-o needs an option list")
			}
			opts = append(opts, strings.Split(args[i], ",")...)
		case strings.HasPrefix(arg, "-o") && len(arg) > 2:
			opts = append(opts, strings.Split(arg[2:], ",")...)
		default:
			return nil, fmt.Errorf("unexpected argument %q", arg)
		}
	}
	var flags []string
	for _, opt := range opts {
		if opt == "" {
			return nil, errors.New("empty fstab option")
		}
		name, value, hasValue := strings.Cut(opt, "=")
		if hasValue && value == "" {
			return nil, fmt.Errorf("option %s needs a value", name)
		}
		switch name {
		case "ro":
			flags = append(flags, "--read-only")
		case "profile", "folder", "cache", "cache_size", "spool_max":
			if !hasValue {
				return nil, fmt.Errorf("option %s needs a value", name)
			}
			flagName := map[string]string{"profile": "--profile", "folder": "--folder", "cache": "--cache", "cache_size": "--cache-size", "spool_max": "--spool-max"}[name]
			flags = append(flags, flagName, value)
		case "rw", "dev", "nodev", "suid", "nosuid", "exec", "noexec", "atime", "noatime", "relatime", "strictatime", "diratime", "nodiratime", "lazytime", "nolazytime", "dirsync", "sync", "async", "defaults", "silent", "loud", "nosymfollow", "symfollow", "mand", "nomand", "iversion", "noiversion", "owner", "group", "default_permissions", "_netdev", "nofail", "auto", "noauto", "user", "nouser", "users":
		case "comment", "fsname", "subtype":
			if !hasValue {
				return nil, fmt.Errorf("option %s needs a value", name)
			}
		case "allow_other", "allow_root":
			return nil, fmt.Errorf("%s is not supported: the drive is mounted for its user only", name)
		default:
			if strings.HasPrefix(name, "x-") {
				continue
			}
			return nil, fmt.Errorf("unsupported fstab option %s", name)
		}
	}
	return flags, nil
}

func fstabDetach(dir string, flags []string, stdout, stderr io.Writer) int {
	env, err := fstabChildEnvironment()
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 1
	}
	executable, err := fstabExecutable()
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: locate executable: %v\n", err)
		return 1
	}
	reader, writer, err := os.Pipe()
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: create mount-ready pipe: %v\n", err)
		return 1
	}
	defer reader.Close()
	args := append([]string{"mount"}, flags...)
	args = append(args, dir)
	cmd := fstabCommand(executable, args...)
	cmd.ExtraFiles = []*os.File{writer}
	cmd.Env = env
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = nil, stdout, stderr
	if err := cmd.Start(); err != nil {
		writer.Close()
		fmt.Fprintf(stderr, "selfcloud: start detached mount: %v\n", err)
		return 1
	}
	_ = writer.Close()
	ready := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(reader).ReadString('\n')
		ready <- line
	}()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	timer := time.NewTimer(fstabTimeout)
	defer timer.Stop()
	select {
	case line := <-ready:
		if line == "ok\n" {
			return 0
		}
		select {
		case <-done:
		case <-timer.C:
			_ = cmd.Process.Kill()
			<-done
			fmt.Fprintf(stderr, "selfcloud: mount did not become ready within %s\n", fstabTimeout)
		}
		return 1
	case <-done:
		return 1
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-done
		fmt.Fprintf(stderr, "selfcloud: mount did not become ready within %s\n", fstabTimeout)
		return 1
	}
}

func fstabChildEnvironment() ([]string, error) {
	uid := os.Getuid()
	account, err := fstabLookupUser(strconv.Itoa(uid))
	var home string
	if err == nil && account != nil {
		home = account.HomeDir
		if home == "" || !filepath.IsAbs(home) {
			return nil, fmt.Errorf("cannot find the home directory of uid %d", uid)
		}
	} else {
		home = os.Getenv("HOME")
		if home == "" || !filepath.IsAbs(home) || !fstabHomeOwned(home, uid) {
			return nil, fmt.Errorf("cannot find the home directory of uid %d", uid)
		}
	}
	var env []string
	for _, entry := range os.Environ() {
		key, _, _ := strings.Cut(entry, "=")
		switch key {
		case "HOME", "PATH", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_STATE_HOME", "XDG_DATA_HOME", "SELFCLOUD_MOUNT_READY_FD":
			continue
		default:
			env = append(env, entry)
		}
	}
	env = append(env, "HOME="+home, "PATH="+fstabSystemPath, "SELFCLOUD_MOUNT_READY_FD=3")
	return env, nil
}

func mountReadyAndLog() error {
	fdText := os.Getenv("SELFCLOUD_MOUNT_READY_FD")
	_ = os.Unsetenv("SELFCLOUD_MOUNT_READY_FD")
	ready, err := mountReadyPipe(fdText)
	if err != nil {
		return err
	}
	logFile, logErr := openMountLog()
	if _, err := io.WriteString(ready, "ok\n"); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		_ = ready.Close()
		return fmt.Errorf("write mount-ready signal: %w", err)
	}
	if err := ready.Close(); err != nil {
		if logFile != nil {
			_ = logFile.Close()
		}
		return fmt.Errorf("close mount-ready pipe: %w", err)
	}
	if logErr != nil {
		return nil
	}
	_ = syscall.Dup3(int(logFile.Fd()), 1, 0)
	_ = syscall.Dup3(int(logFile.Fd()), 2, 0)
	_ = logFile.Close()
	return nil
}

func openMountLog() (*os.File, error) {
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		return nil, fmt.Errorf("find user cache directory: %w", err)
	}
	logDir := filepath.Join(cacheDir, "selfcloud")
	if err := os.MkdirAll(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("create mount log directory: %w", err)
	}
	if err := os.Chmod(logDir, 0o700); err != nil {
		return nil, fmt.Errorf("secure mount log directory: %w", err)
	}
	logFile, err := os.OpenFile(filepath.Join(logDir, "mount.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open mount log: %w", err)
	}
	if err := logFile.Chmod(0o600); err != nil {
		_ = logFile.Close()
		return nil, fmt.Errorf("secure mount log: %w", err)
	}
	return logFile, nil
}

func appendMountLogLine(message string) error {
	logFile, err := openMountLog()
	if err != nil {
		return err
	}
	defer logFile.Close()
	line := mountLogClock().UTC().Format(time.RFC3339) + " " + message + "\n"
	if _, err := io.WriteString(logFile, line); err != nil {
		return fmt.Errorf("append mount log: %w", err)
	}
	return nil
}

func mountReadyFile(fdText string) (*os.File, error) {
	ready, err := mountReadyPipe(fdText)
	if err != nil {
		return nil, err
	}
	if _, err := io.WriteString(ready, "ok\n"); err != nil {
		_ = ready.Close()
		return nil, fmt.Errorf("write mount-ready signal: %w", err)
	}
	return ready, nil
}

func mountReadyPipe(fdText string) (*os.File, error) {
	var fd int
	if _, err := fmt.Sscan(fdText, &fd); err != nil || fd < 3 {
		return nil, errors.New("invalid mount-ready file descriptor")
	}
	ready := os.NewFile(uintptr(fd), "mount-ready")
	return ready, nil
}
