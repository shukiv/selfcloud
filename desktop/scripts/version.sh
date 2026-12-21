#!/usr/bin/env bash

# Change this helper if the owner chooses a different package version scheme.
desktop_set_package_version() {
  local repo_dir="$1"
  local describe_output matching_tags major minor patch distance version windows_version field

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

  for field in "$major" "$minor" "$patch" "$distance"; do
    if (( ${#field} > 5 )); then
      printf 'error: version field %s is longer than 5 digits, which a Windows version cannot hold\n' "$field" >&2
      return 1
    fi
    if (( 10#$field > 65535 )); then
      printf 'error: version field %s is above 65535, which a Windows version cannot hold\n' "$field" >&2
      return 1
    fi
  done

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

# Fails unless the working tree has no changes to tracked files. The packaging
# scripts use the HEAD commit time as their timestamp, so a dirty tree would
# stamp the packages with the time of a commit they do not match.
desktop_require_clean_tree() {
  local repo_dir="$1"
  local status

  if ! status="$(git -C "$repo_dir" status --porcelain --untracked-files=no)"; then
    printf 'error: could not read the working tree status of %s\n' "$repo_dir" >&2
    return 1
  fi
  if [[ -n "$status" ]]; then
    printf 'error: the working tree in %s has changes to tracked files; commit them before packaging\n' "$repo_dir" >&2
    return 1
  fi
}

# Prints the commit time of HEAD as a SOURCE_DATE_EPOCH value. Refuses when
# SOURCE_DATE_EPOCH is already set to a different value, because that would
# timestamp the packages with something other than the commit they came from.
desktop_source_date_epoch() {
  local repo_dir="$1"
  local commit_epoch

  if ! commit_epoch="$(git -C "$repo_dir" log -1 --format=%ct HEAD)"; then
    printf 'error: could not read the HEAD commit time in %s\n' "$repo_dir" >&2
    return 1
  fi
  if [[ ! "$commit_epoch" =~ ^[0-9]+$ ]]; then
    printf 'error: unsupported HEAD commit time: %s\n' "$commit_epoch" >&2
    return 1
  fi
  if [[ -n "${SOURCE_DATE_EPOCH:-}" && "$SOURCE_DATE_EPOCH" != "$commit_epoch" ]]; then
    printf 'error: SOURCE_DATE_EPOCH is %s but HEAD was committed at %s; unset it to package this commit\n' "$SOURCE_DATE_EPOCH" "$commit_epoch" >&2
    return 1
  fi
  printf '%s\n' "$commit_epoch"
}

# Exports the HEAD commit time as SOURCE_DATE_EPOCH. It is a plain statement so
# a failure in the command substitution stops a `set -e` caller: `export
# X="$(f)"` alone would return export's status, not f's.
desktop_export_source_date_epoch() {
  local epoch

  epoch="$(desktop_source_date_epoch "$1")" || return 1
  export SOURCE_DATE_EPOCH="$epoch"
}

# Fails unless PACKAGE appears as a whole package name in the comma-separated
# dpkg-shlibdeps list DEPENDS. A version suffix such as "(>= 3.21.5)" is allowed;
# a different package such as "libgtk-3-0-dev" is not.
desktop_require_shlib_dependency() {
  local package="$1"
  local depends="$2"
  local entry name
  local -a entries

  IFS=',' read -r -a entries <<<"$depends"
  for entry in "${entries[@]}"; do
    entry="${entry#"${entry%%[![:space:]]*}"}"
    name="${entry%%[[:space:]]*}"
    if [[ "$name" == "$package" ]]; then
      return 0
    fi
  done
  printf 'error: dpkg-shlibdeps found no %s; the app must link GTK 3 and WebKitGTK 4.1 directly\n' "$package" >&2
  return 1
}
