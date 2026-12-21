#!/usr/bin/env bash
set -euo pipefail

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"

if [[ $# -ne 1 ]]; then
  printf 'usage: %s REPO_DIR\n' "$0" >&2
  exit 2
fi

repo_dir="$1"
: "${TAG:?TAG must hold the pushed tag name}"
: "${SHA:?SHA must hold the release commit}"

version_re='^(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})$'
if [[ "$TAG" != v* || ! "${TAG#v}" =~ $version_re ]]; then
  printf 'error: tag %s is not vX.Y.Z with fields from 0 to 65535 and no leading zeros\n' "$TAG" >&2
  exit 1
fi
tag_version="${TAG#v}"
IFS='.' read -r -a fields <<<"$tag_version"
for field in "${fields[@]}"; do
  if (( 10#$field > 65535 )); then
    printf 'error: tag %s has a version field above 65535\n' "$TAG" >&2
    exit 1
  fi
done

if [[ ! "$SHA" =~ ^[0-9a-f]{40}$ ]]; then
  printf 'error: commit %s is not 40 lowercase hex digits\n' "$SHA" >&2
  exit 1
fi

if ! git -C "$repo_dir" merge-base --is-ancestor "$SHA" refs/remotes/origin/main; then
  printf 'The release commit must be on main\n' >&2
  exit 1
fi

source "$script_dir/version.sh"
version_data="$(desktop_set_package_version "$repo_dir")"
computed="${version_data%%$'\t'*}"
if [[ "$computed" != "$tag_version" ]]; then
  printf 'error: the packages would be version %s but the tag is %s\n' "$computed" "$TAG" >&2
  exit 1
fi

printf '%s\n' "$computed"
