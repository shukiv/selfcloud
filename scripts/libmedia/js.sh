#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later

# Step 3 of scripts/build-libmedia.sh, run inside the node container with no network. It builds AVPlayer's UMD bundle
# the way libmedia's scripts/build-package.ts does (one webpack run, --env avplayer=1 release=1), then compares it,
# file by file, with the published npm package.
#
# The bundle embeds two worker files that libmedia keeps prebuilt in cheap's src/webassembly. They are rebuilt here
# from source first (webpack --env thread_entry=1 and webassembly_runner=1, as libmedia's package.json does), so the
# whole bundle comes from source; BUILDINFO says whether they matched the prebuilt copies.
#
# Every webpack run writes its stats, and inventory.mjs lists the npm packages each one bundled (with their licences)
# into BUILDINFO, failing the build on libmedia code from npm or on a licence outside the allow list.
set -euo pipefail

exec > >(tee /w/out/build-js.log) 2>&1

cd /w/libmedia
# webpack LABEL ENV... builds, writes /w/stats/LABEL.json and adds LABEL's bundled packages to BUILDINFO.
webpack() {
  local label=$1
  shift
  NODE_ENV=production node_modules/.bin/tsx node_modules/webpack/bin/webpack.js --json="/w/stats/$label.json" \
    --env "$@" release=1
  node /w/inventory.mjs "$label" "/w/stats/$label.json" >>"$info"
}
same() {
  if cmp -s "$1" "$2"; then echo identical; else echo DIFFERENT; fi
}

info=/w/out/BUILDINFO.js
{
  echo "node $(node --version) in $NODE_IMAGE"
  echo "player version $(git describe --tags)"
} >"$info"

mkdir -p /w/stats
workers=/w/workers
webpack threadEntry thread_entry=1 "dist=$workers"
webpack WebAssemblyRunnerWorker webassembly_runner=1 "dist=$workers"
for f in threadEntry.js WebAssemblyRunnerWorker.js; do
  if [ ! -s "$workers/$f" ]; then
    echo "BUILD FAILED: $f was not produced" >&2
    exit 1
  fi
  echo "worker $f: $(same "$workers/$f" "packages/cheap/src/webassembly/$f") to the prebuilt copy" >>"$info"
  cp "$workers/$f" "packages/cheap/src/webassembly/$f"
done

webpack avplayer avplayer=1 dist=/w/out/umd
if [ ! -s /w/out/umd/avplayer.js ]; then
  echo "BUILD FAILED: umd/avplayer.js was not produced" >&2
  exit 1
fi

npm=/w/npm/avplayer/package/dist/umd
(cd /w/out/umd && find . -type f; cd "$npm" && find . -type f) | sed 's|^\./||' | LC_ALL=C sort -u | while read -r f; do
  if [ ! -e "/w/out/umd/$f" ]; then
    echo "umd $f: only in npm"
  elif [ ! -e "$npm/$f" ]; then
    echo "umd $f: only in this build"
  else
    echo "umd $f: $(same "/w/out/umd/$f" "$npm/$f") to npm"
  fi
done >>"$info"
echo "JS OK"
