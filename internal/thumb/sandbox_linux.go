// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package thumb

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"unsafe"

	"debug/elf"
	"golang.org/x/sys/unix"
	"os"
)

// errNoLandlock is returned when the kernel has no Landlock. The child then runs with no_new_privs and its limits only.
var errNoLandlock = errors.New("landlock is not available")

// LandlockABI returns the Landlock ABI version of the running kernel, or 0 when it has none. It restricts nothing, so
// the server can call it to report what the decoder will run under.
func LandlockABI() int {
	abi, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, 0, 0, unix.LANDLOCK_CREATE_RULESET_VERSION)
	if errno != 0 {
		return 0
	}
	return int(abi)
}

// fsRights returns the file-system rights a ruleset of the given ABI can handle. The kernel refuses a bit it does
// not know, so only the bits of this ABI are set. Every handled right is denied, since no rule allows any.
func fsRights(abi int) uint64 {
	r := uint64(unix.LANDLOCK_ACCESS_FS_EXECUTE | unix.LANDLOCK_ACCESS_FS_WRITE_FILE | unix.LANDLOCK_ACCESS_FS_READ_FILE |
		unix.LANDLOCK_ACCESS_FS_READ_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_DIR | unix.LANDLOCK_ACCESS_FS_REMOVE_FILE |
		unix.LANDLOCK_ACCESS_FS_MAKE_CHAR | unix.LANDLOCK_ACCESS_FS_MAKE_DIR | unix.LANDLOCK_ACCESS_FS_MAKE_REG |
		unix.LANDLOCK_ACCESS_FS_MAKE_SOCK | unix.LANDLOCK_ACCESS_FS_MAKE_FIFO | unix.LANDLOCK_ACCESS_FS_MAKE_BLOCK |
		unix.LANDLOCK_ACCESS_FS_MAKE_SYM)
	if abi >= 2 {
		r |= unix.LANDLOCK_ACCESS_FS_REFER
	}
	if abi >= 3 {
		r |= unix.LANDLOCK_ACCESS_FS_TRUNCATE
	}
	if abi >= 5 {
		r |= unix.LANDLOCK_ACCESS_FS_IOCTL_DEV
	}
	return r
}

// landlockAttr is struct landlock_ruleset_attr: the rights handled by the ruleset. From ABI 4 it has the network
// rights too; the size passed to the kernel says whether it is there.
type landlockAttr struct {
	fs  uint64
	net uint64
}

// setNoNewPrivs sets no_new_privs on the calling thread. No exec of a set-id file can then gain privileges, and
// Landlock may be applied. It is a refusal when it fails: the child does not decode without it. Threads the runtime
// starts later inherit it; the decoder runs on one locked thread (harden), so that is the one that matters.
func setNoNewPrivs() error {
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		return fmt.Errorf("no_new_privs: %w", err)
	}
	return nil
}

// restrictFiles applies a Landlock ruleset to the calling thread: it handles every file-system right and, from ABI 4,
// the TCP bind and connect rights, and it has no rule. Afterwards the thread can open no file and connect to no
// address. It returns the ABI applied, or errNoLandlock when the kernel has none. Descriptors already open keep
// working: Landlock checks a path when it is opened, so this runs after the input and output descriptors are open.
func restrictFiles() (int, error) {
	abi := LandlockABI()
	if abi == 0 {
		return 0, errNoLandlock
	}
	attr := landlockAttr{fs: fsRights(abi)}
	size := uintptr(8)
	if abi >= 4 {
		attr.net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		size = 16
	}
	fd, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return 0, fmt.Errorf("landlock ruleset: %w", errno)
	}
	defer syscall.Close(int(fd))
	if _, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return 0, fmt.Errorf("landlock restrict: %w", errno)
	}
	return abi, nil
}

// restrictVideoFiles grants ffmpeg access only to its executables and dynamic loader files.
func restrictVideoFiles(binaries ...string) (int, error) {
	abi := LandlockABI()
	if abi == 0 {
		return 0, errNoLandlock
	}
	attr := landlockAttr{fs: fsRights(abi)}
	size := uintptr(8)
	if abi >= 4 {
		attr.net = unix.LANDLOCK_ACCESS_NET_BIND_TCP | unix.LANDLOCK_ACCESS_NET_CONNECT_TCP
		size = 16
	}
	fd, _, errno := syscall.Syscall(unix.SYS_LANDLOCK_CREATE_RULESET, uintptr(unsafe.Pointer(&attr)), size, 0)
	runtime.KeepAlive(&attr)
	if errno != 0 {
		return 0, fmt.Errorf("landlock ruleset: %w", errno)
	}
	defer syscall.Close(int(fd))
	read := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_READ_DIR)
	for _, binary := range binaries {
		if binary == "" {
			return 0, errors.New("empty video binary path")
		}
		f, err := os.Open(binary)
		if err != nil {
			return 0, fmt.Errorf("open video binary: %w", err)
		}
		rights := uint64(unix.LANDLOCK_ACCESS_FS_READ_FILE | unix.LANDLOCK_ACCESS_FS_EXECUTE)
		if err := addPathRule(int(fd), int(f.Fd()), rights); err != nil {
			f.Close()
			return 0, err
		}
		f.Close()
	}
	dynamic := false
	for _, binary := range binaries {
		if f, err := elf.Open(binary); err == nil {
			libs, _ := f.ImportedLibraries()
			dynamic = dynamic || len(libs) > 0
			for _, p := range f.Progs {
				if p.Type == elf.PT_INTERP {
					dynamic = true
					break
				}
			}
			f.Close()
		}
	}
	loaderPaths := []string{}
	loaders := []string{}
	if dynamic {
		loaderPaths = []string{"/lib", "/lib64", "/usr/lib", "/usr/lib64"}
	}
	for _, binary := range binaries {
		f, err := elf.Open(binary)
		if err != nil {
			continue
		}
		for _, p := range f.Progs {
			if p.Type == elf.PT_INTERP {
				if data, err := io.ReadAll(p.Open()); err == nil {
					loader := strings.TrimRight(string(data), "\x00")
					if loader != "" {
						loaders = append(loaders, loader)
					}
				}
			}
		}
		f.Close()
	}
	for _, loader := range loaders {
		// The kernel executes PT_INTERP before the binary entry point. Allow that exact loader to execute;
		// its containing directories and all other shared libraries remain read-only.
		resolved, err := filepath.EvalSymlinks(loader)
		if err != nil {
			resolved = loader
		}
		f, err := os.Open(resolved)
		if err != nil {
			return 0, fmt.Errorf("open dynamic loader: %w", err)
		}
		if err := addPathRule(int(fd), int(f.Fd()), unix.LANDLOCK_ACCESS_FS_READ_FILE|unix.LANDLOCK_ACCESS_FS_EXECUTE); err != nil {
			f.Close()
			return 0, err
		}
		f.Close()
	}
	for _, p := range loaderPaths {
		if _, err := os.Stat(p); err != nil {
			continue
		}
		f, err := os.Open(p)
		if err != nil {
			return 0, fmt.Errorf("open loader path: %w", err)
		}
		if err := addPathRule(int(fd), int(f.Fd()), read); err != nil {
			f.Close()
			return 0, err
		}
		f.Close()
	}
	if dynamic {
		if f, err := os.Open("/etc/ld.so.cache"); err == nil {
			if err := addPathRule(int(fd), int(f.Fd()), unix.LANDLOCK_ACCESS_FS_READ_FILE); err != nil {
				f.Close()
				return 0, err
			}
			f.Close()
		}
	}
	if _, _, errno = syscall.Syscall(unix.SYS_LANDLOCK_RESTRICT_SELF, fd, 0, 0); errno != 0 {
		return 0, fmt.Errorf("landlock restrict: %w", errno)
	}
	return abi, nil
}

func addPathRule(ruleset, pathfd int, rights uint64) error {
	rule := landlockPathBeneath{allowed: rights, parent: int32(pathfd)}
	if _, _, errno := syscall.Syscall6(unix.SYS_LANDLOCK_ADD_RULE, uintptr(ruleset), unix.LANDLOCK_RULE_PATH_BENEATH, uintptr(unsafe.Pointer(&rule)), 0, 0, 0); errno != 0 {
		return fmt.Errorf("landlock path rule: %w", errno)
	}
	runtime.KeepAlive(&rule)
	return nil
}

type landlockPathBeneath struct {
	allowed uint64
	parent  int32
	_       uint32
}

func lowerNice() error {
	if err := unix.Setpriority(unix.PRIO_PROCESS, 0, 10); err != nil {
		return fmt.Errorf("nice: %w", err)
	}
	return nil
}
func unshareNetwork() error                { return unix.Unshare(unix.CLONE_NEWUSER | unix.CLONE_NEWNET) }
func videoChildAttr() *syscall.SysProcAttr { return &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL} }

// closeVideoFD3OnExec keeps a descriptor inherited by the server out of ffprobe and ffmpeg. Their only inherited
// input is fd 0; in particular, fd 3 must not carry a server-side file or socket into either parser.
func closeVideoFD3OnExec() { syscall.CloseOnExec(3) }
