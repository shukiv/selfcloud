#!/usr/bin/env bash
# Generated icons are committed; rerun after changing selfcloud-mark.svg.
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
desktop_dir="$(cd -- "$script_dir/.." && pwd)"
repo_dir="$(cd -- "$desktop_dir/.." && pwd)"
source_svg="$repo_dir/internal/web/brand/selfcloud-mark.svg"
icon_dir="$desktop_dir/build/icons"

for tool in rsvg-convert convert; do
  command -v "$tool" >/dev/null 2>&1 || { printf 'error: required tool not found: %s\n' "$tool" >&2; exit 1; }
done

mkdir -p -- "$icon_dir"
rsvg-convert --width 256 --height 256 "$source_svg" > "$icon_dir/selfcloud.png"
convert "$icon_dir/selfcloud.png" -define icon:auto-resize=16,32,48,256 "$icon_dir/selfcloud.ico"
