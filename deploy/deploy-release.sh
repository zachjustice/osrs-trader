#!/usr/bin/env bash
# Deploys one release on the production host (docs/deployment.md, Pushed
# deploys). The deploy workflow copies this script and release.tar.gz into a
# mktemp directory and runs it once as a transient root systemd unit:
#
#   systemd-run ... /bin/bash UPLOAD/deploy-release.sh UPLOAD COMMIT
#
# systemd owns the unit, so the deploy finishes even if the runner disconnects;
# its output is the unit's journal. Nothing here is installed on the host, and
# UPLOAD is removed on every exit.
#
# The publishing backup runs before anything changes, so the newest backup
# always predates any schema upgrade the new binary makes. The FLIP_DEPLOY_*
# overrides exist for deploy-release.test.sh; the unit passes none.
set -euo pipefail

RELEASES="${FLIP_DEPLOY_RELEASES:-/opt/flip-releases}"
CURRENT="${FLIP_DEPLOY_CURRENT:-/opt/flip}"
LOCK="${FLIP_DEPLOY_LOCK:-/run/flip-deploy.lock}"
WEB_ENV="${FLIP_DEPLOY_WEB_ENV:-/etc/flip/web.env}"
# flip web's scheduler ticks at startup, so a 503 this long after a restart is
# a real failure rather than a market that has not loaded yet.
HEALTH_TIMEOUT="${FLIP_DEPLOY_HEALTH_TIMEOUT:-180}"
HEALTH_INTERVAL="${FLIP_DEPLOY_HEALTH_INTERVAL:-5}"

UPLOAD=""
STAGING=""
NEXT_LINK=""
OWN_LOCK=0

log() { printf 'deploy: %s\n' "$*"; }
fail() {
  printf 'deploy: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  local status=$?
  [[ -n "$STAGING" ]] && rm -rf "$STAGING"
  [[ -n "$NEXT_LINK" ]] && rm -f "$NEXT_LINK"
  [[ -n "$UPLOAD" ]] && rm -rf "$UPLOAD"
  [[ $OWN_LOCK -eq 1 ]] && rm -rf "$LOCK"
  if [[ $status -eq 0 ]]; then
    log "finished"
  else
    log "failed with exit status $status"
  fi
  exit "$status"
}

# A stopped unit gets SIGTERM; exiting through the EXIT trap still cleans up.
trap cleanup EXIT
trap 'exit 143' TERM
trap 'exit 130' INT

# mkdir is atomic, so exactly one deploy holds the lock. A lock whose owner is
# gone means a deploy was killed before its cleanup ran; what it left
# half-done needs an operator's eyes before the next deploy proceeds.
acquire_lock() {
  if mkdir "$LOCK" 2>/dev/null; then
    OWN_LOCK=1
    echo $$ > "$LOCK/pid"
    return
  fi
  local pid
  pid="$(cat "$LOCK/pid" 2>/dev/null || true)"
  if [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null; then
    fail "another deploy is running (pid $pid); refusing to start"
  fi
  fail "lock $LOCK is held by pid ${pid:-unknown}, which is not running; inspect the host and the last deploy's journal, then remove $LOCK"
}

# The canonical host from FLIP_WEB_ORIGIN, the name Caddy serves.
canonical_host() {
  local origin
  origin="$(sed -n 's/^FLIP_WEB_ORIGIN=//p' "$WEB_ENV" | tail -n 1)"
  origin="${origin#https://}"
  origin="${origin%%/*}"
  [[ -n "$origin" ]] || fail "FLIP_WEB_ORIGIN is not set in $WEB_ENV"
  printf '%s' "$origin"
}

# Asks local Caddy under the canonical name, so the check covers Caddy and
# flip web without depending on the host reaching its own public address.
wait_healthy() {
  local host="$1" code remaining probe_timeout deadline=$((SECONDS + HEALTH_TIMEOUT))
  while :; do
    remaining=$((deadline - SECONDS))
    if ((remaining <= 0)); then
      fail "/health did not answer 200 within ${HEALTH_TIMEOUT}s (last: ${code:-none}); the release symlink stays on the new release"
    fi
    probe_timeout=$remaining
    ((probe_timeout > 10)) && probe_timeout=10
    code="$(curl --silent --output /dev/null --write-out '%{http_code}' --max-time "$probe_timeout" \
      --resolve "$host:443:127.0.0.1" "https://$host/health" || true)"
    if [[ "$code" == "200" ]]; then
      log "/health answered 200"
      return
    fi
    remaining=$((deadline - SECONDS))
    ((remaining > 0)) || continue
    sleep "$(awk -v interval="$HEALTH_INTERVAL" -v remaining="$remaining" 'BEGIN { print (interval < remaining ? interval : remaining) }')"
  done
}

# rename(2) replaces the symlink in one step, so /opt/flip never disappears
# under a timer that starts mid-deploy. GNU mv spells "replace the link, do not
# descend into it" -T; BSD mv, where the tests run, spells it -h.
swap_symlink() {
  local release="$1"
  NEXT_LINK="$CURRENT.next.$$"
  ln -s "$release" "$NEXT_LINK"
  if mv --version >/dev/null 2>&1; then
    mv -T "$NEXT_LINK" "$CURRENT"
  else
    mv -fh "$NEXT_LINK" "$CURRENT"
  fi
  NEXT_LINK=""
}

prune() {
  local keep_new="$1" keep_previous="$2" dir name
  for dir in "$RELEASES"/*/; do
    name="$(basename "$dir")"
    [[ "$name" == "$keep_new" || "$name" == "$keep_previous" ]] && continue
    log "removing release $name"
    rm -rf "${RELEASES:?}/$name"
  done
}

# A retry must use the predecessor from before the first symlink swap.
# Legacy installs can only infer it when the layout has one possible answer.
previous_release() {
  local commit="$1" release="$2" dir previous="" candidates=0
  if [[ -f "$release/.previous-release" ]]; then
    cat "$release/.previous-release"
    return
  fi
  for dir in "$RELEASES"/*/; do
    [[ -d "$dir" ]] || continue
    [[ "$(basename "$dir")" == "$commit" ]] && continue
    previous="$(basename "$dir")"
    candidates=$((candidates + 1))
  done
  if ((candidates > 1)); then
    fail "ambiguous predecessor for $commit; record the known previous release directory name in $release/.previous-release (docs/deployment.md, Pushed deploys)"
  fi
  printf '%s' "$previous"
}

main() {
  [[ $# -eq 2 ]] || fail "usage: deploy-release.sh UPLOAD COMMIT"
  # Only a directory shaped like the workflow's mktemp is ever removed.
  case "$(basename "$1")" in
  flip-deploy.*) [[ -d "$1" ]] && UPLOAD="$1" ;;
  esac
  [[ -n "$UPLOAD" ]] || fail "$1 is not a flip-deploy.* upload directory"
  local commit="$2"
  [[ "$commit" =~ ^[0-9a-f]{7,40}$ ]] || fail "commit '$commit' is not a hexadecimal hash"

  acquire_lock

  [[ -L "$CURRENT" ]] || fail "$CURRENT is not a symlink; move the installed release into $RELEASES and link it (docs/deployment.md, Pushed deploys)"
  local previous serving release="$RELEASES/$commit" host
  serving="$(basename "$(readlink "$CURRENT")")"
  previous="$serving"
  if [[ "$serving" == "$commit" ]]; then
    previous="$(previous_release "$commit" "$release")"
  fi
  if [[ -n "$previous" ]]; then
    [[ "$previous" != */* && "$previous" != . && "$previous" != .. && "$previous" != "$commit" &&
      -d "$RELEASES/$previous" && ! -L "$RELEASES/$previous" ]] ||
      fail "invalid predecessor '$previous'; record a distinct release directory name in $release/.previous-release (docs/deployment.md, Pushed deploys)"
  fi
  host="$(canonical_host)"

  log "unpacking $commit"
  mkdir -p "$RELEASES"
  STAGING="$(mktemp -d "$RELEASES/.incoming.XXXXXX")"
  tar -xzf "$UPLOAD/release.tar.gz" -C "$STAGING" --no-same-owner
  [[ -x "$STAGING/bin/flip" ]] || fail "the release has no executable bin/flip"
  [[ -d "$STAGING/web/dist" ]] || fail "the release has no web/dist"
  printf '%s\n' "$previous" > "$STAGING/.previous-release"
  chmod -R u=rwX,go=rX "$STAGING"

  log "taking the publishing journal backup"
  systemctl start flip-backup.service || fail "backup failed; the release symlink and flip-web are unchanged"

  if [[ "$serving" == "$commit" ]]; then
    if [[ ! -f "$release/.previous-release" ]]; then
      mv "$STAGING/.previous-release" "$release/.previous-release"
    fi
    log "$commit is already the serving release; restarting it"
  else
    if [[ -e "$release" ]]; then
      log "replacing the retained release $commit"
      rm -rf "$release"
    fi
    mv "$STAGING" "$release"
    STAGING=""
    swap_symlink "$release"
    log "release symlink now on $commit (previous: $previous)"
  fi

  systemctl restart flip-web.service
  log "restarted flip-web; waiting up to ${HEALTH_TIMEOUT}s for https://$host/health"
  wait_healthy "$host"

  prune "$commit" "$previous"
}

main "$@"
