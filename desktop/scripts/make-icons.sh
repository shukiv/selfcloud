#!/usr/bin/env bash
# Generated icons are committed; rerun after changing selfcloud-icon.svg or selfcloud-icon-small.svg.
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
desktop_dir="$(cd -- "$script_dir/.." && pwd)"
icon_dir="$desktop_dir/build/icons"

command -v rsvg-convert >/dev/null 2>&1 || { printf 'error: required tool not found: rsvg-convert\n' >&2; exit 1; }
if command -v magick >/dev/null 2>&1; then
  convert_tool=magick
elif command -v convert >/dev/null 2>&1; then
  convert_tool=convert
else
  printf 'error: required tool not found: magick or convert\n' >&2
  exit 1
fi

mkdir -p -- "$icon_dir"
render() {
  rsvg-convert -w "$2" -h "$2" "$1"
}

for size in 16 24 32 48; do
  render "$icon_dir/selfcloud-icon-small.svg" "$size" > "$icon_dir/selfcloud-$size.png"
done
for size in 64 128 256 512; do
  render "$icon_dir/selfcloud-icon.svg" "$size" > "$icon_dir/selfcloud-$size.png"
done
cp -- "$icon_dir/selfcloud-256.png" "$icon_dir/selfcloud.png"
cp -- "$icon_dir/selfcloud-64.png" "$desktop_dir/icon.png"

"$convert_tool" \
  "$icon_dir/selfcloud-16.png" "$icon_dir/selfcloud-24.png" "$icon_dir/selfcloud-32.png" \
  "$icon_dir/selfcloud-48.png" "$icon_dir/selfcloud-64.png" "$icon_dir/selfcloud-128.png" \
  "$icon_dir/selfcloud-256.png" "$icon_dir/selfcloud.ico"
