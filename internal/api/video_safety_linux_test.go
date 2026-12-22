// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build linux

package api

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestVideoBinariesWritableByServerUserAreUnavailable(t *testing.T) {
	parallelUnlessRace(t)
	path := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(path, []byte("test binary"), 0o700); err != nil {
		t.Fatal(err)
	}
	err := videoBinariesSafe(path, path)
	if err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("safety check error = %v, want path %s", err, path)
	}
}

func TestVideoParentDirectoryChecksOwnershipAndServerGroups(t *testing.T) {
	parallelUnlessRace(t)
	if got := unsafeVideoParent(100, 200, os.ModeDir|0o750, 100, map[uint32]struct{}{}); !strings.Contains(got, "owned") {
		t.Fatalf("owned parent reason = %q", got)
	}
	groups := map[uint32]struct{}{200: {}}
	if got := unsafeVideoParent(101, 200, os.ModeDir|0o770, 100, groups); !strings.Contains(got, "groups") {
		t.Fatalf("server-group writable parent reason = %q", got)
	}
	if got := unsafeVideoParent(101, 200, os.ModeDir|0o770, 100, map[uint32]struct{}{201: {}}); got != "" {
		t.Fatalf("other-group writable parent reason = %q, want safe", got)
	}
	if got := unsafeVideoParent(101, 200, os.ModeDir|os.ModeSticky|0o1770, 100, groups); got != "" {
		t.Fatalf("sticky parent reason = %q, want safe", got)
	}
}

func TestVideoRootReasonIsSpecific(t *testing.T) {
	parallelUnlessRace(t)
	if got := videoRootSafetyReason(0); got != "the server runs as root" {
		t.Fatalf("root safety reason = %q", got)
	}
	if got := videoRootSafetyReason(os.Geteuid()); os.Geteuid() != 0 && got != "" {
		t.Fatalf("non-root safety reason = %q, want empty", got)
	}
	if os.Geteuid() == 0 {
		err := videoBinariesSafe("/usr/bin/ffmpeg")
		if err == nil || err.Error() != "the server runs as root" {
			t.Fatalf("root safety result = %v", err)
		}
	}
}

type videoOwnerInfo struct {
	os.FileInfo
	uid  uint32
	mode os.FileMode
}

func (i videoOwnerInfo) Sys() any {
	stat := *i.FileInfo.Sys().(*syscall.Stat_t)
	stat.Uid = i.uid
	return &stat
}

func (i videoOwnerInfo) Mode() os.FileMode { return i.mode }

func TestVideoPathSafeChecksResolvedSymlinkParents(t *testing.T) {
	parallelUnlessRace(t)
	serverUID := uint32(os.Geteuid())
	if serverUID == 0 {
		serverUID = 1000
	}
	targetDir := filepath.Join(t.TempDir(), "server-owned")
	if err := os.Mkdir(targetDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if uint32(os.Geteuid()) == 0 {
		if err := os.Chown(targetDir, int(serverUID), -1); err != nil {
			t.Fatal(err)
		}
	}
	target := filepath.Join(targetDir, "ffmpeg")
	if err := os.WriteFile(target, []byte("binary"), 0o755); err != nil {
		t.Fatal(err)
	}
	linkFile, err := os.CreateTemp(os.TempDir(), "selfcloud-video-link-")
	if err != nil {
		t.Fatal(err)
	}
	configured := linkFile.Name()
	if err := linkFile.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(configured); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, configured); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(configured) })

	statPath := func(path string) (os.FileInfo, error) {
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		uid := serverUID + 1
		if path == targetDir {
			uid = serverUID
		}
		return videoOwnerInfo{FileInfo: info, uid: uid, mode: info.Mode().Type() | 0o755}, nil
	}
	err = videoPathSafeWith(configured, serverUID, map[uint32]struct{}{}, statPath)
	if err == nil || !strings.Contains(err.Error(), targetDir) || !strings.Contains(err.Error(), "owned by the server user") {
		t.Fatalf("symlink safety error = %v, want refusal for resolved parent %s", err, targetDir)
	}
}

func init() {
	heavyServerTests = append(heavyServerTests,
		heavyServerTest{name: "TestVideoBinariesWritableByServerUserAreUnavailable", fn: TestVideoBinariesWritableByServerUserAreUnavailable},
		heavyServerTest{name: "TestVideoParentDirectoryChecksOwnershipAndServerGroups", fn: TestVideoParentDirectoryChecksOwnershipAndServerGroups},
		heavyServerTest{name: "TestVideoPathSafeChecksResolvedSymlinkParents", fn: TestVideoPathSafeChecksResolvedSymlinkParents},
		heavyServerTest{name: "TestVideoRootReasonIsSpecific", fn: TestVideoRootReasonIsSpecific},
	)
}
