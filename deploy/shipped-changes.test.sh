#!/usr/bin/env bash
# Behavioural tests for shipped-changes.sh against a throwaway git history: what
# counts as "something that ships" decides whether a push to main restarts
# production, so each side of the line is pinned here.
#
# Run: bash deploy/shipped-changes.test.sh
set -euo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/shipped-changes.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.test GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.test
cd "$WORK"
git init -q -b main .
mkdir -p cmd/flip cmd/profile internal/x/testdata internal/x/assets web/src web/public web/tests deploy/systemd deploy/env docs
printf 'module example.test/flip\n\ngo 1.25.0\n' > go.mod
printf 'package main\n\nimport "example.test/flip/internal/x"\n\nfunc main() { _ = x.Value }\n' > cmd/flip/main.go
printf 'package x\n\nimport "embed"\n\n//go:embed assets/*.txt\nvar Assets embed.FS\n\nconst Value = 1\n' > internal/x/x.go
printf 'package x\n\nconst Extra = 1\n' > internal/x/extra.go
printf '//go:build ignore\n\npackage x\n' > internal/x/ignored.go
echo first > internal/x/assets/first.txt
echo second > internal/x/assets/second.txt
printf 'package x\n' > internal/x/x_test.go
printf 'package main\n\nfunc main() {}\n' > cmd/profile/main.go
for f in go.sum web/src/app.tsx web/public/license.md web/public/readme.md web/src/app.test.tsx web/index.html web/AGENTS.md \
  web/tests/a.pw.ts deploy/Caddyfile \
  deploy/validate-caddy.sh deploy/systemd/flip-web.service deploy/deploy-release.sh \
  deploy/env/web.env.example docs/deployment.md e2e.txt internal/x/testdata/case.json; do
  echo base > "$f"
done
git add -A && git commit -q -m base
base="$(git rev-parse HEAD)"

failures=0
expect_decision() {
  local name="$1" expected="$2" status=0 got
  shift 2
  "$SCRIPT" "$@" >/dev/null 2>&1 || status=$?
  case "$status" in
    0) got=deploy ;;
    1) got=skip ;;
    2) got=error ;;
    *) got=unexpected ;;
  esac
  if [[ "$got" == "$expected" ]]; then
    printf 'ok   %s: %s\n' "$name" "$got"
  else
    printf 'FAIL %s: expected %s, got %s (exit %d)\n' "$name" "$expected" "$got" "$status"
    failures=$((failures + 1))
  fi
}

expect_decision 'identical commits' skip "$base" "$base"

# check NAME EXPECTED(deploy|skip) FILE...: commit a change to FILE... and ask.
check() {
  local name="$1" expected="$2" file
  shift 2
  git reset -q --hard "$base"
  for file in "$@"; do
    mkdir -p "$(dirname "$file")"
    case "$file" in
      *.go|go.mod) printf '\n// changed %s\n' "$name" >> "$file" ;;
      *) echo "changed $name" >> "$file" ;;
    esac
  done
  git add -A && git commit -q -m "$name"
  expect_decision "$name" "$expected" "$base" HEAD
}

check 'server source' deploy internal/x/x.go
check 'unbuilt server source' skip internal/y/y.go
check 'nested unbuilt package' skip internal/x/sub/sub.go
check 'build-excluded source' skip internal/x/ignored.go
check 'command source' deploy cmd/flip/main.go
git reset -q --hard "$base"
printf 'package x\n' > internal/x/new.go
git add -A && git commit -q -m 'new dependency source'
expect_decision 'new dependency source' deploy "$base" HEAD
check 'CLI-only command source' skip cmd/profile/main.go
check 'dependency testdata fixture' skip internal/x/testdata/case.json
check 'go.mod' deploy go.mod
check 'go.sum' deploy go.sum
check 'website source' deploy web/src/app.tsx
check 'website shell' deploy web/index.html
check 'Caddyfile' deploy deploy/Caddyfile
check 'Caddy pin' deploy deploy/validate-caddy.sh
check 'systemd unit' deploy deploy/systemd/flip-web.service
check 'new systemd unit' deploy deploy/systemd/flip-new.timer
check 'user declaration' deploy deploy/sysusers.d/flip-market.conf
check 'directory declaration' deploy deploy/tmpfiles.d/flip-market.conf
check 'one shipped file among unshipped ones' deploy docs/deployment.md internal/x/x.go
check 'Go test' skip internal/x/x_test.go
check 'website test' skip web/src/app.test.tsx
check 'website browser test' skip web/tests/a.pw.ts
check 'website notes' skip web/AGENTS.md
check 'website public Markdown asset' deploy web/public/license.md
check 'docs' skip docs/deployment.md
check 'deploy script not in the release' skip deploy/deploy-release.sh
check 'env example' skip deploy/env/web.env.example
check 'workflow' skip .github/workflows/pr-ci.yml
check 'unrelated file' skip e2e.txt

# A file deleted from an embed glob is absent from HEAD's EmbedFiles, and a
# rename from a shipped path only appears at its destination with rename
# detection enabled.
git reset -q --hard "$base"
git rm -q internal/x/assets/first.txt
git commit -q -m 'delete embedded asset'
expect_decision 'delete embedded asset' deploy "$base" HEAD

git reset -q --hard "$base"
git rm -q internal/x/extra.go
git commit -q -m 'delete selected Go source'
expect_decision 'delete selected Go source' deploy "$base" HEAD

git reset -q --hard "$base"
git mv web/public/readme.md docs/readme.md
git commit -q -m 'move public asset to docs'
expect_decision 'move public asset to docs' deploy "$base" HEAD

# A change that is undone between the two commits ships nothing.
git reset -q --hard "$base"
echo extra >> internal/x/x.go && git commit -qam change
changed="$(git rev-parse HEAD)"
git revert --no-edit HEAD >/dev/null
expect_decision 'reverted change' skip "$base" HEAD

# Comparing with the deployed commit covers every change since it, however many
# pushes landed between.
git reset -q --hard "$base"
echo one >> internal/x/x.go && git commit -qam one
echo two >> docs/deployment.md && git commit -qam two
expect_decision 'two merges' deploy "$base" HEAD

# A deployed commit that cannot be compared (a hand-installed release, a
# history this clone lacks) must deploy rather than skip.
head="$(git rev-parse HEAD)"
for deployed in "" not-a-commit "$(printf 'f%.0s' {1..40})" "$changed-x"; do
  expect_decision "unknown deployed commit '$deployed'" deploy "$deployed" "$head"
done

expect_decision 'missing comparison argument' error "$base"
expect_decision 'invalid comparison commit' error "$base" "$(printf 'f%.0s' {1..40})"

# A failed dependency lookup in either checkout invalidates the comparison.
printf 'invalid module directive\n' > go.mod
git commit -qam 'broken module'
broken="$(git rev-parse HEAD)"
expect_decision 'failed go list at HEAD' error "$base" "$broken"
git revert --no-edit HEAD >/dev/null
expect_decision 'failed go list at deployed commit' error "$broken" HEAD

if [[ $failures -ne 0 ]]; then
  printf '%d failure(s)\n' "$failures"
  exit 1
fi
