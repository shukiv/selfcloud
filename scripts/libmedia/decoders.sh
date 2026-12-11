#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later

# Step 2 of scripts/build-libmedia.sh, run inside the emsdk container with no network. /w holds the sources (libmedia
# with its common and cheap submodules, FFmpeg), the npm packages from step 1, the npx shim, and out/.
#
# It runs libmedia's own build scripts unchanged, for the -simd builds only. Those scripts do not stop on errors, so
# every step's output is checked here; libmedia's prebuilt lib/ and dist/ are deleted first, so nothing upstream built
# can end up in the output.
set -euo pipefail

decoders=(mpeg4 msmpeg4 mpeg2video wmv h264 hevc mp3 aac ac3 eac3 dca flac)

# The FFmpeg decoders each libavcodec.a must contain (libmedia builds msmpeg4 and wmv as families).
symbols() {
  case $1 in
    msmpeg4) echo msmpeg4v1 msmpeg4v2 msmpeg4v3 ;;
    wmv) echo wmv1 wmv2 wmv3 ;;
    *) echo "$1" ;;
  esac
}

exec > >(tee /w/out/build-decoders.log) 2>&1

# The symbol check below needs emsdk's own llvm-nm, which reads the WebAssembly objects in each libavcodec.a.
nm=/emsdk/upstream/bin/llvm-nm
if [ ! -x "$nm" ]; then
  echo "BUILD FAILED: $nm is missing" >&2
  exit 1
fi

# libmedia's scripts source ../emsdk/emsdk_env.sh, which puts emsdk's own npx first on PATH. This stand-in sources
# the real one and then puts the shim first, so `npx tsx FILE.cjs` runs node on the file and never fetches anything.
mkdir -p /w/emsdk
ln -sfn /emsdk/upstream /w/emsdk/upstream
printf 'source /emsdk/emsdk_env.sh >/dev/null\nexport PATH=/w/shim:$PATH\n' >/w/emsdk/emsdk_env.sh

need() {
  if [ ! -s "$1" ]; then
    echo "BUILD FAILED: $1 was not produced" >&2
    exit 1
  fi
}

cd /w/libmedia
rm -rf lib dist
mkdir lib dist

bash build/build-ffmpeg-util.sh 1 0 0
need lib/ffmpeg-simd/lib/libavutil.a
need lib/ffmpeg-simd/lib/libswresample.a
# The link scripts read FFmpeg's headers from lib/ffmpeg/include (upstream's baseline build). The headers do not depend
# on the SIMD setting, so the -simd install's copy is used instead of a second full build.
mkdir lib/ffmpeg
cp -r lib/ffmpeg-simd/include lib/ffmpeg/include

for d in "${decoders[@]}"; do
  # The FFmpeg tree stays configured between decoders, so the make clean that libmedia's script starts with finds the
  # previous configuration and cleans. A failed configure leaves the previous decoder's configuration in place; the
  # symbol check below then fails, because that archive lacks this decoder's symbols.
  # The first step's make clean (build-ffmpeg-util.sh, on a fresh tree) still prints a harmless "No such file" error.
  bash build/build-ffmpeg-decoder.sh "$d" 1 0 0
  need "lib/decode/$d-simd/libavcodec.a"
  # llvm-nm writes to a file, not a pipe: grep -q would stop reading at the first match, and pipefail would then fail
  # the check on llvm-nm's SIGPIPE.
  if ! "$nm" --defined-only "lib/decode/$d-simd/libavcodec.a" >/w/nm.txt; then
    echo "BUILD FAILED: llvm-nm could not read lib/decode/$d-simd/libavcodec.a" >&2
    exit 1
  fi
  for s in $(symbols "$d"); do
    if ! grep -qw "ff_${s}_decoder" /w/nm.txt; then
      echo "BUILD FAILED: lib/decode/$d-simd/libavcodec.a has no ff_${s}_decoder" >&2
      exit 1
    fi
  done
  bash build/build-decoder.sh "$d" 1 0 0
  need "dist/decode/$d-simd.wasm"
done

bash build/build-resample.sh 1 0 0
need dist/resample/resample-simd.wasm
bash build/build-stretchpitch.sh 1 0 0
need dist/stretchpitch/stretchpitch-simd.wasm

mkdir -p /w/out/decode /w/out/resample /w/out/stretchpitch
for d in "${decoders[@]}"; do
  cp "dist/decode/$d-simd.wasm" /w/out/decode/
done
cp dist/resample/resample-simd.wasm /w/out/resample/
cp dist/stretchpitch/stretchpitch-simd.wasm /w/out/stretchpitch/

source /emsdk/emsdk_env.sh >/dev/null
{
  echo "emcc $(emcc --version | head -1)"
  echo "node $(node --version)"
  echo "ffmpeg $(grep -o '"[^"]*"' /w/libmedia/lib/ffmpeg/include/libavutil/ffversion.h)"
  echo "built $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  # What each FFmpeg library says about itself: the notices quote these lines.
  for a in lib/ffmpeg-simd/lib/libavutil.a lib/ffmpeg-simd/lib/libswresample.a lib/decode/*-simd/libavcodec.a; do
    echo "lib $a: $(grep -aoE 'lib[a-z]+ license: [[:print:]]+' "$a" | head -1)"
    echo "lib $a: configure $(grep -aoE -- '--prefix=[[:print:]]+' "$a" | head -1)"
  done
} >/w/out/BUILDINFO.decoders

echo "DECODERS OK"
