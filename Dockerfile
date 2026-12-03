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
# The client is the server binary. Build the other Linux architecture too, so a machine of either
# arch can install a client from this image (decision 243).
RUN mkdir -p /out/cli \
 && otherarch=$([ "$TARGETARCH" = "arm64" ] && echo amd64 || echo arm64) \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/shukiv/selfcloud/internal/version.Version=${VERSION}" \
      -o /out/selfcloud ./cmd/selfcloud \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$otherarch go build -trimpath \
      -ldflags "-s -w -X github.com/shukiv/selfcloud/internal/version.Version=${VERSION}" \
      -o /out/cli/selfcloud_linux_${otherarch} ./cmd/selfcloud \
 && mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/selfcloud /usr/local/bin/selfcloud
COPY --from=build /out/cli /usr/local/lib/selfcloud/cli
COPY --from=build --chown=65532:65532 /out/data /data
ENV SELFCLOUD_DATA_DIR=/data \
    SELFCLOUD_CLI_DIR=/usr/local/lib/selfcloud/cli \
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
