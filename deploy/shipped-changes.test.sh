#!/usr/bin/env bash
# Behavioural tests for shipped-changes.sh against a throwaway git history: what
# counts as "something that ships" decides whether a push to main restarts
# production, so each side of the line is pinned here.
#
# Run: bash deploy/shipped-changes.test.sh
set -uo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/shipped-changes.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
cd "$WORK"
git init -q -b main .
mkdir -p cmd/flip internal/x web/src web/tests deploy/systemd deploy/env docs
for f in cmd/flip/main.go internal/x/x.go internal/x/x_test.go go.mod go.sum web/src/app.tsx \
  web/src/app.test.tsx web/index.html web/AGENTS.md web/tests/a.pw.ts deploy/Caddyfile \
  deploy/validate-caddy.sh deploy/systemd/flip-web.service deploy/deploy-release.sh \
  deploy/env/web.env.example docs/deployment.md e2e.txt; do
  echo base > "$f"
done
git add -A && git commit -q -m base
base="$(git rev-parse HEAD)"

failures=0
# check NAME EXPECTED(deploy|skip) FILE...: commit a change to FILE... and ask.
check() {
  local name="$1" expected="$2" file got
  shift 2
  git reset -q --hard "$base"
  for file in "$@"; do
    mkdir -p "$(dirname "$file")"
    echo "changed $name" >> "$file"
  done
  git add -A && git commit -q -m "$name"
  if "$SCRIPT" "$base" "$(git rev-parse HEAD)" >/dev/null 2>&1; then got=deploy; else got=skip; fi
  if [[ "$got" == "$expected" ]]; then
    printf 'ok   %s: %s\n' "$name" "$got"
  else
    printf 'FAIL %s: expected %s, got %s\n' "$name" "$expected" "$got"
    failures=$((failures + 1))
  fi
}

check 'server source' deploy internal/x/x.go
check 'new server source' deploy internal/y/y.go
check 'command source' deploy cmd/flip/main.go
check 'go.mod' deploy go.mod
check 'go.sum' deploy go.sum
check 'website source' deploy web/src/app.tsx
check 'website shell' deploy web/index.html
check 'Caddyfile' deploy deploy/Caddyfile
check 'Caddy pin' deploy deploy/validate-caddy.sh
check 'systemd unit' deploy deploy/systemd/flip-web.service
check 'new systemd unit' deploy deploy/systemd/flip-new.timer
check 'one shipped file among unshipped ones' deploy docs/deployment.md internal/x/x.go
check 'Go test' skip internal/x/x_test.go
check 'website test' skip web/src/app.test.tsx
check 'website browser test' skip web/tests/a.pw.ts
check 'website notes' skip web/AGENTS.md
check 'docs' skip docs/deployment.md
check 'deploy script not in the release' skip deploy/deploy-release.sh
check 'env example' skip deploy/env/web.env.example
check 'workflow' skip .github/workflows/pr-ci.yml
check 'unrelated file' skip e2e.txt

# A change that is undone between the two commits ships nothing.
git reset -q --hard "$base"
echo extra >> internal/x/x.go && git commit -qam change
changed="$(git rev-parse HEAD)"
git revert --no-edit HEAD >/dev/null
if "$SCRIPT" "$base" "$(git rev-parse HEAD)" >/dev/null 2>&1; then
  printf 'FAIL reverted change: expected skip\n'; failures=$((failures + 1))
else
  printf 'ok   reverted change: skip\n'
fi

# Comparing with the deployed commit covers every change since it, however many
# pushes landed between.
git reset -q --hard "$base"
echo one >> internal/x/x.go && git commit -qam one
echo two >> docs/deployment.md && git commit -qam two
if "$SCRIPT" "$base" "$(git rev-parse HEAD)" >/dev/null 2>&1; then
  printf 'ok   two merges: deploy\n'
else
  printf 'FAIL two merges: expected deploy\n'; failures=$((failures + 1))
fi

# A deployed commit that cannot be compared (a hand-installed release, a
# history this clone lacks) must deploy rather than skip.
head="$(git rev-parse HEAD)"
for deployed in "" not-a-commit "$(printf 'f%.0s' {1..40})" "$changed-x"; do
  if "$SCRIPT" "$deployed" "$head" >/dev/null 2>&1; then
    printf 'ok   unknown deployed commit %q: deploy\n' "$deployed"
  else
    printf 'FAIL unknown deployed commit %q: expected deploy\n' "$deployed"; failures=$((failures + 1))
  fi
done

if [[ $failures -ne 0 ]]; then
  printf '%d failure(s)\n' "$failures"
  exit 1
fi
