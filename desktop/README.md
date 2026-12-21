# Selfcloud Desktop

Selfcloud Desktop signs in to a Selfcloud server and mounts the drive: on Linux in a folder through FUSE, on Windows on a
drive letter (R: by default) through WinFsp. It stores device tokens in the operating system keychain and keeps mount
settings in the per-user configuration directory.

## Build

Install Go 1.26, Node.js, npm, and the native dependencies for Wails v3. On Linux install GTK3 development files and
WebKitGTK 4.1 development files; this build uses the `gtk3` tag.

```sh
cd desktop/frontend
npm ci
npm run build
cd ..
go run github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0 generate bindings -ts -i -b -f '-tags gtk3'
go build -tags gtk3 -o selfcloud-desktop .
```

For Windows, install WebView2 Runtime on the computer (Windows 10 21H2 and Windows 11 normally include it), then
cross-build from Linux with:

```sh
GOOS=windows CGO_ENABLED=0 go build -trimpath -ldflags "-H windowsgui" -o selfcloud-desktop.exe .
```

No WebView2 bootstrapper or runtime is bundled. If WebView2 is missing, install Microsoft's WebView2 Runtime separately.

Mounting on Windows needs WinFsp on the computer: download it from <https://winfsp.dev/rel/>. The app does not bundle it.
On Windows the mounted files are owner-only: other accounts on the same computer cannot open them.

The root module does not include this nested module in its build or test commands.

## About notices

WinFsp - Windows File System Proxy, Copyright (C) Bill Zissimopoulos. See <https://github.com/winfsp/winfsp>.

Regenerate the third-party notices after changing Go or frontend dependencies with:

```sh
cd desktop
node scripts/generate-third-party-notices.mjs
```

The frontend build copies `THIRD_PARTY_NOTICES.md` into the embedded asset bundle. The notice check runs as part of `cd desktop/frontend && npm test`.

## Packages

The packaging scripts build unsigned x86_64 Linux and Windows artifacts into the output directory you pass. They build the
frontend and desktop binary from a temporary source copy, so their persistent outputs are limited to that directory. Both
scripts share a version helper: the nearest `vX.Y.Z` tag yields `X.Y.Z` at the tag and `X.Y.Z-dev.N` between tags; without
a matching tag, the version is `0.0.0-dev.N`, where `N` is the commit count. The Windows file version is `X.Y.Z.N`, with
`N` set to zero at the tag. On Linux, install Go 1.26, Node.js, npm, GTK3 and WebKitGTK
4.1 development files, `fuse3`, and `dpkg-deb`; `package-linux.sh` downloads appimagetool 1.9.1 and its pinned type-2
runtime and checks SHA-256 values for both. On Linux, `package-windows.sh` also needs `makensis`.

```sh
bash desktop/scripts/package-linux.sh dist/desktop
bash desktop/scripts/package-windows.sh dist/desktop
```

The packages are reproducible from the commit: both scripts refuse a working tree with changes to tracked files, take
`SOURCE_DATE_EPOCH` from the HEAD commit time, build with `-trimpath` and without VCS stamping, and fix the file times,
modes and ownership inside the AppImage, the `.deb` and the NSIS installer inputs. To check it, clone the same commit
twice into different paths, run both scripts once in each clone into its own output directory, and `cmp` each pair of
files: with the same toolchain the AppImage, the `.deb`, the portable `.exe` and the setup `.exe` are byte-identical.

The Linux script produces an AppImage and a `.deb` with runtime dependencies derived from the executable using
`dpkg-shlibdeps`, plus fuse3. CI builds the Linux packages on Ubuntu 22.04 (glibc 2.35); the Linux packages require glibc
2.35 or newer. The AppImage carries the AppImage runtime license notice. The Windows script produces a cross-built `.exe`
and a per-user NSIS installer under LocalAppData by default. Windows mounting needs
WinFsp from <https://winfsp.dev/rel/>; neither WinFsp nor the WebView2 runtime/bootstrapper is bundled. Both scripts update
`SHA256SUMS` over the files in the output directory. CI runs these scripts on manual dispatch or pushes to `ci-desktop-*`
branches and retains the unsigned artifacts for 14 days; it does not publish them.
