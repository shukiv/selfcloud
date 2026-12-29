# Build the web interface with Node, then a static binary with Go, which embeds it; the binary is
# copied into a minimal image that runs as a non-root user.
FROM --platform=$BUILDPLATFORM node:22 AS web
WORKDIR /src/web
COPY web/package.json web/package-lock.json ./
RUN npm ci
COPY web/ ./
RUN npm run build

FROM --platform=$BUILDPLATFORM golang:1.26 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist ./web/dist
ARG VERSION=dev
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath \
      -ldflags "-s -w -X github.com/shukiv/selfcloud/internal/version.Version=${VERSION}" \
      -o /out/selfcloud ./cmd/selfcloud

# Without a release the server offers itself and a build for the other Linux architecture.
# With a release only the four verified files go into /out/cli. The Go image includes OpenSSH.
ARG CLIENT_RELEASE
RUN set -eu; \
    mkdir -p /out/data /out/cli; \
    if [ -z "${CLIENT_RELEASE:-}" ]; then \
      otherarch=$([ "$TARGETARCH" = arm64 ] && echo amd64 || echo arm64); \
      CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$otherarch" go build -trimpath \
        -ldflags "-s -w -X github.com/shukiv/selfcloud/internal/version.Version=${VERSION}" \
        -o "/out/cli/selfcloud_linux_${otherarch}" ./cmd/selfcloud; \
      exit 0; \
    fi; \
    case "$CLIENT_RELEASE" in \
      0*|*[!0-9]*|???????*) echo 'CLIENT_RELEASE must be 1..999999 with no leading zero' >&2; exit 1 ;; \
    esac; \
    dir="release/client-v${CLIENT_RELEASE}"; \
    set -- selfcloud_linux_amd64 selfcloud_linux_arm64 SHA256SUMS SHA256SUMS.sig; \
    for name do \
      if [ ! -f "$dir/$name" ]; then \
        echo "CLIENT_RELEASE=$CLIENT_RELEASE but $dir/ is not in the build context" >&2; exit 1; \
      fi; \
    done; \
    verifier=/out/selfcloud; \
    if [ "$TARGETARCH" != "$(go env GOHOSTARCH)" ]; then \
      verifier=/tmp/selfcloud; \
      CGO_ENABLED=0 go build -trimpath -o "$verifier" ./cmd/selfcloud; \
    fi; \
    awk '$1 == "ssh-ed25519" {print "selfcloud-release", $1, $2}' release/keys.pub > /tmp/allowed-signers; \
    ssh-keygen -Y verify -f /tmp/allowed-signers -I selfcloud-release -n selfcloud-release \
      -s "$dir/SHA256SUMS.sig" < "$dir/SHA256SUMS"; \
    "$verifier" release verify "$dir" --keys release/keys.pub --number "$CLIENT_RELEASE"; \
    for name do cp "$dir/$name" /out/cli/; done

# A signed desktop release (decision 282): only SHA256SUMS and SHA256SUMS.sig go into /out/desktop. The image verifies
# the set with ssh-keygen under the desktop namespace and with `selfcloud release verify --desktop` before it copies it.
ARG DESKTOP_RELEASE
RUN set -eu; \
    mkdir -p /out/desktop; \
    if [ -z "${DESKTOP_RELEASE:-}" ]; then \
      exit 0; \
    fi; \
    printf '%s\n' "$DESKTOP_RELEASE" | grep -Eqx '(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})\.(0|[1-9][0-9]{0,4})' || { \
      echo 'DESKTOP_RELEASE must be X.Y.Z' >&2; exit 1; \
    }; \
    dir="release/desktop-v${DESKTOP_RELEASE}"; \
    set -- SHA256SUMS SHA256SUMS.sig; \
    for name do \
      if [ ! -f "$dir/$name" ]; then \
        echo "DESKTOP_RELEASE=$DESKTOP_RELEASE but $dir/ is not in the build context" >&2; exit 1; \
      fi; \
    done; \
    verifier=/out/selfcloud; \
    if [ "$TARGETARCH" != "$(go env GOHOSTARCH)" ]; then \
      verifier=/tmp/selfcloud; \
      CGO_ENABLED=0 go build -trimpath -o "$verifier" ./cmd/selfcloud; \
    fi; \
    awk '$1 == "ssh-ed25519" {print "selfcloud-release", $1, $2}' release/keys.pub > /tmp/allowed-signers-desktop; \
    ssh-keygen -Y verify -f /tmp/allowed-signers-desktop -I selfcloud-release -n selfcloud-desktop-release \
      -s "$dir/SHA256SUMS.sig" < "$dir/SHA256SUMS"; \
    "$verifier" release verify "$dir" --keys release/keys.pub --desktop "$DESKTOP_RELEASE"; \
    for name do cp "$dir/$name" /out/desktop/; done

FROM alpine:3.22.3 AS ffmpeg
ARG FFMPEG_VERSION=7.1.5
ARG FFMPEG_SHA256=de668509caf9e35e3cd162473441fdb29538c6d96ed080292b3cf9e6fc5d558f
ARG FFMPEG_HEVC=0
RUN apk add --no-cache build-base nasm pkgconf xz zlib-dev zlib-static
COPY docker/ffmpeg/fixtures/ /fixtures/
WORKDIR /src
RUN set -eu; \
    for try in 1 2 3 4 5; do \
      wget -q -T 60 "https://ffmpeg.org/releases/ffmpeg-${FFMPEG_VERSION}.tar.xz" -O ffmpeg.tar.xz && break; \
      rm -f ffmpeg.tar.xz; \
      [ "$try" -lt 5 ] || { echo "ffmpeg download failed after 5 tries" >&2; exit 1; }; \
      sleep $((try * 10)); \
    done; \
    echo "${FFMPEG_SHA256}  ffmpeg.tar.xz" | sha256sum -c -; \
    tar -xJf ffmpeg.tar.xz --strip-components=1; \
    rm ffmpeg.tar.xz
RUN set -eu; \
    configure_args='--prefix=/usr/local --disable-everything --disable-autodetect --disable-network --disable-doc --disable-debug --disable-avdevice --disable-swresample --enable-static --disable-shared --pkg-config-flags=--static --extra-ldflags=-static --enable-zlib --enable-ffmpeg --enable-ffprobe --enable-protocol=fd,pipe --enable-demuxer=mov,matroska,avi,mpegts,mpegps,flv,ogg,asf,image_webp_pipe --enable-decoder=h264,mpeg4,msmpeg4v1,msmpeg4v2,msmpeg4v3,mpeg1video,mpeg2video,vp8,vp9,theora,wmv1,wmv2,wmv3,vc1,mjpeg,webp --enable-parser=h264,mpeg4video,mpegvideo,vp8,vp9,vc1,mjpeg --enable-filter=thumbnail,scale,format,transpose,hflip,vflip,null --enable-encoder=png --enable-muxer=image2pipe'; \
    case "$FFMPEG_HEVC" in \
      0) ;; \
      1) configure_args="$configure_args --enable-decoder=hevc --enable-parser=hevc" ;; \
      *) echo 'FFMPEG_HEVC must be 0 or 1' >&2; exit 1 ;; \
    esac; \
    hevc_state=off; \
    if [ "$FFMPEG_HEVC" = 1 ]; then hevc_state=on; fi; \
    set -- $configure_args; \
    ./configure "$@"; \
    make -j2; \
    make install DESTDIR=/out; \
    strip /out/usr/local/bin/ffmpeg /out/usr/local/bin/ffprobe; \
    mkdir -p /out/doc; \
    cp COPYING.LGPLv2.1 /out/doc/COPYING.LGPLv2.1; \
    { printf 'Version: %s\nSHA-256: %s\nConfigure: ./configure %s\nHEVC: %s (FFMPEG_HEVC=%s)\n' \
        "$FFMPEG_VERSION" "$FFMPEG_SHA256" "$configure_args" "$hevc_state" "$FFMPEG_HEVC"; } > /out/doc/BUILD; \
    smoke() { \
      fixture=$1; \
      duration=$(< "/fixtures/$fixture" /out/usr/local/bin/ffprobe -hide_banner -loglevel error -protocol_whitelist fd,pipe -i fd: -show_entries format=duration -of default=noprint_wrappers=1:nokey=1 2>/dev/null); \
      case "$duration" in ''|N/A) timestamp=0 ;; *) timestamp=$(awk -v d="$duration" 'BEGIN { t=d*0.1; if (t>30) t=30; printf "%g", t }') ;; esac; \
      if ! < "/fixtures/$fixture" /out/usr/local/bin/ffmpeg -nostdin -hide_banner -loglevel error -protocol_whitelist fd,pipe -threads 1 -ss "$timestamp" -i fd: -map 0:v:0 -an -sn -dn -vf 'thumbnail=n=24,scale=160:160:force_original_aspect_ratio=decrease' -frames:v 1 -f image2pipe -c:v png pipe:1 > /tmp/thumbnail.png; then \
        echo "ffmpeg smoke failed: $fixture" >&2; exit 1; \
      fi; \
      test -s /tmp/thumbnail.png || { echo "ffmpeg smoke produced no PNG: $fixture" >&2; exit 1; }; \
      echo "ffmpeg smoke passed: $fixture duration=${duration:-unknown} timestamp=$timestamp png_bytes=$(wc -c < /tmp/thumbnail.png)"; \
    }; \
    for fixture in h264.mp4 vp9.mkv vp8.webm mpeg4.avi still.webp; do smoke "$fixture"; done; \
    if [ "$FFMPEG_HEVC" = 1 ]; then \
      smoke hevc.mov; smoke still.heic; \
    else \
      if /out/usr/local/bin/ffmpeg -hide_banner -decoders 2>/dev/null | grep -Eq '[[:space:]]hevc[[:space:]]'; then \
        echo 'HEVC decoder unexpectedly present with FFMPEG_HEVC=0' >&2; exit 1; \
      fi; \
      if < /fixtures/hevc.mov /out/usr/local/bin/ffmpeg -nostdin -hide_banner -loglevel error -protocol_whitelist fd,pipe -threads 1 -i fd: -map 0:v:0 -frames:v 1 -f image2pipe -c:v png pipe:1 >/tmp/hevc.png 2>/dev/null; then \
        echo 'HEVC fixture unexpectedly decoded with FFMPEG_HEVC=0' >&2; exit 1; \
      fi; \
      echo 'HEVC=0 proof: hevc decoder absent and hevc.mov rejected'; \
    fi

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/selfcloud /usr/local/bin/selfcloud
COPY --from=build /out/cli /usr/local/lib/selfcloud/cli
COPY --from=build /out/desktop /usr/local/lib/selfcloud/desktop
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=ffmpeg /out/usr/local/bin/ffmpeg /usr/local/bin/ffmpeg
COPY --from=ffmpeg /out/usr/local/bin/ffprobe /usr/local/bin/ffprobe
COPY --from=ffmpeg /out/doc/ /usr/local/share/doc/ffmpeg/
ENV SELFCLOUD_DATA_DIR=/data \
    SELFCLOUD_CLI_DIR=/usr/local/lib/selfcloud/cli \
    SELFCLOUD_DESKTOP_DIR=/usr/local/lib/selfcloud/desktop \
    SELFCLOUD_LISTEN=:8080
# Keep /data on a local disk, not a network share: the metadata database needs working locks
# and fsync.
VOLUME /data
EXPOSE 8080
USER nonroot:nonroot
HEALTHCHECK --interval=30s --timeout=5s --start-period=10s \
  CMD ["/usr/local/bin/selfcloud", "healthcheck"]
ENTRYPOINT ["/usr/local/bin/selfcloud"]
CMD ["serve"]
