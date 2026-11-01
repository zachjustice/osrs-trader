#!/usr/bin/env bash
# Behavioural tests for deploy-release.sh against a throwaway release layout,
# with systemctl, curl and sqlite3 stubbed on PATH. The backup is `systemctl start
# flip-backup.service`, so the systemctl stub stands in for it too. Each stub
# call records where the release symlink pointed at that moment, which is how
# these tests prove ordering: the backup ran before the swap, the restart after.
#
# caddy and systemd-analyze are stubbed too. The release carries the repository's
# real Caddyfile, units and pinned Caddy version; each host starts with those
# installed, so a case sees a reload only when it changes a file.
#
# Run: bash deploy/deploy-release.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
DEPLOY="$SCRIPT_DIR/deploy-release.sh"
PINNED_CADDY="$(sed -n 's/^CADDY_VERSION=//p' "$SCRIPT_DIR/validate-caddy.sh")"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

STUB_DIR="$WORK/bin"
mkdir -p "$STUB_DIR"

cat > "$STUB_DIR/systemctl" <<'STUB'
#!/usr/bin/env bash
printf 'systemctl %s @%s\n' "$*" "$(basename "$(readlink "$FLIP_DEPLOY_CURRENT")")" >> "$CALLS"
if [[ "$*" == "start flip-backup.service" ]]; then
  # A gated backup holds the deploy mid-flight until the test releases it.
  if [[ -n "${BACKUP_GATE:-}" ]]; then
    : > "$BACKUP_GATE.reached"
    for _ in $(seq 100); do
      [[ -e "$BACKUP_GATE" ]] && break
      sleep 0.1
    done
  fi
  exit "${BACKUP_STATUS:-0}"
fi
if [[ "$1" == reload && "${FAIL_RELOAD:-}" == "$2" ]]; then
  exit 1
fi
if [[ "$1" == daemon-reload && "${FAIL_RELOAD:-}" == daemon-reload ]]; then
  exit 1
fi
# FAIL_RESTART_UNIT (default flip-web.service) fails to restart while a release
# named in FAIL_RESTART_RELEASES is linked.
if [[ "$1" == restart && "$2" == "${FAIL_RESTART_UNIT:-flip-web.service}" ]]; then
  serving="$(basename "$(readlink "$FLIP_DEPLOY_CURRENT")")"
  [[ " ${FAIL_RESTART_RELEASES:-} " == *" $serving "* ]] && exit 1
fi
if [[ "$1" == stop ]]; then
  [[ "${FAIL_STOP_UNIT:-}" == "$2" ]] && exit 1
  [[ "$2" == *.timer && ! -e "$FLIP_DEPLOY_UNIT_DIR/$2" ]] && exit 5
  : > "$HOST/stopped-$2"
  [[ "$2" == *.timer ]] && rm -f "$HOST/active-$2"
  if [[ "$2" == flip-web.service && "${ADVANCE_SCHEMA_ON_WEB_STOP:-0}" == 1 ]]; then
    : > "$SCHEMA_ADVANCED"
  fi
fi
if [[ "$1" == start && "$2" == *.timer ]]; then
  [[ -e "$FLIP_DEPLOY_UNIT_DIR/$2" ]] || exit 5
  : > "$HOST/active-$2"
fi
if [[ "$1" == disable ]]; then
  [[ -e "$FLIP_DEPLOY_UNIT_DIR/$2" ]] || exit 5
  rm -f "$HOST/enabled-$2"
fi
if [[ "$1" == enable ]]; then
  [[ -e "$FLIP_DEPLOY_UNIT_DIR/$2" ]] || exit 5
  : > "$HOST/enabled-$2"
fi
if [[ "$1" == is-active ]]; then
  unit="$2"
  [[ "$unit" == --quiet ]] && unit="$3"
  if [[ "${STILL_ACTIVE_UNIT:-}" == "$unit" ]]; then
    [[ "$2" == --quiet ]] || printf 'active\n'
    exit 0
  fi
  if [[ "$unit" == *.timer && ! -e "$FLIP_DEPLOY_UNIT_DIR/$unit" ]]; then
    [[ "$2" == --quiet ]] || printf 'unknown\n'
    exit 4
  fi
  if [[ "$unit" == *.timer && -e "$HOST/active-$unit" &&
    " ${INACTIVE_TIMERS:-} " != *" $unit "* ]]; then
    [[ "$2" == --quiet ]] || printf 'active\n'
    exit 0
  fi
  [[ "$2" == --quiet ]] || printf 'inactive\n'
  exit 3
fi
if [[ "$1" == is-enabled ]]; then
  unit="$2"
  [[ "$unit" == --quiet ]] && unit="$3"
  if [[ ! -e "$FLIP_DEPLOY_UNIT_DIR/$unit" ]]; then
    [[ "$2" == --quiet ]] || printf 'not-found\n'
    exit 4
  fi
  if [[ -e "$HOST/enabled-$unit" ]]; then
    [[ "$2" == --quiet ]] || printf 'enabled\n'
    exit 0
  fi
  [[ "$2" == --quiet ]] || printf 'disabled\n'
  exit 1
fi
exit 0
STUB

# Answers each call with the next code in CURL_CODES; the last one repeats.
# A release named in UNHEALTHY_RELEASES answers 503 while it is linked.
cat > "$STUB_DIR/curl" <<'STUB'
#!/usr/bin/env bash
printf 'curl %s\n' "$*" >> "$CALLS"
serving="$(basename "$(readlink "$FLIP_DEPLOY_CURRENT")")"
if [[ -n "${CURL_SLOW:-}" ]]; then
  while [[ $# -gt 0 ]]; do
    if [[ "$1" == --max-time ]]; then
      max_time="$2"
      break
    fi
    shift
  done
  sleep "$(awk -v slow="$CURL_SLOW" -v max="$max_time" 'BEGIN { print (slow < max ? slow : max) }')"
fi
n=$(( $(cat "$CURL_COUNT" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$CURL_COUNT"
if [[ " ${UNHEALTHY_RELEASES:-} " == *" $serving "* ]]; then
  printf '503'
  exit 0
fi
set -- $CURL_CODES
code="${!#}"
(( n <= $# )) && code="${!n}"
printf '%s' "$code"
STUB

# Answers each user_version read with the next value in SCHEMA_VERSIONS (the
# last one repeats); "error" fails the read as an unreadable journal would.
cat > "$STUB_DIR/sqlite3" <<'STUB'
#!/usr/bin/env bash
printf 'sqlite3 %s @%s\n' "$*" "$(basename "$(readlink "$FLIP_DEPLOY_CURRENT")")" >> "$CALLS"
n=$(( $(cat "$SQLITE_COUNT" 2>/dev/null || echo 0) + 1 ))
echo "$n" > "$SQLITE_COUNT"
set -- ${SCHEMA_VERSIONS:-36}
version="${!#}"
(( n <= $# )) && version="${!n}"
[[ -e "$SCHEMA_ADVANCED" ]] && version=37
if [[ "$version" == error ]]; then
  echo 'Error: unable to open database file' >&2
  exit 1
fi
printf '%s\n' "$version"
STUB
cat > "$STUB_DIR/mv" <<'STUB'
#!/usr/bin/env bash
if [[ "${FAIL_SWAP:-0}" == 1 && "$*" == *'.next.'* ]]; then
  exit 1
fi
/bin/mv "$@"
STUB
# `caddy validate` fails like the real one without the host's settings, so a
# pass proves caddy.env reached it. It must not be pointed at the real log.
cat > "$STUB_DIR/caddy" <<'STUB'
#!/usr/bin/env bash
printf 'caddy %s @%s\n' "$*" "$(basename "$(readlink "$FLIP_DEPLOY_CURRENT")")" >> "$CALLS"
case "$1" in
version)
  printf 'v%s h1:stub\n' "${CADDY_INSTALLED:?}"
  ;;
validate)
  [[ -n "${FLIP_HOST:-}" && "${FLIP_ACCESS_LOG:-}" != /var/log/* && "$FLIP_ACCESS_LOG" != "" ]] || {
    echo 'caddy: environment from caddy.env missing' >&2
    exit 1
  }
  [[ "${FLIP_HOST}" == flip.example.com && "${ACME_EMAIL:-}" == ops@example.com ]] || {
    echo 'caddy: caddy.env was not read as systemd reads it' >&2
    exit 1
  }
  if [[ "${INVALID_CADDYFILE:-0}" == 1 ]]; then
    echo 'Error: adapting config using caddyfile: unrecognized directive' >&2
    exit 1
  fi
  ;;
esac
STUB
cat > "$STUB_DIR/systemd-analyze" <<'STUB'
#!/usr/bin/env bash
printf 'systemd-analyze %s\n' "$*" >> "$CALLS"
if [[ "${INVALID_UNIT:-0}" == 1 ]]; then
  echo 'flip-web.service: Unknown key name in section Service' >&2
  if [[ " $* " == *' --recursive-errors=no '* ]]; then
    exit 1
  fi
  exit 0
fi
STUB
chmod +x "$STUB_DIR/systemctl" "$STUB_DIR/curl" "$STUB_DIR/sqlite3" "$STUB_DIR/mv" "$STUB_DIR/caddy" "$STUB_DIR/systemd-analyze"

PATH="$STUB_DIR:$PATH"
export PATH

FAILURES=0
OLD=aaaaaaa
PREV=bbbbbbb
CUR=ccccccc
NEW=dddddddddddddddddddddddddddddddddddddddd

# copy_deploy_files DIR -- the repository's Caddyfile, units and Caddy pin, in
# the layout the release tarball carries.
copy_deploy_files() {
  mkdir -p "$1/systemd"
  cp "$SCRIPT_DIR/Caddyfile" "$SCRIPT_DIR/validate-caddy.sh" "$1/"
  cp "$SCRIPT_DIR"/systemd/* "$1/systemd/"
}

# new_host -- a fresh host: releases OLD (oldest), PREV and CUR, with the
# release symlink on CUR. Exports the paths the deploy script reads.
new_host() {
  HOST="$WORK/host-$RANDOM$RANDOM"
  export HOST
  mkdir -p "$HOST/releases" "$HOST/run" "$HOST/etc" "$HOST/tmp" "$HOST/data"
  : > "$HOST/data/journal.db"
  for r in "$OLD" "$PREV" "$CUR"; do
    mkdir -p "$HOST/releases/$r/bin" "$HOST/releases/$r/web/dist"
    copy_deploy_files "$HOST/releases/$r/deploy"
  done
  # The host runs what CUR shipped: nothing differs until a case changes it.
  mkdir -p "$HOST/etc/caddy" "$HOST/etc/systemd"
  cp "$SCRIPT_DIR/Caddyfile" "$HOST/etc/caddy/Caddyfile"
  cp "$SCRIPT_DIR"/systemd/* "$HOST/etc/systemd/"
  for timer in flip-collect.timer flip-backup.timer; do
    : > "$HOST/active-$timer"
    : > "$HOST/enabled-$timer"
  done
  printf '# the canonical host\nFLIP_HOST=flip.example.com\nACME_EMAIL="ops@example.com"\nFLIP_UPSTREAM_CA=/etc/caddy/ca.pem\n' > "$HOST/etc/caddy/caddy.env"
  ln -s "$HOST/releases/$CUR" "$HOST/flip"
  printf 'FLIP_WEB_ADDR=127.0.0.1:8443\nFLIP_WEB_ORIGIN=https://flip.example.com\n' > "$HOST/etc/web.env"
  export FLIP_DEPLOY_RELEASES="$HOST/releases"
  export FLIP_DEPLOY_CURRENT="$HOST/flip"
  export FLIP_DEPLOY_LOCK="$HOST/run/flip-deploy.lock"
  export FLIP_DEPLOY_WEB_ENV="$HOST/etc/web.env"
  export FLIP_DEPLOY_JOURNAL="$HOST/data/journal.db"
  export FLIP_DEPLOY_CADDY="$STUB_DIR/caddy"
  export FLIP_DEPLOY_CADDY_ENV="$HOST/etc/caddy/caddy.env"
  export FLIP_DEPLOY_CADDYFILE="$HOST/etc/caddy/Caddyfile"
  export FLIP_DEPLOY_UNIT_DIR="$HOST/etc/systemd"
  export CADDY_INSTALLED="$PINNED_CADDY"
  export FLIP_DEPLOY_HEALTH_TIMEOUT=5
  export FLIP_DEPLOY_HEALTH_INTERVAL=0.1
  export CALLS="$HOST/calls"
  export CURL_COUNT="$HOST/curl-count"
  export SQLITE_COUNT="$HOST/sqlite-count"
  export SCHEMA_ADVANCED="$HOST/schema-advanced"
  : > "$CALLS"
}

# stage_upload -- what the workflow copies to the host: the tarball and this
# script, in a mktemp directory. Sets UPLOAD.
stage_upload() {
  local src="$WORK/src-$RANDOM$RANDOM"
  mkdir -p "$src/bin" "$src/web/dist"
  copy_deploy_files "$src/deploy"
  printf '#!/bin/sh\necho flip\n' > "$src/bin/flip"
  chmod +x "$src/bin/flip"
  printf '<!doctype html>\n' > "$src/web/dist/index.html"
  UPLOAD="$(mktemp -d "$HOST/tmp/flip-deploy.XXXXXX")"
  tar -czf "$UPLOAD/release.tar.gz" -C "$src" bin web deploy
  cp "$DEPLOY" "$UPLOAD/deploy-release.sh"
}

# edit_release COMMAND -- runs COMMAND inside the staged release before it
# deploys, to change a unit or the Caddyfile the way a commit would.
edit_release() {
  local dir="$WORK/edit-$RANDOM$RANDOM"
  mkdir -p "$dir"
  tar -xzf "$UPLOAD/release.tar.gz" -C "$dir"
  (cd "$dir" && eval "$1")
  tar -czf "$UPLOAD/release.tar.gz" -C "$dir" $(cd "$dir" && ls -d bin web deploy 2>/dev/null)
}

# run_deploy <name> [commit] -- runs the uploaded script as the unit would.
run_deploy() {
  CASE_NAME="$1"
  bash "$UPLOAD/deploy-release.sh" "$UPLOAD" "${2:-$NEW}" > "$HOST/out" 2>&1
  STATUS=$?
  OUT="$(cat "$HOST/out")"
}

target() { basename "$(readlink "$FLIP_DEPLOY_CURRENT")"; }
releases() { (cd "$FLIP_DEPLOY_RELEASES" && ls -A | sort | tr '\n' ' ' | sed 's/ $//'); }
calls() { grep "^$1" "$CALLS" | tr '\n' '|' | sed 's/|$//'; }
exists() { [[ -e "$1" ]] && echo yes || echo no; }
timer_active() { exists "$HOST/active-$1"; }
timer_enabled() { exists "$HOST/enabled-$1"; }
quiesce_calls() {
  local unit
  printf '|systemctl is-active flip-collect.timer @%s|systemctl is-active flip-backup.timer @%s' "$NEW" "$NEW"
  for unit in flip-collect.timer flip-backup.timer flip-web.service flip-collect.service flip-backup.service; do
    printf '|systemctl stop %s @%s|systemctl is-active %s @%s' "$unit" "$NEW" "$unit" "$NEW"
  done
}
restore_timer_calls() {
  printf '|systemctl start flip-collect.timer @%s|systemctl start flip-backup.timer @%s' "$1" "$1"
}

check() {
  local what="$1" got="$2" want="$3"
  if [[ "$got" == "$want" ]]; then
    printf 'ok   %s: %s\n' "$CASE_NAME" "$what"
  else
    printf 'FAIL %s: %s\n       want: %s\n        got: %s\n' "$CASE_NAME" "$what" "$want" "$got"
    FAILURES=$((FAILURES + 1))
  fi
}

check_match() {
  local what="$1" got="$2" pattern="$3"
  if [[ "$got" =~ $pattern ]]; then
    printf 'ok   %s: %s\n' "$CASE_NAME" "$what"
  else
    printf 'FAIL %s: %s\n    pattern: %s\n        got: %s\n' "$CASE_NAME" "$what" "$pattern" "$got"
    FAILURES=$((FAILURES + 1))
  fi
}

# ---------------------------------------------------------------------------

new_host
stage_upload
CURL_CODES="000 503 200" run_deploy "healthy deploy"
check "exit status" "$STATUS" 0
check "symlink is on the new release" "$(target)" "$NEW"
check "keeps the previous release, removes older ones" "$(releases)" "$CUR $NEW"
check "backup ran on the old release, restart on the new" "$(calls systemctl)" \
  "systemctl start flip-backup.service @$CUR|systemctl restart flip-web.service @$NEW"
check "the release holds the binary" "$("$FLIP_DEPLOY_CURRENT/bin/flip")" "flip"
check "the release holds the website" "$(exists "$FLIP_DEPLOY_CURRENT/web/dist/index.html")" "yes"
check "polled /health until it answered 200" "$(grep -c '^curl' "$CALLS")" 3
check_match "health goes to the canonical host through local Caddy" "$(calls curl)" \
  "--resolve flip.example.com:443:127.0.0.1 .*https://flip.example.com/health"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"
check "no temporary files left on the host" "$(ls -A "$HOST/tmp" "$HOST/run" | grep -v ':$' | grep -c .)" 0

new_host
stage_upload
BACKUP_STATUS=1 CURL_CODES=200 run_deploy "failed backup"
check "exit status" "$STATUS" 1
check_match "names the backup" "$OUT" "backup failed"
check "symlink unchanged" "$(target)" "$CUR"
check "flip-web never restarted" "$(calls 'systemctl restart')" ""
check "no release unpacked, nothing pruned" "$(releases)" "$OLD $PREV $CUR"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

new_host
stage_upload
FAIL_SWAP=1 CURL_CODES=200 run_deploy "failed symlink swap"
check "exit status" "$STATUS" 1
check "symlink unchanged" "$(target)" "$CUR"
check "temporary symlink removed" "$(find "$HOST" -maxdepth 1 -name 'flip.next.*' | wc -l | tr -d ' ')" 0
check "upload removed" "$(exists "$UPLOAD")" "no"

new_host
stage_upload
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "unhealthy release, schema unchanged"
check "exit status" "$STATUS" 1
check_match "names the health check" "$OUT" "/health did not answer 200 within 5s"
check_match "names the rollback" "$OUT" "$NEW failed its health check; rolled back to $CUR, which is healthy"
check "symlink is back on the previous release" "$(target)" "$CUR"
check "schema read before the swap and after the failure" "$(calls sqlite3)" \
  "sqlite3 -readonly $FLIP_DEPLOY_JOURNAL PRAGMA user_version; @$CUR|sqlite3 -readonly $FLIP_DEPLOY_JOURNAL PRAGMA user_version; @$NEW"
check "flip-web restarted on the new release, then the previous" "$(calls systemctl)" \
  "systemctl start flip-backup.service @$CUR|systemctl restart flip-web.service @$NEW$(quiesce_calls)|systemctl restart flip-web.service @$CUR$(restore_timer_calls "$CUR")"
check_match "web stops before the final schema read" "$(tr '\n' '|' < "$CALLS")" \
  "systemctl stop flip-web.service @$NEW.*sqlite3 -readonly $FLIP_DEPLOY_JOURNAL PRAGMA user_version; @$NEW"
check "nothing pruned" "$(releases)" "$OLD $PREV $CUR $NEW"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"
check "last line reports the failure" "$(tail -n 1 "$HOST/out")" "deploy: failed with exit status 1"

new_host
stage_upload
ADVANCE_SCHEMA_ON_WEB_STOP=1 UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "schema advances while web stops"
check "exit status" "$STATUS" 1
check_match "refuses rollback after the final schema commit" "$OUT" "from schema version 36 to 37; $CUR would refuse it, so it is not rolled back"
check "symlink stays on the new release" "$(target)" "$NEW"
check "web stopped before the advanced schema was read" "$(calls sqlite3)" \
  "sqlite3 -readonly $FLIP_DEPLOY_JOURNAL PRAGMA user_version; @$CUR|sqlite3 -readonly $FLIP_DEPLOY_JOURNAL PRAGMA user_version; @$NEW"
check "timers restored on the selected release" "$(calls 'systemctl start flip-collect.timer')" "systemctl start flip-collect.timer @$NEW"
check "web restarted on the selected release after quiescence" "$(calls 'systemctl restart')" \
  "systemctl restart flip-web.service @$NEW|systemctl restart flip-web.service @$NEW"

new_host
stage_upload
SCHEMA_VERSIONS="36 37" FAIL_RESTART_RELEASES="$NEW" CURL_CODES=503 run_deploy "schema advanced, recovery restart fails"
check "exit status" "$STATUS" 1
check_match "reports the recovery restart failure" "$OUT" "could not restart flip-web on $NEW"
check "symlink stays on the new release" "$(target)" "$NEW"
check "attempts recovery restart" "$(calls 'systemctl restart')" \
  "systemctl restart flip-web.service @$NEW|systemctl restart flip-web.service @$NEW"

new_host
stage_upload
INACTIVE_TIMERS=flip-backup.timer UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback with inactive backup timer"
check "exit status" "$STATUS" 1
check "symlink is on the previous release" "$(target)" "$CUR"
check "active collect timer restored" "$(calls 'systemctl start flip-collect.timer')" "systemctl start flip-collect.timer @$CUR"
check "inactive backup timer stays inactive" "$(calls 'systemctl start flip-backup.timer')" ""

new_host
stage_upload
FAIL_STOP_UNIT=flip-web.service UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "web cannot be quiesced"
check "exit status" "$STATUS" 1
check_match "reports the stop failure" "$OUT" "release services could not be stopped"
check "symlink stays on the new release" "$(target)" "$NEW"
check "no final schema read" "$(grep -c '^sqlite3' "$CALLS")" 1
check "timers restored" "$(calls 'systemctl start flip-collect.timer')" "systemctl start flip-collect.timer @$NEW"

for mode in stale-old-process refuses-to-start; do
  new_host
  stage_upload
  unhealthy=""
  [[ "$mode" == refuses-to-start ]] && unhealthy="$NEW"
  FAIL_RESTART_RELEASES="$NEW" UNHEALTHY_RELEASES="$unhealthy" CURL_CODES=200 run_deploy "new release restart fails: $mode"
  check "exit status" "$STATUS" 1
  check_match "reports the restart failure" "$OUT" "$NEW could not restart flip-web; rolled back to $CUR, which is healthy"
  check "symlink is back on the previous release" "$(target)" "$CUR"
  check "never probes the failed new restart" "$(grep -c '^curl' "$CALLS")" 1
done

new_host
stage_upload
FAIL_RESTART_RELEASES="$NEW $CUR" CURL_CODES=200 run_deploy "rollback restart also fails"
check "exit status" "$STATUS" 1
check_match "reports the rollback restart failure" "$OUT" "rollback to $CUR could not restart flip-web"
check "symlink is on the previous release" "$(target)" "$CUR"
check "never claims a healthy rollback" "$(grep -c '^curl' "$CALLS")" 0

stage_upload
CURL_CODES=200 run_deploy "fixed redeploy after a rollback"
check "exit status" "$STATUS" 0
check "symlink is on the new release" "$(target)" "$NEW"
check "keeps the release it rolled back to" "$(releases)" "$CUR $NEW"

new_host
stage_upload
UNHEALTHY_RELEASES="$NEW $CUR" CURL_CODES=200 run_deploy "rollback also unhealthy"
check "exit status" "$STATUS" 1
check_match "fails loudly" "$OUT" "the rollback to $CUR is also unhealthy; not retrying"
check "symlink is on the previous release" "$(target)" "$CUR"
check "one restart each, no retry" "$(calls 'systemctl restart')" \
  "systemctl restart flip-web.service @$NEW|systemctl restart flip-web.service @$CUR"
check "nothing pruned" "$(releases)" "$OLD $PREV $CUR $NEW"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

# A journal that did not exist before and still does not cannot have moved.
new_host
rm "$FLIP_DEPLOY_JOURNAL"
stage_upload
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "unhealthy release, no journal"
check "exit status" "$STATUS" 1
check_match "names the rollback" "$OUT" "rolled back to $CUR"
check "symlink is back on the previous release" "$(target)" "$CUR"
check "no schema read" "$(calls sqlite3)" ""

new_host
stage_upload
FLIP_DEPLOY_HEALTH_TIMEOUT=1 SCHEMA_VERSIONS="36 37" CURL_CODES=503 run_deploy "health never reaches 200, schema advanced"
check "exit status" "$STATUS" 1
check_match "names the health check" "$OUT" "/health did not answer 200 within 1s"
check_match "names the schema change" "$OUT" "from schema version 36 to 37; $CUR would refuse it, so it is not rolled back"
check_match "names the pre-upgrade copy" "$OUT" "$FLIP_DEPLOY_JOURNAL\\.v36-pre-v37-\\*"
check_match "points at the restore runbook" "$OUT" "docs/deployment.md, Failed deploys"
check "symlink stays on the new release" "$(target)" "$NEW"
check "flip-web restarted after quiescence" "$(calls 'systemctl restart')" \
  "systemctl restart flip-web.service @$NEW|systemctl restart flip-web.service @$NEW"
check "nothing pruned" "$(releases)" "$OLD $PREV $CUR $NEW"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

stage_upload
CURL_CODES=200 run_deploy "healthy retry after health timeout"
check "exit status" "$STATUS" 0
check "symlink stays on the new release" "$(target)" "$NEW"
check "keeps exactly the new and previous releases" "$(releases)" "$CUR $NEW"
check "records the original predecessor" "$(cat "$FLIP_DEPLOY_CURRENT/.previous-release" 2>/dev/null)" "$CUR"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

stage_upload
CURL_CODES=200 run_deploy "retry of the healthy commit"
check "exit status" "$STATUS" 0
check "keeps the same predecessor" "$(releases)" "$CUR $NEW"
check "predecessor metadata unchanged" "$(cat "$FLIP_DEPLOY_CURRENT/.previous-release" 2>/dev/null)" "$CUR"

new_host
stage_upload
started="$(date +%s)"
FLIP_DEPLOY_HEALTH_TIMEOUT=2 FLIP_DEPLOY_HEALTH_INTERVAL=5 CURL_SLOW=4 SCHEMA_VERSIONS="36 37" CURL_CODES=503 run_deploy "slow health probe"
elapsed=$(( $(date +%s) - started ))
check "exit status" "$STATUS" 1
check_match "health check times out" "$OUT" "/health did not answer 200 within 2s"
check "one probe before deadline" "$(grep -c '^curl' "$CALLS")" 1
check_match "probe timeout capped to deadline" "$(calls curl)" "--max-time 2 "
CASE_NAME="slow health probe"
if ((elapsed > 3)); then
  printf 'FAIL %s: elapsed %ss exceeds 3s\n' "$CASE_NAME" "$elapsed"
  FAILURES=$((FAILURES + 1))
else
  printf 'ok   %s: elapsed %ss\n' "$CASE_NAME" "$elapsed"
fi

new_host
stage_upload
SCHEMA_VERSIONS="36 error" UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "schema unreadable after the failure"
check "exit status" "$STATUS" 1
check_match "explains why it did not roll back" "$OUT" "schema version cannot be read, so it is not rolled back"
check "symlink stays on the new release" "$(target)" "$NEW"
check "flip-web restarted after quiescence" "$(calls 'systemctl restart')" \
  "systemctl restart flip-web.service @$NEW|systemctl restart flip-web.service @$NEW"

new_host
stage_upload
SCHEMA_VERSIONS=error CURL_CODES=200 run_deploy "schema unreadable before the swap"
check "exit status" "$STATUS" 1
check_match "names the journal" "$OUT" "cannot read the journal schema version from $FLIP_DEPLOY_JOURNAL"
check "symlink unchanged" "$(target)" "$CUR"
check "flip-web never restarted" "$(calls 'systemctl restart')" ""
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

# A retry of the serving commit with no predecessor recorded has nothing to
# roll back to.
new_host
rm -rf "$HOST/releases/$OLD" "$HOST/releases/$PREV"
stage_upload
UNHEALTHY_RELEASES="$CUR" CURL_CODES=200 run_deploy "unhealthy with no previous release" "$CUR"
check "exit status" "$STATUS" 1
check_match "says there is nothing to roll back to" "$OUT" "there is no previous release to roll back to"
check "symlink stays on the release" "$(target)" "$CUR"
check "flip-web restarted once" "$(calls 'systemctl restart')" "systemctl restart flip-web.service @$CUR"
check "no schema read after the failure" "$(grep -c '^sqlite3' "$CALLS")" 1
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

# Two real deploys: the first is held inside its backup while the second
# starts, so the lock is contended exactly as on the host.
new_host
stage_upload
FIRST_UPLOAD="$UPLOAD"
GATE="$HOST/backup-gate"
BACKUP_GATE="$GATE" CURL_CODES=200 \
  bash "$FIRST_UPLOAD/deploy-release.sh" "$FIRST_UPLOAD" "$NEW" > "$HOST/first-out" 2>&1 &
FIRST_PID=$!
for _ in $(seq 100); do
  [[ -e "$GATE.reached" ]] && break
  sleep 0.1
done
stage_upload
CURL_CODES=200 run_deploy "second deploy while one runs" eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee
check "exit status" "$STATUS" 1
check_match "names the running deploy" "$OUT" "another deploy is running \\(pid $FIRST_PID\\)"
check "only the first deploy's backup ran" "$(calls systemctl)" "systemctl start flip-backup.service @$CUR"
check "its own temporary directory removed" "$(exists "$UPLOAD")" "no"
check "the running deploy keeps its lock" "$(exists "$FLIP_DEPLOY_LOCK")" "yes"
: > "$GATE"
wait "$FIRST_PID"
FIRST_STATUS=$?
CASE_NAME="first deploy after the refusal"
check "exit status" "$FIRST_STATUS" 0
check "symlink is on the first deploy's release" "$(target)" "$NEW"
check "its temporary directory removed" "$(exists "$FIRST_UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

# A deploy killed outright never ran its cleanup; what it left half-done
# needs an operator's eyes before the next one proceeds.
new_host
stage_upload
mkdir "$FLIP_DEPLOY_LOCK"
sh -c 'exit 0' &
DEAD_PID=$!
wait "$DEAD_PID"
echo "$DEAD_PID" > "$FLIP_DEPLOY_LOCK/pid"
CURL_CODES=200 run_deploy "lock left by a killed deploy"
check "exit status" "$STATUS" 1
check_match "names the lock to inspect" "$OUT" "$FLIP_DEPLOY_LOCK"
check "nothing ran" "$(calls systemctl)" ""
check "lock kept for the operator" "$(exists "$FLIP_DEPLOY_LOCK")" "yes"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"

# A serving release without metadata must have an unambiguous predecessor.
for count in 0 1 2; do
  new_host
  rm -rf "$HOST/releases/$OLD"
  if [[ "$count" == 0 ]]; then
    rm -rf "$HOST/releases/$PREV"
  elif [[ "$count" == 2 ]]; then
    mkdir -p "$HOST/releases/$OLD"
  fi
  stage_upload
  CURL_CODES=200 run_deploy "legacy retry with $count possible predecessors" "$CUR"
  check "symlink unchanged" "$(target)" "$CUR"
  check "temporary directory removed" "$(exists "$UPLOAD")" "no"
  check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"
  if [[ "$count" == 2 ]]; then
    check "exit status" "$STATUS" 1
    check_match "explains the repair" "$OUT" "ambiguous predecessor.*$CUR/.previous-release"
    check "backup and service untouched" "$(calls systemctl)" ""
    check "releases untouched" "$(releases)" "$OLD $PREV $CUR"
    check "no marker written" "$(exists "$FLIP_DEPLOY_CURRENT/.previous-release")" "no"
    # The operator can supply the known predecessor and safely retry.
    printf '%s\n' "$PREV" > "$FLIP_DEPLOY_CURRENT/.previous-release"
    stage_upload
    CURL_CODES=200 run_deploy "legacy retry after recording the predecessor" "$CUR"
    check "exit status" "$STATUS" 0
    check "keeps only the recorded predecessor" "$(releases)" "$PREV $CUR"
  else
    check "exit status" "$STATUS" 0
    expected_previous=""
    expected_releases="$CUR"
    if [[ "$count" == 1 ]]; then
      expected_previous="$PREV"
      expected_releases="$PREV $CUR"
    fi
    check "retains the unambiguous releases" "$(releases)" "$expected_releases"
    check "persists the inferred predecessor" "$(cat "$FLIP_DEPLOY_CURRENT/.previous-release" 2>/dev/null)" "$expected_previous"
    check "flip-web restarted" "$(calls 'systemctl restart')" "systemctl restart flip-web.service @$CUR"
  fi
done

# Recorded names cannot select the serving release or escape the layout.
for previous in "$CUR" ../outside "$HOST/outside" missing . .. linked; do
  new_host
  mkdir -p "$HOST/outside"
  ln -s "$HOST/outside" "$HOST/releases/linked"
  printf '%s\n' "$previous" > "$FLIP_DEPLOY_CURRENT/.previous-release"
  before="$(releases)"
  stage_upload
  CURL_CODES=200 run_deploy "invalid recorded predecessor $previous" "$CUR"
  check "exit status" "$STATUS" 1
  check_match "explains the repair" "$OUT" "invalid predecessor.*.previous-release"
  check "backup and service untouched" "$(calls systemctl)" ""
  check "symlink unchanged" "$(target)" "$CUR"
  check "releases untouched" "$(releases)" "$before"
  check "temporary directory removed" "$(exists "$UPLOAD")" "no"
  check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"
done

# Redeploying the previous release replaces its directory with the upload.
new_host
stage_upload
CURL_CODES=200 run_deploy "deploy over a retained release" "$NEW"
stage_upload
printf '#!/bin/sh\necho flip again\n' > "$WORK/flip-again"
mkdir -p "$WORK/again/bin" "$WORK/again/web/dist"
cp "$WORK/flip-again" "$WORK/again/bin/flip"
chmod +x "$WORK/again/bin/flip"
copy_deploy_files "$WORK/again/deploy"
tar -czf "$UPLOAD/release.tar.gz" -C "$WORK/again" bin web deploy
CURL_CODES=200 run_deploy "deploy over a retained release" $CUR
check "exit status" "$STATUS" 0
check "symlink is back on the retained release" "$(target)" "$CUR"
check "its directory holds the upload" "$("$FLIP_DEPLOY_CURRENT/bin/flip")" "flip again"
check "keeps the release it replaced" "$(releases)" "$CUR $NEW"
check "records the release it replaced" "$(cat "$FLIP_DEPLOY_CURRENT/.previous-release" 2>/dev/null)" "$NEW"
stage_upload
CURL_CODES=200 run_deploy "retry after deploying over a retained release" "$CUR"
check "exit status" "$STATUS" 0
check "keeps the replacement predecessor" "$(releases)" "$CUR $NEW"
check "replacement predecessor unchanged" "$(cat "$FLIP_DEPLOY_CURRENT/.previous-release" 2>/dev/null)" "$NEW"

# An install from before the release layout has a real /opt/flip directory.
# Swapping it for a symlink is a host setup step, not something to guess at.
new_host
rm "$HOST/flip"
mkdir -p "$HOST/flip/bin"
stage_upload
CURL_CODES=200 run_deploy "release path is not a symlink"
check "exit status" "$STATUS" 1
check_match "names the path" "$OUT" "$HOST/flip is not a symlink"
check "nothing ran" "$(calls systemctl)" ""
check "directory untouched" "$(exists "$HOST/flip/bin")" "yes"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"

new_host
stage_upload
CURL_CODES=200 run_deploy "commit is not a hash" "../../etc"
check "exit status" "$STATUS" 1
check "nothing ran" "$(calls systemctl)" ""
check "nothing unpacked" "$(releases)" "$OLD $PREV $CUR"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"

new_host
stage_upload
rm "$UPLOAD/release.tar.gz"
mkdir -p "$WORK/nobin/web/dist"
tar -czf "$UPLOAD/release.tar.gz" -C "$WORK/nobin" web
CURL_CODES=200 run_deploy "release without a binary"
check "exit status" "$STATUS" 1
check_match "names the missing binary" "$OUT" "bin/flip"
check "nothing ran" "$(calls systemctl)" ""
check "nothing unpacked" "$(releases)" "$OLD $PREV $CUR"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"

# --- systemd units and the Caddyfile ship with the release -----------------

# host_sum -- every file the host serves from, so a case can prove it unchanged.
host_sum() { (cd "$HOST/etc" && find . -type f | sort | xargs cat | cksum); }
change_unit() { edit_release 'printf "# changed\n" >> deploy/systemd/flip-web.service'; }
change_caddyfile() { edit_release 'printf "# changed\n" >> deploy/Caddyfile'; }
original_units() { cat "$SCRIPT_DIR"/systemd/* | cksum; }
host_units() { (cd "$FLIP_DEPLOY_UNIT_DIR" && cat $(ls | sort)) | cksum; }

new_host
stage_upload
CURL_CODES=200 run_deploy "preflight order"
check_match "version, Caddyfile and units are checked before the backup" "$(tr '\n' '|' < "$CALLS")" \
  "caddy version @$CUR\|caddy validate --config $WORK/.* --adapter caddyfile @$CUR\|systemd-analyze --recursive-errors=no verify .*\|systemctl start flip-backup.service"
check "the release keeps its units for a later rollback" "$(exists "$FLIP_DEPLOY_CURRENT/deploy/systemd/flip-web.service")" "yes"

new_host
stage_upload
before="$(host_sum)"
INVALID_CADDYFILE=1 CURL_CODES=200 run_deploy "invalid Caddyfile"
check "exit status" "$STATUS" 1
check_match "names the Caddyfile and that nothing changed" "$OUT" "Caddyfile does not validate.*the host is unchanged"
check "no systemctl call, so no backup" "$(calls systemctl)" ""
check "symlink unchanged" "$(target)" "$CUR"
check "releases untouched" "$(releases)" "$OLD $PREV $CUR"
check "host files untouched" "$(host_sum)" "$before"
check "temporary directory removed" "$(exists "$UPLOAD")" "no"
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

new_host
stage_upload
change_unit
before="$(host_sum)"
INVALID_UNIT=1 CURL_CODES=200 run_deploy "invalid unit"
check "exit status" "$STATUS" 1
check_match "names the units and that nothing changed" "$OUT" "systemd units do not verify.*the host is unchanged"
check "no systemctl call, so no backup" "$(calls systemctl)" ""
check "symlink unchanged" "$(target)" "$CUR"
check "releases untouched" "$(releases)" "$OLD $PREV $CUR"
check "host files untouched" "$(host_sum)" "$before"

new_host
stage_upload
before="$(host_sum)"
CADDY_INSTALLED=2.10.0 CURL_CODES=200 run_deploy "installed Caddy is not the pinned release"
check "exit status" "$STATUS" 1
check_match "names both versions" "$OUT" "installed Caddy 2\\.10\\.0 differs from the pinned release $PINNED_CADDY"
check "no systemctl call, so no backup" "$(calls systemctl)" ""
check "symlink unchanged" "$(target)" "$CUR"
check "releases untouched" "$(releases)" "$OLD $PREV $CUR"
check "host files untouched" "$(host_sum)" "$before"

new_host
stage_upload
before="$(host_sum)"
CASE_NAME="warning-only invalid unit stub"
INVALID_UNIT=1 "$STUB_DIR/systemd-analyze" verify "$SCRIPT_DIR/systemd/flip-web.service" > "$HOST/warning" 2>&1
check "the warning stub exits zero without strict mode" "$?" 0
check_match "the stub emitted a warning" "$(cat "$HOST/warning")" "Unknown key name"
: > "$CALLS"
INVALID_UNIT=1 CURL_CODES=200 run_deploy "warning-only invalid unit"
check "exit status" "$STATUS" 1
check_match "strict verification rejects the warning" "$(calls systemd-analyze)" "--recursive-errors=no verify"
check "no backup" "$(calls systemctl)" ""
check "host files untouched" "$(host_sum)" "$before"

new_host
stage_upload
edit_release 'rm -rf deploy'
CURL_CODES=200 run_deploy "release without its units and Caddyfile"
check "exit status" "$STATUS" 1
check_match "names the missing files" "$OUT" "the release has no deploy/Caddyfile"
check "no systemctl call" "$(calls systemctl)" ""

new_host
stage_upload
change_unit
env_before="$(cat "$HOST/etc/caddy/caddy.env" "$FLIP_DEPLOY_WEB_ENV" | cksum)"
CURL_CODES=200 run_deploy "changed unit"
check "exit status" "$STATUS" 0
check "the unit is installed" "$(tail -n 1 "$FLIP_DEPLOY_UNIT_DIR/flip-web.service")" "# changed"
check "other units are as shipped" "$(cmp -s "$SCRIPT_DIR/systemd/caddy.service" "$FLIP_DEPLOY_UNIT_DIR/caddy.service" && echo same)" "same"
check "the Caddyfile is untouched" "$(cmp -s "$SCRIPT_DIR/Caddyfile" "$FLIP_DEPLOY_CADDYFILE" && echo same)" "same"
check "systemd reloads before the restart, Caddy not at all" "$(calls systemctl)" \
  "systemctl start flip-backup.service @$CUR|systemctl daemon-reload @$NEW|systemctl restart flip-web.service @$NEW"
check "no temporary files left beside the unit" "$(ls "$FLIP_DEPLOY_UNIT_DIR" | grep -c flip-deploy)" 0
check "env files untouched" "$(cat "$HOST/etc/caddy/caddy.env" "$FLIP_DEPLOY_WEB_ENV" | cksum)" "$env_before"

new_host
stage_upload
change_caddyfile
CURL_CODES=200 run_deploy "changed Caddyfile"
check "exit status" "$STATUS" 0
check "the Caddyfile is installed" "$(tail -n 1 "$FLIP_DEPLOY_CADDYFILE")" "# changed"
check "units are as shipped" "$(host_units)" "$(original_units)"
check "Caddy reloads before the restart, systemd not at all" "$(calls systemctl)" \
  "systemctl start flip-backup.service @$CUR|systemctl reload caddy.service @$NEW|systemctl restart flip-web.service @$NEW"

new_host
stage_upload
edit_release 'rm deploy/systemd/flip-collect.timer'
CURL_CODES=200 run_deploy "forward removal of a unit"
check "exit status" "$STATUS" 0
check "obsolete host unit removed" "$(exists "$FLIP_DEPLOY_UNIT_DIR/flip-collect.timer")" "no"
check "removed timer stopped" "$(timer_active flip-collect.timer)" "no"
check "removed timer disabled" "$(timer_enabled flip-collect.timer)" "no"
check "stop and disable precede reload" "$(calls 'systemctl \(stop\|disable\|daemon-reload\)')" \
  "systemctl stop flip-collect.timer @$NEW|systemctl disable flip-collect.timer @$NEW|systemctl daemon-reload @$NEW"
check "systemd reloaded for the removed unit" "$(calls 'systemctl daemon-reload')" "systemctl daemon-reload @$NEW"

new_host
stage_upload
edit_release 'rm deploy/systemd/flip-collect.timer'
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback of a removed timer"
check "exit status" "$STATUS" 1
check_match "rolled back after removing a timer" "$OUT" "rolled back to $CUR, which is healthy"
check "removed timer unit restored" "$(exists "$FLIP_DEPLOY_UNIT_DIR/flip-collect.timer")" "yes"
check "removed timer active again" "$(timer_active flip-collect.timer)" "yes"
check "removed timer enabled again" "$(timer_enabled flip-collect.timer)" "yes"
check "timer enabled and started after rollback reload" "$(calls 'systemctl \(daemon-reload\|enable flip-collect.timer\|start flip-collect.timer\)')" \
  "systemctl daemon-reload @$NEW|systemctl daemon-reload @$CUR|systemctl enable flip-collect.timer @$CUR|systemctl start flip-collect.timer @$CUR"

new_host
rm -f "$HOST/active-flip-collect.timer" "$HOST/enabled-flip-collect.timer"
stage_upload
edit_release 'rm deploy/systemd/flip-collect.timer'
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback of an inactive disabled timer"
check "exit status" "$STATUS" 1
check "inactive removed timer remains inactive" "$(timer_active flip-collect.timer)" "no"
check "disabled removed timer remains disabled" "$(timer_enabled flip-collect.timer)" "no"
check "inactive removed timer was not started" "$(calls 'systemctl start flip-collect.timer')" ""

new_host
stage_upload
edit_release 'cp deploy/systemd/flip-web.service deploy/systemd/flip-extra.service'
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback of an added unit"
check "exit status" "$STATUS" 1
check "added host unit removed on rollback" "$(exists "$FLIP_DEPLOY_UNIT_DIR/flip-extra.service")" "no"
check "systemd reloaded on install and rollback" "$(calls 'systemctl daemon-reload')" \
  "systemctl daemon-reload @$NEW|systemctl daemon-reload @$CUR"

new_host
stage_upload
edit_release 'cp deploy/systemd/flip-collect.timer deploy/systemd/flip-extra.timer'
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback of an added timer"
check "exit status" "$STATUS" 1
check_match "the rollback is clean" "$OUT" "rolled back to $CUR, which is healthy"
check "added timer removed on rollback" "$(exists "$FLIP_DEPLOY_UNIT_DIR/flip-extra.timer")" "no"
check "added timer never started" "$(calls 'systemctl \(start\|enable\) flip-extra.timer')" ""

# A rollback puts back what the previous release ran with, and reloads only
# what the failed release had changed.
new_host
stage_upload
change_unit
change_caddyfile
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback after a changed unit and Caddyfile"
check "exit status" "$STATUS" 1
check_match "names the rollback" "$OUT" "rolled back to $CUR, which is healthy"
check "units are the previous release's" "$(host_units)" "$(original_units)"
check "Caddyfile is the previous release's" "$(cmp -s "$SCRIPT_DIR/Caddyfile" "$FLIP_DEPLOY_CADDYFILE" && echo same)" "same"
check "both reload before each restart" "$(calls systemctl)" \
  "systemctl start flip-backup.service @$CUR|systemctl daemon-reload @$NEW|systemctl reload caddy.service @$NEW|systemctl restart flip-web.service @$NEW$(quiesce_calls)|systemctl daemon-reload @$CUR|systemctl reload caddy.service @$CUR|systemctl restart flip-web.service @$CUR$(restore_timer_calls "$CUR")"

new_host
stage_upload
change_caddyfile
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback after a changed Caddyfile only"
check "exit status" "$STATUS" 1
check "Caddyfile is the previous release's" "$(cmp -s "$SCRIPT_DIR/Caddyfile" "$FLIP_DEPLOY_CADDYFILE" && echo same)" "same"
check "systemd never reloads" "$(calls 'systemctl daemon-reload')" ""
check "Caddy reloads for the change and for the rollback" "$(calls 'systemctl reload')" \
  "systemctl reload caddy.service @$NEW|systemctl reload caddy.service @$CUR"

new_host
stage_upload
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback with nothing changed"
check "exit status" "$STATUS" 1
check "no reload of systemd or Caddy" "$(calls 'systemctl .*reload')" ""

# A previous release deployed before units shipped with it records the host files.
new_host
rm -rf "$HOST/releases/$CUR/deploy"
stage_upload
change_unit
change_caddyfile
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback to a release that recorded no units"
check "exit status" "$STATUS" 1
check_match "still rolls back" "$OUT" "rolled back to $CUR, which is healthy"
check "the prior unit was restored" "$(cmp -s "$SCRIPT_DIR/systemd/flip-web.service" "$FLIP_DEPLOY_UNIT_DIR/flip-web.service" && echo same)" "same"
check "the prior Caddyfile was restored" "$(cmp -s "$SCRIPT_DIR/Caddyfile" "$FLIP_DEPLOY_CADDYFILE" && echo same)" "same"
check "the predecessor records the host files" "$(exists "$HOST/releases/$CUR/deploy/systemd/flip-web.service")" "yes"
check "both reloads occur on install and rollback" "$(calls 'systemctl .*reload')" \
  "systemctl daemon-reload @$NEW|systemctl reload caddy.service @$NEW|systemctl daemon-reload @$CUR|systemctl reload caddy.service @$CUR"

# A retry of a serving release that predates shipped units records them.
new_host
rm -rf "$HOST/releases/$CUR/deploy"
printf '%s\n' "$PREV" > "$HOST/releases/$CUR/.previous-release"
stage_upload
CURL_CODES=200 run_deploy "retry of a serving release without recorded units" "$CUR"
check "exit status" "$STATUS" 0
check "the release now holds its units" "$(exists "$FLIP_DEPLOY_CURRENT/deploy/systemd/flip-web.service")" "yes"
check "no reload, since nothing differs" "$(calls systemctl)" \
  "systemctl start flip-backup.service @$CUR|systemctl restart flip-web.service @$CUR"

new_host
rm -rf "$HOST/releases/$PREV/deploy"
printf '%s\n' "$PREV" > "$HOST/releases/$CUR/.previous-release"
stage_upload
CURL_CODES=200 run_deploy "retry cannot snapshot a predecessor that is not serving" "$CUR"
check "exit status" "$STATUS" 1
check_match "refuses a false snapshot" "$OUT" "cannot record the host's files for $PREV because $CUR is serving"
check "no predecessor snapshot was written" "$(exists "$HOST/releases/$PREV/deploy")" "no"

new_host
stage_upload
change_caddyfile
FAIL_RELOAD=caddy.service CURL_CODES=200 run_deploy "Caddy reload fails"
check "exit status" "$STATUS" 1
check_match "names the install failure" "$OUT" "$NEW could not install its units and Caddyfile"
check_match "says the rollback could not reinstall" "$OUT" "rollback to $CUR could not reinstall its units and Caddyfile"
check "symlink is on the previous release" "$(target)" "$CUR"
check "previous web service restarted despite Caddy reload failure" "$(calls 'systemctl restart')" "systemctl restart flip-web.service @$CUR"
check "previous web service health checked" "$(grep -c '^curl' "$CALLS")" 1
check "lock released" "$(exists "$FLIP_DEPLOY_LOCK")" "no"

new_host
stage_upload
change_unit
FAIL_RELOAD=daemon-reload CURL_CODES=200 run_deploy "systemd reload fails"
check "exit status" "$STATUS" 1
check_match "names the install failure" "$OUT" "$NEW could not install its units and Caddyfile"
check "previous web service restarted despite systemd reload failure" "$(calls 'systemctl restart')" "systemctl restart flip-web.service @$CUR"
check "previous web service health checked" "$(grep -c '^curl' "$CALLS")" 1

# A second long-running service, the way #511's scorer ships beside flip-web.
add_scorer() {
  printf '[Unit]\nDescription=scorer\n\n[Service]\nType=simple\nExecStart=/opt/flip/bin/flip score\n\n[Install]\nWantedBy=multi-user.target\n' > "$1/flip-scorer.service"
}
add_scorer_to_release() { edit_release "$(declare -f add_scorer); add_scorer deploy/systemd"; }

new_host
stage_upload
add_scorer_to_release
CURL_CODES=200 run_deploy "release with two long-running services"
check "exit status" "$STATUS" 0
check "both services restart on the new release, then health is polled" \
  "$(grep '^systemctl restart\|^curl' "$CALLS" | sed 's/^\(curl\).*/\1/' | tr '\n' '|' | sed 's/|$//')" \
  "systemctl restart flip-scorer.service @$NEW|systemctl restart flip-web.service @$NEW|curl"
check "oneshot services and Caddy are not restarted" "$(calls 'systemctl restart \(flip-collect\|flip-backup\|caddy\)')" ""
check "a newly shipped service is enabled" "$(timer_enabled flip-scorer.service)" "yes"
check "it is enabled after the daemon-reload" "$(calls 'systemctl \(daemon-reload\|enable flip-scorer\)')" \
  "systemctl daemon-reload @$NEW|systemctl enable flip-scorer.service @$NEW"

# An installed scorer the operator disabled stays disabled.
new_host
add_scorer "$HOST/etc/systemd"
printf '# operator edit\n' >> "$HOST/etc/systemd/flip-scorer.service"
stage_upload
add_scorer_to_release
CURL_CODES=200 run_deploy "installed disabled service"
check "exit status" "$STATUS" 0
check "a deliberately disabled service stays disabled" "$(timer_enabled flip-scorer.service)" "no"
check "it is not enabled" "$(calls 'systemctl enable flip-scorer')" ""
check "the unit is reinstalled" "$(calls 'systemctl daemon-reload')" "systemctl daemon-reload @$NEW"

for unit in flip-scorer.service flip-web.service; do
  new_host
  stage_upload
  add_scorer_to_release
  FAIL_RESTART_UNIT=$unit FAIL_RESTART_RELEASES="$NEW" CURL_CODES=200 run_deploy "two services, $unit restart fails"
  check "exit status" "$STATUS" 1
  check_match "rolls back" "$OUT" "$NEW could not restart ${unit%.service}; rolled back to $CUR, which is healthy"
  check "symlink is back on the previous release" "$(target)" "$CUR"
  check "never probes the failed new restart" "$(grep -c '^curl' "$CALLS")" 1
done

new_host
stage_upload
add_scorer_to_release
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback from two services to one"
check "exit status" "$STATUS" 1
check_match "rolls back" "$OUT" "$NEW failed its health check; rolled back to $CUR, which is healthy"
check "the extra unit is removed" "$(exists "$FLIP_DEPLOY_UNIT_DIR/flip-scorer.service")" "no"
check "the extra service is stopped and disabled before the remaining one restarts" \
  "$(calls 'systemctl \(stop flip-scorer\|disable\|daemon-reload\|restart\)')" \
  "systemctl daemon-reload @$NEW|systemctl restart flip-scorer.service @$NEW|systemctl restart flip-web.service @$NEW|systemctl stop flip-scorer.service @$CUR|systemctl disable flip-scorer.service @$CUR|systemctl daemon-reload @$CUR|systemctl restart flip-web.service @$CUR"

# The host already runs the scorer, enabled; the new release drops it.
new_host
for r in "$OLD" "$PREV" "$CUR"; do add_scorer "$HOST/releases/$r/deploy/systemd"; done
add_scorer "$HOST/etc/systemd"
: > "$HOST/enabled-flip-scorer.service"
stage_upload
UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "rollback of a removed service"
check "exit status" "$STATUS" 1
check_match "rolls back" "$OUT" "rolled back to $CUR, which is healthy"
check "removed service unit restored" "$(exists "$FLIP_DEPLOY_UNIT_DIR/flip-scorer.service")" "yes"
check "removed service enabled again" "$(timer_enabled flip-scorer.service)" "yes"
check "removed service stopped and disabled, then re-enabled and restarted" \
  "$(calls 'systemctl \(stop\|disable\|enable\|restart\) flip-scorer')" \
  "systemctl stop flip-scorer.service @$NEW|systemctl disable flip-scorer.service @$NEW|systemctl enable flip-scorer.service @$CUR|systemctl restart flip-scorer.service @$CUR"

new_host
for r in "$OLD" "$PREV" "$CUR"; do add_scorer "$HOST/releases/$r/deploy/systemd"; done
add_scorer "$HOST/etc/systemd"
stage_upload
add_scorer_to_release
SCHEMA_VERSIONS="36 37" UNHEALTHY_RELEASES="$NEW" CURL_CODES=200 run_deploy "two services, schema advanced"
check "exit status" "$STATUS" 1
check "both services restarted on the selected release after quiescence" "$(calls 'systemctl restart')" \
  "systemctl restart flip-scorer.service @$NEW|systemctl restart flip-web.service @$NEW|systemctl restart flip-scorer.service @$NEW|systemctl restart flip-web.service @$NEW"

echo
if [[ $FAILURES -gt 0 ]]; then
  echo "$FAILURES check(s) failed"
  exit 1
fi
echo "all checks passed"
