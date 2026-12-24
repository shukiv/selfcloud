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

## Update check

The app asks the Selfcloud server it is configured with, once at start and then about once a day, whether a newer signed
desktop release exists. It reads only the public `/desktop/SHA256SUMS` and `/desktop/SHA256SUMS.sig`, verifies the
signature with its embedded keys, and compares the version with its own; a newer one is shown with a link that opens in
your browser. It sends no cookie, credential, user, device or install id, downloads and runs no package, and stays quiet
on any error. Turn it off with **Check for updates** in Settings; the app then makes no request at all. A development
build (version `dev`) never checks.

## Pending uploads

Files written to a mounted drive are spooled on disk first and sent in the background. The spool survives a restart and resumes the next time the drive is mounted. While files wait, the drive's row in the window shows "N files waiting to upload", and "N need attention" (with the paths and reasons) for files that cannot be retried until the user acts; the last notes, such as conflict copies and failures, show under it. The tray menu adds the same counts to the drive's entry. Turning a drive off asks first, and the files continue the next time it is mounted. Removing a drive is refused while its spool holds files: mount it and let them finish, or move them out, then remove it. Quit and Sign out, from the tray or the window, ask before they go on while any drive has waiting files.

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
modes and ownership inside the AppImage, the `.deb` and the NSIS installer inputs.

The Linux script produces an AppImage and a `.deb` with runtime dependencies derived from the executable using
`dpkg-shlibdeps`, plus fuse3. CI builds the Linux packages on Ubuntu 22.04 (glibc 2.35); the Linux packages require glibc
2.35 or newer. The AppImage carries the AppImage runtime license notice. The Windows script produces a cross-built `.exe`
and a per-user NSIS installer under LocalAppData by default. Windows mounting needs
WinFsp from <https://winfsp.dev/rel/>; neither WinFsp nor the WebView2 runtime/bootstrapper is bundled. Both scripts update
`SHA256SUMS` over the files in the output directory. CI runs these scripts on manual dispatch, pushes to `ci-desktop-*`
branches, and `vX.Y.Z` tags; branch artifacts are kept for 14 days, and a tag drafts a release for the key holder to sign.

### Making a desktop release

Push a tag `vX.Y.Z` on a commit on `main`, using a version from `0.0.0` to `65535.65535.65535` without leading zeros.
GitHub Actions builds all four packages twice from different paths, compares them byte for byte, and creates a draft
release with the packages and `SHA256SUMS`.

The signature vouches for code the key holder can rebuild, not for what GitHub built. So before signing, the key holder
rebuilds the same commit on Ubuntu 22.04, in a fresh `ubuntu:22.04` container or on a machine with the packages the
workflow installs, Node 22, and the Go version from `desktop/go.mod`. Run both scripts into one directory, then write
its sums:

```sh
bash desktop/scripts/release-sums.sh X.Y.Z <commit> <dir>
```

Compare that `SHA256SUMS` with the draft's byte for byte, for example with `cmp`. If the two differ in any way, do not
sign. If they are identical, sign on the computer that holds the private key:

```sh
ssh-keygen -Y sign -f ~/selfcloud-release-1 -n selfcloud-desktop-release SHA256SUMS
```

The desktop namespace is `selfcloud-desktop-release`, not the client's. Upload `SHA256SUMS.sig` to the draft and publish
it. No version tag exists yet; the first one waits for the owner.
