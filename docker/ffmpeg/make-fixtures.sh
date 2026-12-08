#!/bin/sh
set -eu

out=${1:-"$(dirname "$0")/fixtures"}
mkdir -p "$out"

ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:rate=8:duration=1' -an -c:v libx264 -preset veryslow -crf 43 -pix_fmt yuv420p -movflags +faststart -y "$out/h264.mp4"
ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:rate=8:duration=1' -an -c:v libvpx-vp9 -deadline good -cpu-used 8 -b:v 0 -crf 50 -y "$out/vp9.mkv"
ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:rate=8:duration=1' -an -c:v libvpx -deadline good -cpu-used 8 -b:v 80k -y "$out/vp8.webm"
ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:rate=8:duration=1' -an -c:v mpeg4 -q:v 12 -y "$out/mpeg4.avi"
ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:duration=1' -frames:v 1 -c:v libwebp -quality 40 -y "$out/still.webp"
ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:rate=8:duration=1' -an -c:v libx265 -x265-params 'pools=1:frame-threads=1:log-level=error' -preset ultrafast -crf 45 -pix_fmt yuv420p -tag:v hvc1 -y "$out/hevc.mov" 2>/dev/null
ffmpeg -hide_banner -loglevel error -f lavfi -i 'testsrc2=size=64x48:duration=1' -frames:v 1 -y "$out/still.png"
magick "$out/still.png" -quality 35 "$out/still.heic"
rm "$out/still.png"
