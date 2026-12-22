VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
export VERSION
LDFLAGS := -s -w -X github.com/shukiv/selfcloud/internal/version.Version=$(VERSION)

.PHONY: build web test check docker e2e release client-release

# The web interface is built first: the Go build embeds web/dist.
build: web
	CGO_ENABLED=0 go build -trimpath -ldflags "$(LDFLAGS)" -o bin/selfcloud ./cmd/selfcloud

# The release binaries for Linux, with their checksums. The VERSION becomes part of a file name, so it
# is checked before anything is built.
release:
	@case "$$VERSION" in \
	  ''|*[!A-Za-z0-9._+-]*) echo "VERSION must be non-empty and contain only A-Za-z0-9._+-: '$$VERSION'" >&2; exit 1;; \
	esac
	$(MAKE) web
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/selfcloud_$(VERSION)_linux_amd64 ./cmd/selfcloud
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "$(LDFLAGS)" -o dist/selfcloud_$(VERSION)_linux_arm64 ./cmd/selfcloud
	cd dist && sha256sum selfcloud_$(VERSION)_linux_amd64 selfcloud_$(VERSION)_linux_arm64 > SHA256SUMS
	@for arch in amd64 arm64; do \
	  f="dist/selfcloud_$(VERSION)_linux_$$arch"; \
	  echo "selfcloud_$(VERSION)_linux_$$arch: $$(wc -c < "$$f") bytes"; \
	done

# The key holder rebuilds a client release and signs it only if the bytes match, so the build must not
# depend on the machine. Node must be the version in web/.node-version. The go.mod toolchain line is only
# a minimum, and a builder's go env file or environment could change the output, so these are all set here.
CLIENT_GO = GOTOOLCHAIN=$(shell awk '$$1 == "toolchain" {print $$2}' go.mod) GOENV=off GOWORK=off \
  GOFLAGS= GOEXPERIMENT= GOFIPS140=off GOAMD64=v1 GOARM64=v8.0
# A client built with no release key refuses to start, so a release needs one (the same test as the Dockerfile's).
CLIENT_HAS_KEY = awk '$$1 == "ssh-ed25519" {found = 1} END {exit !found}' release/keys.pub
CLIENT_NO_KEY = release/keys.pub holds no ssh-ed25519 key, so these clients would refuse to start. Add the release \
  keys, or set CLIENT_RELEASE_ALLOW_NO_KEYS=1 for a test or reproduction build, never for a release

# Go omits -ldflags from go version -m with -trimpath (cmd/go/internal/load/pkg.go).
# Check both stamps on the actual link command. A fresh path forces a link even on a rerun.
client-release:
	@case "$$N" in \
	  ''|0*|*[!0-9]*|???????*) echo "N must be 1..999999 with no leading zero" >&2; exit 1;; \
	esac; \
	if [ "$${#COMMIT}" != 40 ] || ! printf '%s\n' "$$COMMIT" | grep -Eq '^[0-9a-f]{40}$$'; then \
	  echo "COMMIT must be 40 lowercase hex digits" >&2; exit 1; \
	fi; \
	want=v$$(cat web/.node-version); have=$$(node --version) || have=none; \
	[ "$$have" = "$$want" ] || { echo "client-release needs Node $$want (web/.node-version), found $$have" >&2; exit 1; }; \
	export $(CLIENT_GO); have=$$(go env GOVERSION) || have=none; \
	[ "$$have" = "$$GOTOOLCHAIN" ] || \
	  { echo "client-release needs Go $$GOTOOLCHAIN (the go.mod toolchain line), found $$have" >&2; exit 1; }; \
	$(CLIENT_HAS_KEY) || [ "$${CLIENT_RELEASE_ALLOW_NO_KEYS-}" = 1 ] || { echo "$(CLIENT_NO_KEY)" >&2; exit 1; }; \
	head=$$(git rev-parse --verify HEAD) || { echo "client-release builds a git checkout of COMMIT" >&2; exit 1; }; \
	[ "$$head" = "$$COMMIT" ] || { echo "COMMIT $$COMMIT is not HEAD ($$head): check out that commit first" >&2; exit 1; }; \
	changed=$$(git status --porcelain --untracked-files=no) || { echo "client-release: git status failed" >&2; exit 1; }; \
	[ -z "$$changed" ] || { printf 'client-release needs a clean checkout of COMMIT; changed:\n%s\n' "$$changed" >&2; exit 1; }
	$(MAKE) web
	@set -eu; \
	export $(CLIENT_GO); \
	mkdir -p dist; \
	tmp=$$(mktemp -d dist/.client-release.XXXXXX); \
	trap 'rm -rf "$$tmp"' EXIT; \
	pkg=github.com/shukiv/selfcloud/internal/version; \
	for arch in amd64 arm64; do \
	  file="$$tmp/selfcloud_linux_$$arch"; \
	  CGO_ENABLED=0 GOOS=linux GOARCH=$$arch go build -x -trimpath -buildvcs=false -tags releasekeys \
	    -ldflags "-s -w -X $$pkg.Version=client-v$$N -X $$pkg.Release=$$N" \
	    -o "$$file" ./cmd/selfcloud 2>"$$tmp/trace" || { tail -50 "$$tmp/trace" >&2; exit 1; }; \
	  go version -m "$$file" > "$$tmp/info"; \
	  grep -q "^$$file: $$GOTOOLCHAIN$$" "$$tmp/info" && \
	  grep -q 'build[[:space:]]-tags=releasekeys$$' "$$tmp/info" && \
	  grep -q 'build[[:space:]]-trimpath=true$$' "$$tmp/info" && \
	  grep -q 'build[[:space:]]CGO_ENABLED=0$$' "$$tmp/info" && \
	  grep '/link ' "$$tmp/trace" | grep -Fq -- " -X $$pkg.Version=client-v$$N -X $$pkg.Release=$$N " || \
	    { echo "$$file: missing build settings or stamps for client-v$$N and version.Release=$$N" >&2; exit 1; }; \
	done; \
	if $(CLIENT_HAS_KEY); then \
	  native="$$tmp/selfcloud_linux_$$(go env GOHOSTARCH)"; \
	  version=$$("$$native" version) || { echo "$$native version failed" >&2; exit 1; }; \
	  [ "$$version" = "client-v$$N" ] || { echo "unexpected version: $$version" >&2; exit 1; }; \
	  echo "$$version (release $$N)"; \
	elif [ "$${CLIENT_RELEASE_ALLOW_NO_KEYS-}" = 1 ]; then \
	  echo "CLIENT_RELEASE_ALLOW_NO_KEYS=1: no key in release/keys.pub, so these clients refuse to start; not a release"; \
	else \
	  echo "$(CLIENT_NO_KEY)" >&2; exit 1; \
	fi; \
	(cd "$$tmp" && printf '# selfcloud client release %s commit %s\n' "$$N" "$$COMMIT" > SHA256SUMS && \
	  sha256sum selfcloud_linux_amd64 selfcloud_linux_arm64 >> SHA256SUMS); \
	mv "$$tmp"/selfcloud_linux_amd64 "$$tmp"/selfcloud_linux_arm64 "$$tmp"/SHA256SUMS dist/

# Only the web interface. Needs Node 22 and npm. Writes web/dist, which the Go build embeds.
web:
	cd web && npm ci && npm run build

test:
	go test ./...

# What CI runs: formatting, vet, and the tests with the race detector (needs a C compiler).
# The pointer checks that -race turns on stay on for this code, and off for the C-to-Go SQLite.
check:
	@unformatted="$$(gofmt -l .)"; if [ -n "$$unformatted" ]; then echo "not gofmt'ed:"; echo "$$unformatted"; exit 1; fi
	go vet ./...
	go test -race -gcflags='modernc.org/...=-d=checkptr=0' -timeout 40m ./...

docker:
	docker build --build-arg VERSION=$(VERSION) -t selfcloud:$(VERSION) .

# The end-to-end smoke test: builds, starts bin/selfcloud on a temporary data directory, and drives
# headless Chrome through the web interface. It needs Chrome or Chromium, found on PATH or named by
# SELFCLOUD_E2E_BROWSER.
e2e: build
	cd web && node e2e/run.mjs && node e2e/adminAccess.mjs en && node e2e/adminAccess.mjs he
