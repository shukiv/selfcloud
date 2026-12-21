#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 3 ]]; then
  printf 'usage: %s TAG SHA DIR\n' "$0" >&2
  exit 2
fi

tag="$1"
sha="$2"
dir="$3"

version_re='^(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})$'
if [[ "$tag" != v* || ! "${tag#v}" =~ $version_re ]]; then
  printf 'error: tag %s is not vX.Y.Z with fields from 0 to 65535 and no leading zeros\n' "$tag" >&2
  exit 1
fi
version="${tag#v}"
IFS='.' read -r -a fields <<<"$version"
for field in "${fields[@]}"; do
  if (( 10#$field > 65535 )); then
    printf 'error: tag %s has a version field above 65535\n' "$tag" >&2
    exit 1
  fi
done

if [[ ! "$sha" =~ ^[0-9a-f]{40}$ ]]; then
  printf 'error: commit %s is not 40 lowercase hex digits\n' "$sha" >&2
  exit 1
fi

if [[ ! -d "$dir" ]]; then
  printf 'error: %s is not a directory\n' "$dir" >&2
  exit 1
fi

expected=(
  "selfcloud-desktop_${version}_linux_amd64.AppImage"
  "selfcloud-desktop_${version}_linux_amd64.deb"
  "selfcloud-desktop_${version}_windows_amd64.exe"
  "selfcloud-desktop_${version}_windows_amd64_setup.exe"
)

entries=()
while IFS= read -r -d '' entry; do
  entries+=("${entry##*/}")
done < <(find "$dir" -mindepth 1 -maxdepth 1 -print0)

if (( ${#entries[@]} != 5 )); then
  printf 'error: %s must hold exactly five files but holds %d\n' "$dir" "${#entries[@]}" >&2
  exit 1
fi

for name in "${expected[@]}" SHA256SUMS; do
  if [[ ! -f "$dir/$name" ]]; then
    printf 'error: %s is missing from %s\n' "$name" "$dir" >&2
    exit 1
  fi
done

for name in "${entries[@]}"; do
  case "$name" in
    "${expected[0]}" | "${expected[1]}" | "${expected[2]}" | "${expected[3]}" | SHA256SUMS) ;;
    *)
      printf 'error: %s contains an unexpected entry: %s\n' "$dir" "$name" >&2
      exit 1
      ;;
  esac
done

expected_header="# selfcloud desktop release ${version} commit ${sha}"
first_line="$(head -n 1 -- "$dir/SHA256SUMS")"
if [[ "$first_line" != "$expected_header" ]]; then
  printf 'error: the first line of SHA256SUMS is %s, not %s\n' "$first_line" "$expected_header" >&2
  exit 1
fi

line_count="$(wc -l <"$dir/SHA256SUMS")"
if (( line_count != 5 )); then
  printf 'error: SHA256SUMS has %d lines, not five\n' "$line_count" >&2
  exit 1
fi

(cd -- "$dir" && sha256sum -c SHA256SUMS >&2)

for name in "${expected[@]}"; do
  printf '%s\n' "$name"
done
printf 'SHA256SUMS\n'
