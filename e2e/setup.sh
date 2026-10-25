#!/usr/bin/env bash
# One command to make a fresh checkout able to run the whole e2e suite and
# tools/qa: the compiled flip binary, built page shells, Playwright's
# Chromium browser, and the pinned Caddy release. Safe to re-run.
#
#   e2e/setup.sh
#   cd e2e && FLIP_BIN=$PWD/../bin/flip FLIP_CADDY_BIN=$(../deploy/validate-caddy.sh --bin) go test ./... -count=1
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)

# Build to bin/flip (never `go build ./...`, which would overwrite the root
# flip directory). It is also the only location from which the server finds
# web/dist.
(cd "$root" && go build -o bin/flip ./cmd/flip && go build -o bin/fakestripe ./cmd/fakestripe)

cd "$root/web"
[ -d node_modules ] || npm ci
npx playwright install chromium
npm run build

caddy=$("$root/deploy/validate-caddy.sh" --bin)

echo "ready: $root/bin/flip, $root/web/dist, Playwright Chromium, and $caddy (export FLIP_CADDY_BIN=$caddy)"
