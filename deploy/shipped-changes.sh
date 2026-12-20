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
# What ships is what release.yml puts in the release: the website, go modules,
# Caddyfile, its pin, units and user and directory declarations, and the source input to the one binary it
# builds. Tests and notes beside them do not reach the host. Derive the Go
# package closure instead of treating all of internal/ and cmd/ as shipped:
# research commands share that tree but are not present in bin/flip.
set -Eeuo pipefail
# Exit 1 is reserved for a successful comparison that found no changes.
# Commands such as go list also return 1 on failure.
trap 'exit 2' ERR

[[ $# -eq 2 ]] || { echo "usage: shipped-changes.sh DEPLOYED COMMIT" >&2; exit 2; }
deployed="$1"
commit="$2"

if [[ ! "$deployed" =~ ^[0-9a-f]{7,40}$ ]] || ! git cat-file -e "$deployed^{commit}" 2>/dev/null; then
  echo "deploy: cannot compare with the host's release '$deployed'; deploying"
  exit 0
fi

root="$(git rev-parse --show-toplevel)"
root="$(cd "$root" && pwd -P)"
work="$(mktemp -d)"
work="$(cd "$work" && pwd -P)"
trap 'git -C "$root" worktree remove --force "$work/deployed" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT
git -C "$root" worktree add --detach "$work/deployed" "$deployed" >/dev/null

# Match the Linux binary release.yml builds at both ends of the comparison.
# HEAD supplies added inputs; the deployed checkout supplies deleted inputs,
# including files that disappeared from an embed glob. A failed go list must
# fail the workflow rather than silently turn an unknown graph into a skip.
go_files_template='{{if not .Standard}}{{range .GoFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .CgoFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .CFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .CXXFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .MFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .HFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .FFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .SFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .SwigFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .SwigCXXFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .SysoFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{range .EmbedFiles}}{{printf "%s/%s\n" $.Dir .}}{{end}}{{end}}'
list_build_inputs() (
  cd "$1"
  GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go list -deps -f "$go_files_template" ./cmd/flip
)

build_inputs=()
append_build_inputs() {
  local checkout="$1" files file
  files="$(list_build_inputs "$checkout")"
  while IFS= read -r file; do
    [[ "$file" == "$checkout/"* ]] && build_inputs+=("${file#"$checkout/"}")
  done <<< "$files"
}
append_build_inputs "$root"
append_build_inputs "$work/deployed"

is_shipped_go_source() {
  local path="$1" input
  for input in "${build_inputs[@]}"; do
    [[ "$path" == "$input" ]] && return 0
  done
  return 1
}

is_shipped_path() {
  local path="$1"
  case "$path" in
    go.mod|go.sum|deploy/Caddyfile|deploy/validate-caddy.sh|deploy/systemd/*|deploy/sysusers.d/*|deploy/tmpfiles.d/*) return 0 ;;
    web/tests/*|web/*.test.*|web/**/*.test.*) return 1 ;;
    # Markdown under web/public is copied to web/dist by Vite. Other Markdown
    # under web is documentation and does not reach the release.
    web/*.md|web/**/*.md) [[ "$path" == web/public/* ]] || return 1; return 0 ;;
    web/*) return 0 ;;
  esac
  is_shipped_go_source "$path"
}

changed_output="$(git diff --no-renames --name-only "$deployed" "$commit")"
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
