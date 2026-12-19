#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
  printf 'usage: %s OUTPUT_DIR\n' "$0" >&2
  exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
desktop_dir="$(cd -- "$script_dir/.." && pwd)"
repo_dir="$(cd -- "$desktop_dir/.." && pwd)"
output_dir="$(mkdir -p -- "$1" && cd -- "$1" && pwd)"
version="$(git -C "$repo_dir" describe --tags --always)"
if [[ ! "$version" =~ ^[A-Za-z0-9._+-]+$ ]]; then
  printf 'error: version contains unsupported filename characters: %s\n' "$version" >&2
  exit 1
fi
for tool in go npm dpkg-deb; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'error: required tool not found: %s\n' "$tool" >&2; exit 1; }
done

build_root="$(mktemp -d "$output_dir/.linux-build.XXXXXX")"
trap 'rm -rf -- "$build_root"' EXIT
mkdir -p -- "$build_root/root"
ln -s -- "$repo_dir/go.mod" "$build_root/root/go.mod"
ln -s -- "$repo_dir/go.sum" "$build_root/root/go.sum"
ln -s -- "$repo_dir/internal" "$build_root/root/internal"
cp -a -- "$desktop_dir" "$build_root/root/desktop"

(cd -- "$build_root/root/desktop" && mkdir -p -- frontend/dist && touch -- frontend/dist/index.html)
(cd -- "$build_root/root/desktop/frontend" && npm ci && npm run build)
binary_path="$build_root/root/desktop/selfcloud-desktop"
(cd -- "$build_root/root/desktop" && CGO_ENABLED=1 GOOS=linux GOARCH=amd64 go build -tags gtk3 -trimpath -o "$binary_path" .)

appdir="$build_root/Selfcloud.AppDir"
mkdir -p -- "$appdir/usr/bin" "$appdir/usr/share/applications" "$appdir/usr/share/icons/hicolor/256x256/apps" "$appdir/usr/share/doc/selfcloud-desktop"
install -m 0755 -- "$binary_path" "$appdir/usr/bin/selfcloud-desktop"
install -m 0644 -- "$desktop_dir/build/icons/selfcloud.png" "$appdir/usr/share/icons/hicolor/256x256/apps/selfcloud.png"
install -m 0644 -- "$desktop_dir/THIRD_PARTY_NOTICES.md" "$appdir/usr/share/doc/selfcloud-desktop/THIRD_PARTY_NOTICES.md"
install -m 0644 -- "$desktop_dir/build/APPIMAGE_RUNTIME_NOTICE.md" "$appdir/usr/share/doc/selfcloud-desktop/APPIMAGE_RUNTIME_NOTICE.md"
sed 's/^Exec=selfcloud-desktop$/Exec=AppRun/' "$desktop_dir/build/selfcloud.desktop" > "$appdir/usr/share/applications/selfcloud.desktop"
ln -s -- usr/share/applications/selfcloud.desktop "$appdir/selfcloud.desktop"
ln -s -- usr/share/icons/hicolor/256x256/apps/selfcloud.png "$appdir/selfcloud.png"
cat > "$appdir/AppRun" <<'APPRUN'
#!/usr/bin/env bash
set -euo pipefail
HERE="$(dirname -- "$(readlink -f -- "$0")")"
exec "$HERE/usr/bin/selfcloud-desktop" "$@"
APPRUN
chmod 0755 "$appdir/AppRun"

appimage_version='1.9.1'
appimage_sha256='ed4ce84f0d9caff66f50bcca6ff6f35aae54ce8135408b3fa33abfc3cb384eb0'
runtime_version='20251108'
runtime_sha256='2fca8b443c92510f1483a883f60061ad09b46b978b2631c807cd873a47ec260d'
appimage_tool="$build_root/appimagetool-x86_64.AppImage"
appimage_url="https://github.com/AppImage/appimagetool/releases/download/${appimage_version}/appimagetool-x86_64.AppImage"
curl --fail --location --retry 3 --output "$appimage_tool" "$appimage_url"
printf '%s  %s\n' "$appimage_sha256" "$appimage_tool" | sha256sum --check --status || { printf 'error: appimagetool SHA-256 mismatch\n' >&2; exit 1; }
chmod 0755 "$appimage_tool"
runtime_path="$build_root/runtime-x86_64"
runtime_url="https://github.com/AppImage/type2-runtime/releases/download/${runtime_version}/runtime-x86_64"
curl --fail --location --retry 3 --output "$runtime_path" "$runtime_url"
printf '%s  %s\n' "$runtime_sha256" "$runtime_path" | sha256sum --check --status || { printf 'error: AppImage runtime SHA-256 mismatch\n' >&2; exit 1; }
appimage_path="$output_dir/selfcloud-desktop_${version}_linux_amd64.AppImage"
ARCH=x86_64 APPIMAGE_EXTRACT_AND_RUN=1 "$appimage_tool" --runtime-file "$runtime_path" "$appdir" "$appimage_path"

pkg_root="$build_root/deb-root"
mkdir -p -- "$pkg_root/usr/bin" "$pkg_root/usr/share/applications" "$pkg_root/usr/share/icons/hicolor/256x256/apps" "$pkg_root/usr/share/doc/selfcloud-desktop"
install -m 0755 -- "$binary_path" "$pkg_root/usr/bin/selfcloud-desktop"
install -m 0644 -- "$desktop_dir/build/selfcloud.desktop" "$pkg_root/usr/share/applications/selfcloud.desktop"
install -m 0644 -- "$desktop_dir/build/icons/selfcloud.png" "$pkg_root/usr/share/icons/hicolor/256x256/apps/selfcloud.png"
install -m 0644 -- "$desktop_dir/THIRD_PARTY_NOTICES.md" "$pkg_root/usr/share/doc/selfcloud-desktop/THIRD_PARTY_NOTICES.md"
mkdir -p -- "$pkg_root/DEBIAN"
deb_version="${version#v}"
if [[ ! "$deb_version" =~ ^[0-9] ]]; then
  deb_version="0+${deb_version}"
fi
cat > "$pkg_root/DEBIAN/control" <<CONTROL
Package: selfcloud-desktop
Version: ${deb_version}
Section: net
Priority: optional
Architecture: amd64
Maintainer: Selfcloud
Depends: libgtk-3-0, libwebkit2gtk-4.1-0, fuse3
Description: Selfcloud desktop client
 Sign in to a Selfcloud server and mount the drive.
CONTROL
deb_path="$output_dir/selfcloud-desktop_${version}_linux_amd64.deb"
dpkg-deb --build --root-owner-group "$pkg_root" "$deb_path"

(cd -- "$output_dir" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\0' | sort -z | xargs -0r sha256sum > SHA256SUMS)
