#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later

# The browser checks of CI (decision 101). It builds the web interface and the server as make e2e does, then runs
# web/e2e/run.mjs, both adminAccess runs and the Firefox decoder-frame check, with the fake document converter (convertFake.mjs). The CI job runs this
# script after npm ci in web/, and a builder's host runs it the same way.
#
# It needs Node 22, Go, openssl, and a Chrome or Chromium. SELFCLOUD_E2E_BROWSER names the browser; without it run.mjs
# looks for chromium, chromium-browser, google-chrome-stable and google-chrome on PATH.
#
# The output goes to e2e-out/ in the checkout: one log per run, and the temporary folders the runs keep
# (SELFCLOUD_E2E_KEEP=1). The CI job uploads that folder when the script fails.
#
# When a run fails, its last passes, its failure, its last lines and the diagnostics files are printed as annotations
# (::error workflow commands), which anyone who can read the run can see without signing in. scripts/ci-annotate.sh
# holds the escaping those notes share with scripts/ci-test.sh.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
# shellcheck source=ci-annotate.sh
. "$root/scripts/ci-annotate.sh"
out="$root/e2e-out"
mkdir -p "$out/tmp"
export TMPDIR="$out/tmp"
export SELFCLOUD_E2E_KEEP=1
# A failed run keeps its picture and its errors here (web/e2e/diag.mjs), beside the logs.
export SELFCLOUD_E2E_DIAG="$out"

echo "== build the web interface"
(cd "$root/web" && npm run build)

echo "== build the server"
version=$(git -C "$root" describe --tags --always --dirty 2>/dev/null || echo dev)
(cd "$root" && CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X github.com/shukiv/selfcloud/internal/version.Version=$version" -o bin/selfcloud ./cmd/selfcloud)

cd "$root/web"
echo "== the e2e helpers' unit tests"
node --test e2e/diag.test.mjs
echo "== run.mjs"
node e2e/run.mjs 2>&1 | tee "$out/run.log" || { annotate_e2e "$out/run.log" "$out"; exit 1; }
echo "== adminAccess en"
node e2e/adminAccess.mjs en 2>&1 | tee "$out/adminAccess-en.log" || { annotate_e2e "$out/adminAccess-en.log" "$out"; exit 1; }
echo "== adminAccess he"
node e2e/adminAccess.mjs he 2>&1 | tee "$out/adminAccess-he.log" || { annotate_e2e "$out/adminAccess-he.log" "$out"; exit 1; }
echo "== firefoxFrame"
if [[ "${CI:-}" == true ]] && command -v pulseaudio >/dev/null 2>&1 && command -v pactl >/dev/null 2>&1; then
  pulseaudio --start --exit-idle-time=-1
  pactl load-module module-null-sink sink_name=selfcloud_ci_null_sink
fi
run_firefox_frame() {
  if command -v xvfb-run >/dev/null 2>&1; then
    LIBGL_ALWAYS_SOFTWARE=1 xvfb-run -a -s "-screen 0 1280x800x24" node e2e/firefoxFrame.mjs
  else
    LIBGL_ALWAYS_SOFTWARE=1 node e2e/firefoxFrame.mjs
  fi
}
run_firefox_frame 2>&1 | tee "$out/firefoxFrame.log" || { annotate_e2e "$out/firefoxFrame.log" "$out"; exit 1; }
echo "e2e: run.mjs, both adminAccess runs and firefoxFrame passed"
