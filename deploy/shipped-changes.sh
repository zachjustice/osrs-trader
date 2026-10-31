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
# What ships is what deploy.yml puts in the release: the website, go modules,
# Caddyfile, its pin and units, and the source input to the one binary it
# builds. Tests and notes beside them do not reach the host. Derive the Go
# package closure instead of treating all of internal/ and cmd/ as shipped:
# research commands share that tree but are not present in bin/flip.
set -euo pipefail

[[ $# -eq 2 ]] || { echo "usage: shipped-changes.sh DEPLOYED COMMIT" >&2; exit 2; }
deployed="$1"
commit="$2"

if [[ ! "$deployed" =~ ^[0-9a-f]{7,40}$ ]] || ! git cat-file -e "$deployed^{commit}" 2>/dev/null; then
  echo "deploy: cannot compare with the host's release '$deployed'; deploying"
  exit 0
fi

root="$(git rev-parse --show-toplevel)"
# Match the Linux binary deploy.yml builds, rather than the runner's native
# target. A failure here must fail the workflow; treating an unknown build
# graph as an empty change set could leave production behind.
go_dirs_output="$(GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go list -deps -f '{{if not .Standard}}{{.Dir}}{{"\n"}}{{end}}' ./cmd/flip)"
embedded_files_output="$(GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go list -deps -f '{{if not .Standard}}{{range .EmbedFiles}}{{$.Dir}}/{{.}}{{"\n"}}{{end}}{{end}}' ./cmd/flip)"
root="$(cd "$root" && pwd -P)"
go_dirs=()
embedded_files=("")
while IFS= read -r dir; do
  [[ -n "$dir" ]] && go_dirs+=("$(cd "$dir" && pwd -P)")
done <<< "$go_dirs_output"
while IFS= read -r file; do
  [[ -n "$file" ]] && embedded_files+=("$(cd "$(dirname "$file")" && pwd -P)/$(basename "$file")")
done <<< "$embedded_files_output"

is_shipped_go_source() {
  local path="$1" dir embedded
  [[ "$path" != */testdata/* && "$path" != *_test.go ]] || return 1

  case "$path" in
    *.go|*.c|*.cc|*.cpp|*.cxx|*.h|*.hh|*.hpp|*.s|*.S|*.syso) ;;
    *)
      for embedded in "${embedded_files[@]}"; do
        [[ "$embedded" == "$root/$path" ]] && return 0
      done
      return 1
      ;;
  esac

  for dir in "${go_dirs[@]}"; do
    [[ "$dir" == "$root"/* ]] || continue
    [[ "$path" == "${dir#"$root/"}/"* ]] && return 0
  done
  return 1
}

is_shipped_path() {
  local path="$1"
  case "$path" in
    go.mod|go.sum|deploy/Caddyfile|deploy/validate-caddy.sh|deploy/systemd/*) return 0 ;;
    web/tests/*|web/*.test.*|web/**/*.test.*) return 1 ;;
    # Markdown under web/public is copied to web/dist by Vite. Other Markdown
    # under web is documentation and does not reach the release.
    web/*.md|web/**/*.md) [[ "$path" == web/public/* ]] || return 1; return 0 ;;
    web/*) return 0 ;;
  esac
  is_shipped_go_source "$path"
}

changed_output="$(git diff --name-only "$deployed" "$commit")"
changed=""
while IFS= read -r path; do
  is_shipped_path "$path" || continue
  changed+="${changed:+$'\\n'}$path"
done <<< "$changed_output"

if [[ -z "$changed" ]]; then
  echo "deploy: nothing that ships changed between $deployed and $commit; skipping"
  exit 1
fi
echo "deploy: shipped files changed since $deployed:"
printf '  %s\n' "$changed"
