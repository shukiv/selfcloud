#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later

# Run on Linux amd64 with the Node version in web/.node-version, Go, OpenSSH and the en_US.UTF-8 locale.
set -euo pipefail
cd "$(dirname "$0")/.."
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
fake=0123456789abcdef0123456789abcdef01234567

fail() { echo "$*" >&2; exit 1; }

# Inspect the real release build before introducing a test key. Only keys.pub supplies keys.
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go list -deps -tags releasekeys \
    -f '{{if .Module}}{{if .Module.Main}}{{.ImportPath}} {{join .GoFiles " "}} {{join .EmbedFiles " "}}{{end}}{{end}}' \
    ./cmd/selfcloud > "$work/deps"
  if grep -E '/[^ /]*test(s|ing)?(/| )|_test\.go|test[^ ]*\.(pub|pem|key)' "$work/deps"; then
    fail "test code or key in the $arch release build"
  fi
  grep -qx 'github.com/shukiv/selfcloud/release check.go keys.go keys.pub' "$work/deps" ||
    fail "unexpected files in the $arch release keys package"
done

# Only test and reproduction builds may build without a key.
if grep -rn CLIENT_RELEASE_ALLOW_NO_KEYS .github; then fail 'a workflow builds without a release key'; fi

# Copy tracked sources with the current working tree changes, never local build output.
mkdir "$work/first"
git ls-files -z | tar --null -T - -cf - | tar -xf - -C "$work/first"
cd "$work/first"
ssh-keygen -q -t ed25519 -N '' -C test -f "$work/key"
cp release/keys.pub "$work/nokeys.pub"
cp "$work/key.pub" release/keys.pub
# client-release builds only a clean checkout of COMMIT: the copy, test key included, becomes the one commit of a
# new repository, and the second copy is a copy of that repository.
git init -q
git add -A -f
git -c user.name=test -c user.email=test@example.invalid -c commit.gpgsign=false commit -q -m 'client release test'
commit=$(git rev-parse HEAD)
cp -R . "$work/second"

reject() {
  if make client-release "N=$1" "COMMIT=$2" > "$work/log" 2>&1; then
    fail "accepted N=$1 COMMIT=$2"
  fi
  grep -q "$3" "$work/log" || { cat "$work/log"; fail "expected: $3"; }
  [[ ! -e dist && ! -e web/node_modules ]] || fail "started building on invalid input"
}
for n in 0 01 1000000 abc ''; do reject "$n" "$fake" 'N must be'; done
for hash in '' "${fake%?}" "${fake}0" "${fake^^}" "g${fake:1}"; do reject 7 "$hash" 'COMMIT must be'; done
cp web/.node-version go.mod "$work"
echo 22.0.0 > web/.node-version
reject 7 "$commit" 'needs Node v22.0.0'
cp "$work/.node-version" web/
sed -i '/^toolchain /d' go.mod
reject 7 "$commit" 'needs Go .*toolchain line'
cp "$work/go.mod" .
cp "$work/nokeys.pub" release/keys.pub
reject 7 "$commit" 'holds no ssh-ed25519 key.* set CLIENT_RELEASE_ALLOW_NO_KEYS=1 for a test'
CLIENT_RELEASE_ALLOW_NO_KEYS=0 reject 7 "$commit" 'holds no ssh-ed25519 key'
# The override passes the key check, so the changed keys.pub fails the next one.
CLIENT_RELEASE_ALLOW_NO_KEYS=1 reject 7 "$commit" 'needs a clean checkout of COMMIT'
git checkout -q -- release/keys.pub
reject 7 "$fake" "COMMIT $fake is not HEAD ($commit)"
echo >> README.md
reject 7 "$commit" 'needs a clean checkout of COMMIT'
git checkout -q -- README.md
echo 'invalid inputs rejected before build'

LC_ALL=C make client-release N=7 COMMIT="$commit"
# The second build runs where a builder's settings differ: none of them may change the bytes.
(
  umask 077
  export LC_ALL=en_US.UTF-8 TZ=Pacific/Kiritimati VERSION=other
  export GOTOOLCHAIN=local GOFLAGS=-mod=mod GOFIPS140=latest GOAMD64=v3 GOARM64=v8.5
  make -C "$work/second" client-release N=7 COMMIT="$commit"
)
cmp dist/SHA256SUMS "$work/second/dist/SHA256SUMS"
(
  cd dist
  { echo "# selfcloud client release 7 commit $commit"; sha256sum selfcloud_linux_amd64 selfcloud_linux_arm64; } |
    cmp - SHA256SUMS
)
client=dist/selfcloud_linux_amd64
[[ $("$client" version) == client-v7 ]] || fail 'wrong client version'
echo 'two identical builds of client-v7'

# Reuse the web build but remove the stamp from the link command in this copy.
sed '/-ldflags .*client-v/s/ -X [^ ]*\.Release=[^"]*//' Makefile > unstamped.mk
if make -f unstamped.mk client-release MAKE=true N=7 COMMIT="$commit" > "$work/log" 2>&1; then
  fail 'accepted an unstamped binary'
fi
grep -q 'missing .*version.Release=7' "$work/log" || { cat "$work/log"; fail 'expected stamp error'; }
echo 'unstamped binary rejected'

ssh-keygen -Y sign -f "$work/key" -n selfcloud-release dist/SHA256SUMS
verify() { "$client" release verify dist --keys "$work/key.pub" --number "$1"; }
[[ $(verify 7) == "release 7 commit $commit" ]] || fail 'wrong release header'
"$client" release verify dist --number 7
if verify 8; then fail 'accepted the wrong release number'; fi
# Change the ELF magic of the other client, keeping the verifier executable.
printf '\0' | dd of=dist/selfcloud_linux_arm64 bs=1 count=1 conv=notrunc status=none
if verify 7; then fail 'accepted a damaged client'; fi
echo 'client release checks passed'
