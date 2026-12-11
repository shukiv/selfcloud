#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later

# Builds the browser player's files from pinned public sources: libmedia 1.4.0's AVPlayer JavaScript
# (LGPL-3.0-or-later) and its WebAssembly decoders with FFmpeg 7.0.1. FFmpeg is configured with --enable-gpl
# --enable-version3, so the decoders are GPL-3.0-or-later. This script, the files in scripts/libmedia/ and the commits
# below are the Corresponding Source of everything it builds.
#
# Usage: scripts/build-libmedia.sh OUTDIR
#   OUTDIR must not exist. It receives umd/ (the player), decode/, resample/, stretchpitch/ (the WebAssembly),
#   SHA256SUMS, BUILDINFO and the build logs.
#   ENGINE=docker|podman picks the container engine (default: whichever is installed, docker first).
#   CPUS and MEMORY cap the containers (default 2 and 6g), so a server can keep serving while this runs.
#   The work folder (sources and objects; its size is not measured yet) goes under TMPDIR, so point TMPDIR at a disk
#   if /tmp is in memory.
#
# The network is used only to fetch: git from github.com, the two images from Docker Hub, and npm packages from
# registry.npmjs.org. Both builds run with no network.
set -euo pipefail

if [ $# -ne 1 ]; then
  echo "usage: $0 OUTDIR" >&2
  exit 2
fi
out=$1
if [ -e "$out" ]; then
  echo "$out already exists" >&2
  exit 2
fi

engine=${ENGINE:-$(command -v docker || command -v podman || true)}
if [ -z "$engine" ]; then
  echo "neither docker nor podman is installed" >&2
  exit 2
fi

# emsdk 3.1.67 ships LLVM b9198a173157, the compiler upstream used for its 2025 decoder builds. It ships node 18, which
# is too old for libmedia's JavaScript tools (yargs 18 needs node 20.19 or later), so those run in a node 22 image. That
# image is the full Debian one because webpack.config.ts reads the version with `git describe --tags`.
emsdk_image=docker.io/emscripten/emsdk:3.1.67@sha256:2e5a1ae55cc0ef2d0c5d5c87deb4a74bea15c6ae03b2333d8aca02516671345b
node_image=docker.io/library/node:22-bookworm@sha256:a9d1a8d55c021ed343f07bf360b214da01a663c00e1ea1ab925e64b296611a31

# Each line: repository, commit, checkout path under the work folder. The forks carry selfcloud/* tags on these commits.
sources=(
  "https://github.com/shukiv/libmedia.git b0f4c88bc48070e92c322704dd02a3436541dca8 libmedia"
  "https://github.com/shukiv/common.git 38a4caa8cd866429861300075ad0c698b0f3d196 libmedia/packages/common"
  "https://github.com/shukiv/cheap.git fbcc38aaf6edd2053c37519189c3c6a314e9fa18 libmedia/packages/cheap"
  "https://github.com/shukiv/FFmpeg.git a216f26d6ed993bdc12d842cdab3f91bd0b31909 FFmpeg"
)
# The published package, used only to compare with what this script builds.
npm_url=https://registry.npmjs.org/@libmedia/avplayer/-/avplayer-1.4.0.tgz
npm_sha512=ce828f0a301f8ff03caaadd123966d22da9f2870060adb4f84a88f621aa32d4652f6751ce260f6e18d1b63bae42b620b8353daaf752884d09b3037f8f4f46202

here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/selfcloud-libmedia.XXXXXX")
echo "work folder: $work"

for line in "${sources[@]}"; do
  read -r url commit path <<<"$line"
  mkdir -p "$work/$path"
  git -C "$work/$path" init -q
  git -C "$work/$path" fetch -q --depth 1 "$url" "$commit"
  git -C "$work/$path" checkout -q FETCH_HEAD
  got=$(git -C "$work/$path" rev-parse HEAD)
  if [ "$got" != "$commit" ]; then
    echo "$url: got $got, want $commit" >&2
    exit 1
  fi
done

# webpack.config.ts bakes `git describe --tags` into the player, so libmedia needs its release tag, on the same commit.
git -C "$work/libmedia" fetch -q --depth 1 https://github.com/shukiv/libmedia.git refs/tags/v1.4.0:refs/tags/v1.4.0
if [ "$(git -C "$work/libmedia" rev-parse 'v1.4.0^{commit}')" != "$(git -C "$work/libmedia" rev-parse HEAD)" ]; then
  echo "libmedia tag v1.4.0 is not on the pinned commit" >&2
  exit 1
fi

# The submodule commits libmedia records must be the ones fetched above.
for sub in common cheap; do
  want=$(git -C "$work/libmedia" ls-tree HEAD "packages/$sub" | awk '{print $3}')
  got=$(git -C "$work/libmedia/packages/$sub" rev-parse HEAD)
  if [ "$want" != "$got" ]; then
    echo "libmedia records packages/$sub at $want, fetched $got" >&2
    exit 1
  fi
done

mkdir -p "$work/node" "$work/shim" "$work/out" "$work/npm/avplayer" "$work/.home" "$work/.npm-cache"
cp "$here/libmedia/package.json" "$here/libmedia/package-lock.json" "$work/node/"
cp "$here/libmedia/npx" "$work/shim/npx"
cp "$here/libmedia/decoders.sh" "$here/libmedia/js.sh" "$here/libmedia/inventory.mjs" "$work/"
chmod +x "$work/shim/npx" "$work/decoders.sh" "$work/js.sh"
# cheap's build tools (the wasm-opt step, the webpack transformer) need @libmedia/common and commander. cheap's own
# lockfiles pin a common release its package.json no longer accepts, so npm ci refuses them; scripts/libmedia pins the
# versions its package.json asks for instead.
ln -s ../../../node/node_modules "$work/libmedia/packages/cheap/node_modules"

curl -fsSL -o "$work/npm/avplayer-1.4.0.tgz" "$npm_url"
echo "$npm_sha512  $work/npm/avplayer-1.4.0.tgz" | sha512sum -c --quiet
tar -xzf "$work/npm/avplayer-1.4.0.tgz" -C "$work/npm/avplayer" --no-same-owner --no-same-permissions

limits=(--cpus "${CPUS:-2}" --memory "${MEMORY:-6g}")
# Docker runs as the caller so the files stay theirs; rootless podman maps root to the caller already. git would
# otherwise refuse the work folder as owned by someone else.
user=()
case $(basename "$engine") in
  docker) user=(--user "$(id -u):$(id -g)") ;;
esac
envs=(-e HOME=/w/.home -e npm_config_cache=/w/.npm-cache
  -e GIT_CONFIG_COUNT=1 -e GIT_CONFIG_KEY_0=safe.directory -e GIT_CONFIG_VALUE_0='*')
run=("$engine" run --rm "${limits[@]}" "${user[@]}" "${envs[@]}" -v "$work:/w")

"$engine" pull -q "$emsdk_image" >/dev/null
"$engine" pull -q "$node_image" >/dev/null

# Step 1, with network: install the pinned npm packages, running none of their scripts.
"${run[@]}" "$node_image" bash -c \
  'set -e; cd /w/libmedia && npm ci --ignore-scripts --no-audit --no-fund; cd /w/node && npm ci --ignore-scripts --no-audit --no-fund'

# Step 2, without network: the WebAssembly.
"${run[@]}" --network none "$emsdk_image" /w/decoders.sh

# Step 3, without network: the JavaScript.
"${run[@]}" --network none -e NODE_IMAGE="$node_image" "$node_image" /w/js.sh

{
  echo "image $emsdk_image"
  echo "image $node_image"
  for line in "${sources[@]}"; do
    read -r url commit path <<<"$line"
    echo "source $url $commit"
  done
  echo "lockfile libmedia/package-lock.json $(sha256sum "$work/libmedia/package-lock.json" | cut -d' ' -f1)"
  echo "lockfile scripts/libmedia/package-lock.json $(sha256sum "$here/libmedia/package-lock.json" | cut -d' ' -f1)"
  echo "compared with $npm_url (sha512 checked)"
  cat "$work/out/BUILDINFO.decoders" "$work/out/BUILDINFO.js"
} >"$work/out/BUILDINFO"
rm "$work/out/BUILDINFO.decoders" "$work/out/BUILDINFO.js"
(cd "$work/out" && find umd decode resample stretchpitch BUILDINFO -type f | LC_ALL=C sort | xargs sha256sum >SHA256SUMS)

mv "$work/out" "$out"
echo "built into $out; the work folder $work can be removed"
