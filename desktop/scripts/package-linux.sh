#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 1 ]]; then
  printf 'usage: %s OUTPUT_DIR\n' "$0" >&2
  exit 2
fi

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
desktop_dir="$(cd -- "$script_dir/.." && pwd)"
repo_dir="$(cd -- "$desktop_dir/.." && pwd)"
source "$script_dir/version.sh"
desktop_require_clean_tree "$repo_dir"
desktop_export_source_date_epoch "$repo_dir"
version_data="$(desktop_set_package_version "$repo_dir")"
version="${version_data%%$'\t'*}"
output_dir="$(mkdir -p -- "$1" && cd -- "$1" && pwd)"
for tool in go npm dpkg-deb dpkg-shlibdeps; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'error: required tool not found: %s\n' "$tool" >&2; exit 1; }
done

build_root="$(mktemp -d "$output_dir/.linux-build.XXXXXX")"
trap 'rm -rf -- "$build_root"' EXIT
mkdir -p -- "$build_root/root"
ln -s -- "$repo_dir/go.mod" "$build_root/root/go.mod"
ln -s -- "$repo_dir/go.sum" "$build_root/root/go.sum"
ln -s -- "$repo_dir/internal" "$build_root/root/internal"
ln -s -- "$repo_dir/release" "$build_root/root/release"
cp -a -- "$desktop_dir" "$build_root/root/desktop"

(cd -- "$build_root/root/desktop" && mkdir -p -- frontend/dist && touch -- frontend/dist/index.html)
(cd -- "$build_root/root/desktop/frontend" && npm ci && npm run build)
binary_path="$build_root/root/desktop/selfcloud-desktop"
(cd -- "$build_root/root/desktop" && CGO_ENABLED=1 GOOS=linux GOARCH=amd64 CGO_CFLAGS="-ffile-prefix-map=$build_root=." go build -tags gtk3 -trimpath -buildvcs=false -ldflags "-X github.com/shukiv/selfcloud/desktop/internal/app.Version=$version" -o "$binary_path" .)

appdir="$build_root/Selfcloud.AppDir"
mkdir -p -- "$appdir/usr/bin" "$appdir/usr/share/applications" "$appdir/usr/share/doc/selfcloud-desktop"
install -m 0755 -- "$binary_path" "$appdir/usr/bin/selfcloud-desktop"
for size in 16 24 32 48 64 128 256 512; do
  install -d -m 0755 -- "$appdir/usr/share/icons/hicolor/${size}x${size}/apps"
  install -m 0644 -- "$desktop_dir/build/icons/selfcloud-$size.png" "$appdir/usr/share/icons/hicolor/${size}x${size}/apps/selfcloud.png"
done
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
find -- "$appdir" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +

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
ARCH=x86_64 APPIMAGE_EXTRACT_AND_RUN=1 "$appimage_tool" \
  --runtime-file "$runtime_path" \
  --mksquashfs-opt -all-root \
  --mksquashfs-opt -processors --mksquashfs-opt 1 \
  "$appdir" "$appimage_path"

pkg_root="$build_root/deb-root"
mkdir -p -- "$pkg_root/usr/bin" "$pkg_root/usr/share/applications" "$pkg_root/usr/share/doc/selfcloud-desktop"
install -m 0755 -- "$binary_path" "$pkg_root/usr/bin/selfcloud-desktop"
install -m 0644 -- "$desktop_dir/build/selfcloud.desktop" "$pkg_root/usr/share/applications/selfcloud.desktop"
for size in 16 24 32 48 64 128 256 512; do
  install -d -m 0755 -- "$pkg_root/usr/share/icons/hicolor/${size}x${size}/apps"
  install -m 0644 -- "$desktop_dir/build/icons/selfcloud-$size.png" "$pkg_root/usr/share/icons/hicolor/${size}x${size}/apps/selfcloud.png"
done
install -m 0644 -- "$desktop_dir/THIRD_PARTY_NOTICES.md" "$pkg_root/usr/share/doc/selfcloud-desktop/THIRD_PARTY_NOTICES.md"
mkdir -p -- "$pkg_root/DEBIAN"
shlibdeps_dir="$build_root/shlibdeps"
shlibdeps_binary="debian/selfcloud-desktop/usr/bin/selfcloud-desktop"
mkdir -p -- "$shlibdeps_dir/debian/selfcloud-desktop/usr/bin"
install -m 0755 -- "$pkg_root/usr/bin/selfcloud-desktop" "$shlibdeps_dir/$shlibdeps_binary"
cat > "$shlibdeps_dir/debian/control" <<'CONTROL'
Source: selfcloud-desktop
Section: net
Priority: optional

Package: selfcloud-desktop
Architecture: amd64
Description: Selfcloud desktop client
 Sign in to a Selfcloud server and mount the drive.
CONTROL
shlib_depends="$(cd -- "$shlibdeps_dir" && dpkg-shlibdeps -O -e "$shlibdeps_binary" | sed -n 's/^shlibs:Depends=//p')"
if [[ -z "$shlib_depends" ]]; then
  printf 'error: dpkg-shlibdeps did not return runtime dependencies\n' >&2
  exit 1
fi
desktop_require_shlib_dependency libgtk-3-0 "$shlib_depends" || exit 1
desktop_require_shlib_dependency libwebkit2gtk-4.1-0 "$shlib_depends" || exit 1
depends="$shlib_depends, fuse3"
cat > "$pkg_root/DEBIAN/control" <<CONTROL
Package: selfcloud-desktop
Version: ${version}
Section: net
Priority: optional
Architecture: amd64
Maintainer: Selfcloud <7959559+shukiv@users.noreply.github.com>
Depends: ${depends}
Description: Selfcloud desktop client
 Sign in to a Selfcloud server and mount the drive.
CONTROL
find -- "$pkg_root" -type d -exec chmod 0755 {} +
find -- "$pkg_root" -type f -exec chmod 0644 {} +
chmod 0755 -- "$pkg_root/usr/bin/selfcloud-desktop"
find -- "$pkg_root" -exec touch -h -d "@$SOURCE_DATE_EPOCH" {} +
deb_path="$output_dir/selfcloud-desktop_${version}_linux_amd64.deb"
dpkg-deb --build --root-owner-group "$pkg_root" "$deb_path"

(cd -- "$output_dir" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\0' | sort -z | xargs -0r sha256sum > SHA256SUMS)
