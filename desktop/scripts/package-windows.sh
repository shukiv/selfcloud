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
windows_version="${version_data#*$'\t'}"
output_dir="$(mkdir -p -- "$1" && cd -- "$1" && pwd)"
for tool in go npm makensis; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'error: required tool not found: %s\n' "$tool" >&2; exit 1; }
done

build_root="$(mktemp -d "$output_dir/.windows-build.XXXXXX")"
trap 'rm -rf -- "$build_root"' EXIT
mkdir -p -- "$build_root/root"
ln -s -- "$repo_dir/go.mod" "$build_root/root/go.mod"
ln -s -- "$repo_dir/go.sum" "$build_root/root/go.sum"
ln -s -- "$repo_dir/internal" "$build_root/root/internal"
ln -s -- "$repo_dir/release" "$build_root/root/release"
cp -a -- "$desktop_dir" "$build_root/root/desktop"

(cd -- "$build_root/root/desktop" && mkdir -p -- frontend/dist && touch -- frontend/dist/index.html)
(cd -- "$build_root/root/desktop/frontend" && npm ci && npm run build)
exe_path="$output_dir/selfcloud-desktop_${version}_windows_amd64.exe"
installer_path="$output_dir/selfcloud-desktop_${version}_windows_amd64_setup.exe"
info_path="$build_root/windows-info.json"
sed "s/@WINDOWS_VERSION@/$windows_version/g" "$desktop_dir/build/windows/info.json" > "$info_path"
(cd -- "$build_root/root/desktop" && go run -tags gtk3 github.com/wailsapp/wails/v3/cmd/wails3@v3.1.0 generate syso -arch amd64 -icon "$desktop_dir/build/icons/selfcloud.ico" -manifest "$desktop_dir/build/windows/selfcloud.manifest" -info "$info_path" -out "$build_root/root/desktop/wails_windows_amd64.syso")
(cd -- "$build_root/root/desktop" && GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -buildvcs=false -ldflags "-H windowsgui -X github.com/shukiv/selfcloud/desktop/internal/app.Version=$version" -o "$exe_path" .)
notices_file="$build_root/THIRD_PARTY_NOTICES.md"
icon_file="$build_root/selfcloud.ico"
cp -- "$desktop_dir/THIRD_PARTY_NOTICES.md" "$notices_file"
cp -- "$desktop_dir/build/icons/selfcloud.ico" "$icon_file"
touch -h -d "@$SOURCE_DATE_EPOCH" "$exe_path" "$notices_file" "$icon_file"
makensis -V4 \
  -DOUTPUT_FILE="$installer_path" \
  -DAPP_EXE="$exe_path" \
  -DNOTICES_FILE="$notices_file" \
  -DICON_FILE="$icon_file" \
  -DAPP_VERSION="$version" \
  "$desktop_dir/build/installer.nsi"

(cd -- "$output_dir" && find . -maxdepth 1 -type f ! -name SHA256SUMS -printf '%f\0' | sort -z | xargs -0r sha256sum > SHA256SUMS)
