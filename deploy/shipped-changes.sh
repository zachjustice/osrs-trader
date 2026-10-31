#!/usr/bin/env bash
# Decides whether a push to main needs a deploy (docs/deployment.md, Pushed
# deploys):
#
#   shipped-changes.sh DEPLOYED COMMIT
#
# DEPLOYED is the commit the host is running and COMMIT the one to deploy.
# Exits 0 when something that ships differs between them and 1 when nothing
# does. The comparison is with the deployed commit, never the previous push:
# GitHub keeps only the newest pending run, so a superseded push's change is
# still in the range. A DEPLOYED this checkout cannot compare with (a release
# installed by hand, a history the clone lacks) answers 0: an unnecessary
# deploy costs a restart, a skipped one leaves a change undeployed.
#
# What ships is what deploy.yml puts in the release: the server and website
# sources, the go modules, and the Caddyfile, its pin and the units. Tests and
# notes beside them do not reach the host. Extra paths only cost a restart, so
# keep this list at least as wide as the release.
set -euo pipefail

[[ $# -eq 2 ]] || { echo "usage: shipped-changes.sh DEPLOYED COMMIT" >&2; exit 2; }
deployed="$1"
commit="$2"

if [[ ! "$deployed" =~ ^[0-9a-f]{7,40}$ ]] || ! git cat-file -e "$deployed^{commit}" 2>/dev/null; then
  echo "deploy: cannot compare with the host's release '$deployed'; deploying"
  exit 0
fi

changed="$(git diff --name-only "$deployed" "$commit" -- \
  cmd internal go.mod go.sum web \
  deploy/Caddyfile deploy/validate-caddy.sh deploy/systemd \
  ':(exclude,glob)**/*_test.go' \
  ':(exclude,glob)web/**/*.test.*' \
  ':(exclude)web/tests' \
  ':(exclude,glob)web/**/*.md')"

if [[ -z "$changed" ]]; then
  echo "deploy: nothing that ships changed between $deployed and $commit; skipping"
  exit 1
fi
echo "deploy: shipped files changed since $deployed:"
printf '  %s\n' "$changed"
