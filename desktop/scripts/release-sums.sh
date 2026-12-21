#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 3 ]]; then
  printf 'usage: %s VERSION COMMIT DIR\n' "$0" >&2
  exit 2
fi

version="$1"
commit="$2"
dir="$3"

version_re='^(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})$'
if [[ ! "$version" =~ $version_re ]]; then
  printf 'error: version %s is not a plain X.Y.Z without leading zeros\n' "$version" >&2
  exit 1
fi
IFS='.' read -r -a fields <<<"$version"
for field in "${fields[@]}"; do
  if (( 10#$field > 65535 )); then
    printf 'error: version field %s is above 65535\n' "$field" >&2
    exit 1
  fi
done

if [[ ! "$commit" =~ ^[0-9a-f]{40}$ ]]; then
  printf 'error: commit %s is not 40 lowercase hex digits\n' "$commit" >&2
  exit 1
fi

if [[ ! -d "$dir" ]]; then
  printf 'error: %s is not a directory\n' "$dir" >&2
  exit 1
fi

appimage="selfcloud-desktop_${version}_linux_amd64.AppImage"
deb="selfcloud-desktop_${version}_linux_amd64.deb"
exe="selfcloud-desktop_${version}_windows_amd64.exe"
setup="selfcloud-desktop_${version}_windows_amd64_setup.exe"

for name in "$appimage" "$deb" "$exe" "$setup"; do
  if [[ ! -f "$dir/$name" ]]; then
    printf 'error: the package %s is missing from %s\n' "$name" "$dir" >&2
    exit 1
  fi
done

while IFS= read -r -d '' entry; do
  name="${entry##*/}"
  case "$name" in
    "$appimage" | "$deb" | "$exe" | "$setup" | SHA256SUMS) ;;
    *)
      printf 'error: %s contains an unexpected entry: %s\n' "$dir" "$name" >&2
      exit 1
      ;;
  esac
done < <(find "$dir" -mindepth 1 -maxdepth 1 -print0)

tmp="$(mktemp "$dir/.SHA256SUMS.XXXXXX")"
trap 'rm -f -- "$tmp"' EXIT

{
  printf '# selfcloud desktop release %s commit %s\n' "$version" "$commit"
  (cd -- "$dir" && LC_ALL=C sha256sum -- "$appimage" "$deb" "$exe" "$setup" | LC_ALL=C sort -k 2,2)
} >"$tmp"

mv -f -- "$tmp" "$dir/SHA256SUMS"
trap - EXIT
