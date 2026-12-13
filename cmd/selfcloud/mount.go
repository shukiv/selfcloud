// SPDX-License-Identifier: AGPL-3.0-or-later

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/shukiv/selfcloud/internal/cli/client"
	"github.com/shukiv/selfcloud/internal/cli/cmdkit"
	"github.com/shukiv/selfcloud/internal/cli/conn"
	climount "github.com/shukiv/selfcloud/internal/cli/mount"
	"github.com/shukiv/selfcloud/internal/cli/profile"
	"github.com/shukiv/selfcloud/internal/config"
	"github.com/shukiv/selfcloud/internal/id"
)

var mountStat = os.Stat

type mountedServer interface {
	Wait()
	Unmount() error
}

var mountFUSE = func(f *climount.FS, dir string) (mountedServer, error) {
	return climount.MountFUSE(f, dir)
}

var mountRetryClock = time.Now
var mountRetrySleep = time.Sleep
var mountRetryDeadline = 80 * time.Second
var mountLogClock = time.Now

const mountRetryNotice = "selfcloud: the server is not reachable yet; trying again for up to 80 s"

var errMountFolderUnavailable = errors.New("folder does not exist or is not shared")

type mountFolderCheckError struct{ err error }

func (e *mountFolderCheckError) Error() string { return e.err.Error() }
func (e *mountFolderCheckError) Unwrap() error { return e.err }

type mountFailureLogger struct {
	mu     sync.Mutex
	stderr io.Writer
	ready  bool
}

func newMountFailureLogger(stderr io.Writer) *mountFailureLogger {
	return &mountFailureLogger{stderr: stderr}
}

func (w *mountFailureLogger) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n, err := w.stderr.Write(p)
	if !w.ready {
		for _, line := range strings.SplitAfter(string(p), "\n") {
			line = strings.TrimSuffix(line, "\n")
			if line != "" {
				_ = appendMountLogLine(line)
			}
		}
	}
	return n, err
}

func (w *mountFailureLogger) markReady() {
	w.mu.Lock()
	w.ready = true
	w.mu.Unlock()
}

func mountCommand(args []string, stdout, stderr io.Writer) int {
	helperMode := os.Getenv("SELFCLOUD_MOUNT_READY_FD") != ""
	started := time.Time{}
	var failureLog *mountFailureLogger
	if helperMode {
		started = mountRetryClock()
		failureLog = newMountFailureLogger(stderr)
		stderr = failureLog
	}
	c := cmdkit.New("mount", false, stdout, stderr)
	var folder, cache, cacheSize string
	var spoolSize string
	var readOnly bool
	c.Set.StringVar(&folder, "folder", "", "mount one folder `id` (fld_...); default: all spaces")
	c.Set.StringVar(&cache, "cache", "", "block cache `directory`")
	c.Set.StringVar(&cacheSize, "cache-size", "10GiB", "maximum block cache `size`")
	c.Set.BoolVar(&readOnly, "read-only", false, "mount without write access")
	c.Set.StringVar(&spoolSize, "spool-max", "0", "maximum local write spool `size` (0 means no fixed cap)")
	pos, code, ok := c.Parse(args)
	if !ok {
		return code
	}
	if len(pos) != 1 {
		fmt.Fprintln(stderr, "selfcloud: mount needs one directory")
		return 2
	}
	if folder != "" && !id.Valid("fld", folder) {
		fmt.Fprintln(stderr, "selfcloud: a folder is named by its fld_ id")
		return 2
	}
	cacheMax, err := parseMountSize(cacheSize)
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 2
	}
	spoolMax, err := parseMountSpoolMax(spoolSize)
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 2
	}
	abs, err := filepath.Abs(pos[0])
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: mount directory: %v\n", err)
		return 2
	}
	if err := checkMountpoint(abs); err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 2
	}
	if cache == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			fmt.Fprintf(stderr, "selfcloud: cache directory: %v\n", err)
			return 1
		}
		cache = filepath.Join(base, "selfcloud", "mount")
	}
	cn, err := c.Connect()
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 1
	}
	if folder == "" && cn.Kind != profile.KindDevice {
		fmt.Fprintln(stderr, "selfcloud: an account or admin key needs --folder, the id of the folder it is in (fld_...)")
		return 2
	}
	api := climount.NewAPI(cn.Client)
	var retryNoticeOnce sync.Once
	notifyRetry := func() {
		retryNoticeOnce.Do(func() { fmt.Fprintln(stderr, mountRetryNotice) })
	}
	readOnly, err = mountReadOnlyWithRetry(helperMode, started, func() (bool, error) {
		return mountReadOnlyFor(cn, readOnly, stderr)
	}, notifyRetry)
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: cannot check server mount features: %v\n", err)
		return 1
	}
	identity, err := mountIdentityFor(cn, readOnly)
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: cannot identify the account for the write spool: %v\n", err)
		return 1
	}
	f, err := climount.New(api, climount.Options{Folder: folder, CacheDir: cache, CacheMax: cacheMax, SpoolMax: spoolMax, ReadOnly: readOnly, Identity: identity, Notes: stderr})
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		if strings.Contains(err.Error(), "cache") {
			return 1
		}
		return 2
	}
	defer f.Close()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(signals)
	runCtx, stopFeeds := context.WithCancel(context.Background())
	defer stopFeeds()
	startFeeds := func() { go f.Run(runCtx) }
	var server mountedServer
	if folder != "" {
		server, err = mountFolderBeforeFUSE(helperMode, started, notifyRetry,
			func() error { return checkMountFolder(cn, folder) }, func() (mountedServer, error) {
				startFeeds()
				return mountFUSE(f, abs)
			})
		if errors.Is(err, errMountFolderUnavailable) {
			fmt.Fprintf(stderr, "selfcloud: folder %s does not exist or is not shared with you\n", folder)
			return 1
		}
		if err != nil {
			var checkErr *mountFolderCheckError
			if errors.As(err, &checkErr) {
				fmt.Fprintf(stderr, "selfcloud: cannot check folder %s: %v\n", folder, err)
			} else {
				fmt.Fprintf(stderr, "selfcloud: %v\n", err)
			}
			return 1
		}
	} else {
		startFeeds()
		server, err = mountFUSE(f, abs)
	}
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: %v\n", err)
		return 1
	}
	if helperMode {
		if !mountReadyOrCleanup(server, stopFeeds, stderr) {
			return 1
		}
		failureLog.markReady()
	}
	done := make(chan struct{})
	go func() { server.Wait(); close(done) }()
	writeMountedLine(stderr, helperMode, abs)
	for {
		select {
		case <-done:
			return drainMountWrites(f, signals, stderr)
		case <-signals:
			if err := server.Unmount(); err != nil {
				fmt.Fprintf(stderr, "selfcloud: %s is busy; close the programs that use it, then press Ctrl-C again\n", abs)
				for {
					select {
					case <-done:
						return drainMountWrites(f, signals, stderr)
					case <-signals:
						if err := server.Unmount(); err == nil {
							<-done
							return 0
						}
						fmt.Fprintf(stderr, "selfcloud: %s is busy; close the programs that use it, then press Ctrl-C again\n", abs)
					}
				}
			}
			<-done
			return drainMountWrites(f, signals, stderr)
		}
	}
}

func mountReadOnlyWithRetry(helperMode bool, started time.Time, check func() (bool, error), onRetry func()) (bool, error) {
	readOnly, err := check()
	if err == nil || !helperMode || !retryableMountStartupError(err) {
		return readOnly, err
	}
	if onRetry != nil {
		onRetry()
	}
	for attempt := 0; ; attempt++ {
		remaining := mountRetryDeadline - mountRetryClock().Sub(started)
		if remaining <= 0 {
			return false, err
		}
		delay := mountRetryDelay(attempt)
		if delay > remaining {
			delay = remaining
		}
		mountRetrySleep(delay)
		if mountRetryClock().Sub(started) >= mountRetryDeadline {
			return false, err
		}
		readOnly, err = check()
		if err == nil || !retryableMountStartupError(err) {
			return readOnly, err
		}
	}
}

func mountFolderBeforeFUSE(helperMode bool, started time.Time, onRetry func(), check func() error, mount func() (mountedServer, error)) (mountedServer, error) {
	_, err := mountReadOnlyWithRetry(helperMode, started, func() (bool, error) {
		return false, check()
	}, onRetry)
	if err != nil {
		var apiErr *client.APIError
		if errors.As(err, &apiErr) && (apiErr.Status == 403 || apiErr.Status == 404) {
			return nil, errMountFolderUnavailable
		}
		return nil, &mountFolderCheckError{err: err}
	}
	return mount()
}

func checkMountFolder(cn *conn.Conn, folder string) error {
	if cn == nil || cn.Client == nil {
		return errors.New("no server connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := cn.Client.Do(ctx, client.Request{
		Method: "GET",
		Path:   "/api/v1/folders/" + folder + "/children",
		Query:  url.Values{"limit": []string{"1"}},
		Accept: "application/json",
	})
	return err
}

func mountRetryDelay(attempt int) time.Duration {
	switch attempt {
	case 0:
		return time.Second
	case 1:
		return 2 * time.Second
	case 2:
		return 4 * time.Second
	default:
		return 5 * time.Second
	}
}

func retryableMountStartupError(err error) bool {
	var transport *client.TransportError
	if !errors.As(err, &transport) {
		return false
	}
	return transport.Kind == client.KindUnreachable || transport.Kind == client.KindTimeout
}

func writeMountedLine(stderr io.Writer, helperMode bool, dir string) {
	line := fmt.Sprintf("selfcloud: mounted at %s; press Ctrl-C or run `selfcloud umount DIR` to unmount", dir)
	if helperMode {
		if appendMountLogLine(line) == nil {
			return
		}
	}
	fmt.Fprintln(stderr, line)
}

func mountReadyOrCleanup(server mountedServer, stopFeeds context.CancelFunc, stderr io.Writer) bool {
	if err := mountReadyAndLog(); err == nil {
		return true
	} else {
		fmt.Fprintf(stderr, "selfcloud: prepare detached mount logging: %v\n", err)
	}
	stopFeeds()
	if err := server.Unmount(); err != nil {
		fmt.Fprintf(stderr, "selfcloud: unmount after mount-ready failure: %v\n", err)
	} else {
		server.Wait()
	}
	return false
}

func mountIdentityFor(cn *conn.Conn, readOnly bool) (string, error) {
	if readOnly {
		return "", nil
	}
	return mountIdentity(cn)
}

func mountReadOnlyFor(cn *conn.Conn, readOnly bool, stderr io.Writer) (bool, error) {
	if readOnly {
		return true, nil
	}
	if cn == nil || cn.Client == nil {
		return false, errors.New("no server connection")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := cn.Client.Do(ctx, client.Request{Method: "GET", Path: "/api/v1/info", Accept: "application/json"})
	if err != nil {
		return false, err
	}
	var info struct {
		Features []string `json:"features"`
	}
	if err := json.Unmarshal(resp.Body, &info); err != nil {
		return false, fmt.Errorf("decode server features: %w", err)
	}
	for _, feature := range info.Features {
		if feature == "upload_node_etag" {
			return false, nil
		}
	}
	fmt.Fprintln(stderr, "selfcloud: this server is too old for saving through the mount; mounted read-only")
	return true, nil
}

func mountIdentity(cn *conn.Conn) (string, error) {
	type identityReply struct {
		User *struct {
			ID string `json:"id"`
		} `json:"user"`
		Key *struct {
			ID string `json:"id"`
		} `json:"key"`
		Account *struct {
			ID string `json:"id"`
		} `json:"account"`
	}
	if cn != nil && cn.Client != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		resp, err := cn.Client.Do(ctx, client.Request{Method: "GET", Path: "/api/v1/whoami", Accept: "application/json"})
		if err == nil {
			var who identityReply
			if json.Unmarshal(resp.Body, &who) == nil {
				switch {
				case who.User != nil && who.User.ID != "":
					return cn.Client.BaseURL() + "\x00user:" + who.User.ID, nil
				case who.Key != nil && who.Key.ID != "":
					return cn.Client.BaseURL() + "\x00key:" + who.Key.ID, nil
				case who.Account != nil && who.Account.ID != "":
					return cn.Client.BaseURL() + "\x00account:" + who.Account.ID, nil
				}
			}
		}
	}
	return "", errors.New("the server did not identify this account; writes are disabled until identity can be verified")
}

func umountCommand(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: selfcloud umount DIR")
		return 0
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "selfcloud: umount needs one directory")
		return 2
	}
	abs, err := filepath.Abs(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "selfcloud: umount directory: %v\n", err)
		return 2
	}
	tool, err := exec.LookPath("fusermount3")
	if err != nil {
		tool, err = exec.LookPath("fusermount")
	}
	if err != nil {
		fmt.Fprintln(stderr, "selfcloud: umount needs fusermount3 or fusermount (install the fuse3 package)")
		return 1
	}
	cmd := exec.Command(tool, "-u", abs)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		fmt.Fprintf(stderr, "selfcloud: unmount: %v\n", err)
		return 1
	}
	return 0
}

func checkMountpoint(dir string) error {
	info, err := mountStat(dir)
	if errors.Is(err, syscall.ENOTCONN) {
		return fmt.Errorf("%s is a mount left by a process that ended; run `fusermount -u %s` first", dir, dir)
	}
	if err != nil {
		return fmt.Errorf("mount directory %s: %w", dir, err)
	}
	if !info.IsDir() {
		return fmt.Errorf("mount directory %s is not a directory", dir)
	}
	if !mountpointOwnedByCurrentUser(info) {
		return fmt.Errorf("mount directory %s is not owned by the current user", dir)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read mount directory %s: %w", dir, err)
	}
	if len(entries) != 0 {
		return fmt.Errorf("mount directory %s is not empty", dir)
	}
	return nil
}

func parseMountSize(s string) (int64, error) {
	n, err := parseMountBytes(s)
	if err != nil || n < 4*int64(config.MiB) {
		return 0, fmt.Errorf("--cache-size must be at least 4 MiB (for example, 10G)")
	}
	return n, nil
}

func parseMountSpoolMax(s string) (int64, error) {
	n, err := parseMountBytes(s)
	if err != nil {
		return 0, fmt.Errorf("--spool-max must use bytes or binary K/M/G/T units, such as 10G")
	}
	return n, nil
}

func parseMountBytes(s string) (int64, error) {
	s = strings.TrimSpace(s)
	unitAt := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
	num, unit := s, ""
	if unitAt >= 0 {
		num, unit = s[:unitAt], strings.ToLower(strings.TrimSpace(s[unitAt:]))
	}
	switch unit {
	case "k", "kb", "kib":
		unit = "KiB"
	case "m", "mb", "mib":
		unit = "MiB"
	case "g", "gb", "gib":
		unit = "GiB"
	case "t", "tb", "tib":
		unit = "TiB"
	case "", "b":
		unit = ""
	default:
		return 0, fmt.Errorf("invalid unit")
	}
	var n config.ByteSize
	if err := n.UnmarshalText([]byte(num + unit)); err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size")
	}
	return int64(n), nil
}

func drainMountWrites(f *climount.FS, signals <-chan os.Signal, stderr io.Writer) int {
	pending := f.Pending()
	if len(pending) == 0 {
		return 0
	}
	for _, p := range pending {
		if p.RetryBlocked {
			fmt.Fprintf(stderr, "selfcloud: pending %s needs attention; automatic retry is blocked (%d/%d bytes sent)\n", p.Path, p.Sent, p.Size)
		} else {
			fmt.Fprintf(stderr, "selfcloud: pending %s (%d/%d bytes sent)\n", p.Path, p.Sent, p.Size)
		}
	}
	for {
		pending = f.Pending()
		waiting := 0
		for _, p := range pending {
			if !p.RetryBlocked {
				waiting++
			}
		}
		if waiting == 0 {
			return 0
		}
		select {
		case <-signals:
			fmt.Fprintf(stderr, "selfcloud: %d files were not sent yet; they continue the next time you mount with this account\n", len(pending))
			return 0
		case <-time.After(250 * time.Millisecond):
		}
	}
}
