#!/usr/bin/env bash

# Change this helper if the owner chooses a different package version scheme.
desktop_set_package_version() {
  local repo_dir="$1"
  local describe_output matching_tags major minor patch distance version windows_version

  if describe_output="$(git -C "$repo_dir" describe --tags --long --match 'v[0-9]*.[0-9]*.[0-9]*' 2>/dev/null)"; then
    if [[ ! "$describe_output" =~ ^v([0-9]+)\.([0-9]+)\.([0-9]+)-([0-9]+)-g[[:xdigit:]]+$ ]]; then
      printf 'error: git describe returned an unsupported version: %s\n' "$describe_output" >&2
      return 1
    fi
    major="${BASH_REMATCH[1]}"
    minor="${BASH_REMATCH[2]}"
    patch="${BASH_REMATCH[3]}"
    distance="${BASH_REMATCH[4]}"
  else
    matching_tags="$(git -C "$repo_dir" tag --list 'v[0-9]*.[0-9]*.[0-9]*')" || {
      printf 'error: could not list version tags in %s\n' "$repo_dir" >&2
      return 1
    }
    if [[ -n "$matching_tags" ]]; then
      printf 'error: could not describe a matching version tag in %s\n' "$repo_dir" >&2
      return 1
    fi
    distance="$(git -C "$repo_dir" rev-list --count HEAD)" || {
      printf 'error: could not count commits in %s\n' "$repo_dir" >&2
      return 1
    }
    major=0
    minor=0
    patch=0
  fi

  if [[ "$distance" == 0 ]]; then
    version="$major.$minor.$patch"
  else
    version="$major.$minor.$patch-dev.$distance"
  fi
  windows_version="$major.$minor.$patch.$distance"

  if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-dev\.[0-9]+)?$ ]]; then
    printf 'error: computed unsupported package version: %s\n' "$version" >&2
    return 1
  fi
  printf '%s\t%s\n' "$version" "$windows_version"
}
