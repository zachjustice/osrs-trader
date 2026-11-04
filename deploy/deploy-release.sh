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
# The release also carries the systemd units and Caddyfile it was built with
# (deploy/ in the tarball). Before the backup, three checks must pass: the
# Caddyfile validates with the installed Caddy under the host's caddy.env, the
# units verify, and the installed Caddy is the release pinned in
# deploy/validate-caddy.sh. Caddy upgrades stay a manual operator step. After
# the swap, only files that differ from the host's copies are installed, and
# systemd or Caddy reloads only when its files changed; a rollback reinstalls
# what the previous release ran with. Env files are never touched.
#
# The release declares the users and directories its units run as and in
# (deploy/sysusers.d, deploy/tmpfiles.d). Every deploy applies them, which is
# idempotent, before it installs a unit that names them. market.db lives where
# the collector unit runs: data/market.db under its WorkingDirectory, owned by
# its User and Group. When the release's collector runs elsewhere than the
# installed one, the deploy stops the timers and services and moves market.db,
# with its WAL and shared-memory files, under the new owner before installing
# the units; a rollback moves it back the same way. Once it is in place, a
# later deploy moves nothing.
#
# Every long-running service the release ships (its flip-* units that are not
# oneshot) restarts before the health check, and any that fails to restart
# rolls the release back. flip-web restarts last, once the release's binary
# says it would serve the restarted scorer's generation, and a scorer that
# publishes none in time rolls the release back too. Removing such a service,
# forward or in a rollback, stops and disables it first.
#
# The publishing backup runs before anything changes, so the newest backup
# always predates any schema upgrade the new binary makes. A release that
# fails its health check is rolled back only while the journal's schema
# version is unchanged: an older binary refuses an upgraded journal, so
# rolling back across an upgrade would trade one outage for another. The
# FLIP_DEPLOY_* overrides exist for deploy-release.test.sh; the unit passes
# none.
set -euo pipefail

RELEASES="${FLIP_DEPLOY_RELEASES:-/opt/flip-releases}"
CURRENT="${FLIP_DEPLOY_CURRENT:-/opt/flip}"
LOCK="${FLIP_DEPLOY_LOCK:-/run/flip-deploy.lock}"
WEB_ENV="${FLIP_DEPLOY_WEB_ENV:-/etc/flip/web.env}"
JOURNAL="${FLIP_DEPLOY_JOURNAL:-/var/lib/flip/data/journal.db}"
CADDY="${FLIP_DEPLOY_CADDY:-/usr/local/bin/caddy}"
CADDY_ENV="${FLIP_DEPLOY_CADDY_ENV:-/etc/caddy/caddy.env}"
CADDYFILE="${FLIP_DEPLOY_CADDYFILE:-/etc/caddy/Caddyfile}"
UNIT_DIR="${FLIP_DEPLOY_UNIT_DIR:-/etc/systemd/system}"
SYSUSERS_DIR="${FLIP_DEPLOY_SYSUSERS_DIR:-/etc/sysusers.d}"
TMPFILES_DIR="${FLIP_DEPLOY_TMPFILES_DIR:-/etc/tmpfiles.d}"
# Prefixes the paths units name, so the tests can root them in a scratch host.
UNIT_ROOT="${FLIP_DEPLOY_UNIT_ROOT:-}"
# flip web loads the scorer's last generation at startup, and the scorer runs a
# cycle at startup, so a 503 this long after a restart is a real failure
# rather than a market that has not loaded yet: even a host's first scorer
# finishes its first cycle well inside it.
HEALTH_TIMEOUT="${FLIP_DEPLOY_HEALTH_TIMEOUT:-180}"
HEALTH_INTERVAL="${FLIP_DEPLOY_HEALTH_INTERVAL:-5}"
# How long the restarted scorer has to publish a generation the release's flip
# web can serve, when the one already published will not do. A cycle under
# load takes at most about 165 s (flip-scorer.service, CPUWeight).
GENERATION_TIMEOUT="${FLIP_DEPLOY_GENERATION_TIMEOUT:-180}"

UPLOAD=""
STAGING=""
NEXT_LINK=""
OWN_LOCK=0
TIMERS_STOPPED=0
COLLECT_TIMER_WAS_ACTIVE=0
BACKUP_TIMER_WAS_ACTIVE=0
REMOVED_UNITS=()
REMOVED_UNIT_ACTIVE=()
REMOVED_UNIT_ENABLED=()
RESTART_FAILED=""
WEB_STOPPED=0
MARKET_FROM=""
MARKET_TO=""
MARKET_OWNER=""
PARTIAL_MARKET_FROM=""
PARTIAL_MARKET_TO=""
REPLACED_GENERATION_DIR=""

log() { printf 'deploy: %s\n' "$*"; }
fail() {
  printf 'deploy: %s\n' "$*" >&2
  exit 1
}

cleanup() {
  local status=$?
  if [[ $TIMERS_STOPPED -eq 1 ]]; then
    if [[ $COLLECT_TIMER_WAS_ACTIVE -eq 1 ]]; then
      if ! systemctl start flip-collect.timer; then
        log "could not restore flip-collect.timer"
        status=1
      fi
    fi
    if [[ $BACKUP_TIMER_WAS_ACTIVE -eq 1 ]]; then
      if ! systemctl start flip-backup.timer; then
        log "could not restore flip-backup.timer"
        status=1
      fi
    fi
  fi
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

# "none" when there is no journal yet. Read-only, so it never takes a lock
# the running flip web would wait on.
schema_version() {
  if [[ ! -e "$JOURNAL" ]]; then
    printf 'none'
    return
  fi
  local version
  version="$(sqlite3 -readonly "$JOURNAL" 'PRAGMA user_version;')" || return 1
  [[ "$version" =~ ^[0-9]+$ ]] || return 1
  printf '%s' "$version"
}

# Asks local Caddy under the canonical name, so the check covers Caddy and
# flip web without depending on the host reaching its own public address.
# Returns non-zero once the deadline passes; the caller decides what follows.
wait_healthy() {
  local host="$1" code remaining probe_timeout deadline=$((SECONDS + HEALTH_TIMEOUT))
  while :; do
    remaining=$((deadline - SECONDS))
    if ((remaining <= 0)); then
      log "/health did not answer 200 within ${HEALTH_TIMEOUT}s (last: ${code:-none})"
      return 1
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

# Prints the Caddy release pinned in the release's validate-caddy.sh, the one
# place the repository names it.
pinned_caddy_version() {
  sed -n 's/^CADDY_VERSION=//p' "$1/validate-caddy.sh" | head -n 1
}

# `caddy validate` provisions every module, so it opens the access log and
# touches Caddy's storage. Pointing both at a scratch directory keeps a root
# validation from creating a root-owned log the caddy user cannot append to.
# The host's settings come from caddy.env, read the way systemd reads it for
# caddy.service: KEY=VALUE lines, optionally quoted.
validate_caddyfile() {
  local caddyfile="$1" scratch status=0
  [[ -r "$CADDY_ENV" ]] || { log "cannot read $CADDY_ENV"; return 1; }
  scratch="$(mktemp -d)"
  (
    local line key value pattern='^[[:space:]]*([A-Za-z_][A-Za-z0-9_]*)=(.*)$'
    while IFS= read -r line || [[ -n "$line" ]]; do
      [[ "$line" =~ $pattern ]] || continue
      key="${BASH_REMATCH[1]}"
      value="${BASH_REMATCH[2]}"
      case "$value" in
      \"*\" | \'*\') value="${value:1:${#value}-2}" ;;
      esac
      export "$key=$value"
    done < "$CADDY_ENV"
    export FLIP_ACCESS_LOG="$scratch/access.log"
    export HOME="$scratch" XDG_DATA_HOME="$scratch" XDG_CONFIG_HOME="$scratch"
    "$CADDY" validate --config "$caddyfile" --adapter caddyfile
  ) || status=$?
  rm -rf "$scratch"
  return "$status"
}

# Everything that can be checked without touching the host. Any failure stops
# the deploy before the backup, so a bad Caddyfile or unit never reaches it.
preflight() {
  local dir="$1" pinned installed
  pinned="$(pinned_caddy_version "$dir")"
  [[ -n "$pinned" ]] || fail "the release's deploy/validate-caddy.sh pins no CADDY_VERSION"
  installed="$("$CADDY" version 2>/dev/null | awk 'NR == 1 { print $1 }' || true)"
  installed="${installed#v}"
  [[ -n "$installed" ]] || fail "cannot read the installed Caddy version from $CADDY"
  [[ "$installed" == "$pinned" ]] ||
    fail "installed Caddy $installed differs from the pinned release $pinned; upgrade Caddy by hand first (docs/deployment.md, Planned maintenance). The host is unchanged"
  validate_caddyfile "$dir/Caddyfile" ||
    fail "the release's Caddyfile does not validate with Caddy $installed and $CADDY_ENV; the host is unchanged"
  systemd-analyze --recursive-errors=no verify "$dir"/systemd/*.service "$dir"/systemd/*.timer ||
    fail "the release's systemd units do not verify; the host is unchanged"
}

# Copies SRC over DST through a temporary name in DST's directory, so a reader
# never sees half a file.
place_file() {
  local src="$1" dst="$2" tmp="$2.flip-deploy.$$"
  cp "$src" "$tmp" && chmod 0644 "$tmp" && mv -f "$tmp" "$dst" || {
    rm -f "$tmp"
    return 1
  }
}

# Keep the host's configuration for a predecessor that predates release-bound
# deploy files. Recording it in that release also makes manual recovery possible.
snapshot_legacy_host_files() {
  local previous="$1" target="$2" scratch file name
  scratch="$(mktemp -d "$RELEASES/$previous/.deploy-snapshot.XXXXXX")" || return 1
  mkdir "$scratch/systemd" || { rm -rf "$scratch"; return 1; }
  cp -p "$CADDYFILE" "$scratch/Caddyfile" &&
    cp "$target/validate-caddy.sh" "$scratch/validate-caddy.sh" || {
      rm -rf "$scratch"
      return 1
    }
  for file in "$UNIT_DIR"/flip-*.service "$UNIT_DIR"/flip-*.timer "$UNIT_DIR"/caddy.service \
    "$target"/systemd/*.service "$target"/systemd/*.timer; do
    name="$(basename "$file")"
    [[ -f "$UNIT_DIR/$name" ]] || continue
    cp -p "$UNIT_DIR/$name" "$scratch/systemd/$name" || {
      rm -rf "$scratch"
      return 1
    }
  done
  mv "$scratch" "$RELEASES/$previous/deploy" || { rm -rf "$scratch"; return 1; }
  log "recorded the host's units and Caddyfile in $previous"
}

# The release's long-running services: its flip-* units that are not oneshot.
# Caddy is reloaded, never restarted, by a deploy. A release that recorded no
# units predates any service but flip-web.
long_running_services() {
  local dir="$1" file
  if [[ ! -d "$dir/systemd" ]]; then
    printf 'flip-web.service\n'
    return
  fi
  for file in "$dir"/systemd/flip-*.service; do
    [[ -f "$file" ]] || continue
    grep -Eq '^[[:space:]]*Type[[:space:]]*=[[:space:]]*oneshot[[:space:]]*$' "$file" && continue
    basename "$file"
  done
}

# Restarts the long-running services DIR ships, stopping at the first that
# fails; RESTART_FAILED names it for the caller's message. WHICH is "market"
# for every one but flip-web, "web" for flip-web alone, and all of them when
# empty.
restart_services() {
  local dir="$1" which="${2:-}" name
  RESTART_FAILED=""
  for name in $(long_running_services "$dir"); do
    case "$which:$name" in
    market:flip-web.service) continue ;;
    web:flip-web.service | market:* | :*) ;;
    *) continue ;;
    esac
    if ! systemctl restart "$name"; then
      RESTART_FAILED="${name%.service}"
      return 1
    fi
  done
}

# Reconcile the names owned by the selected and displaced releases. Removing a
# name from a release removes its host file as surely as changing its contents.
install_host_files() {
  local src="$1" displaced="${2:-}" file name state enabled units_changed=0 caddyfile_changed=0 status=0
  local -a new_services=()
  local services
  services=$'\n'"$(long_running_services "$src")"$'\n'
  if [[ -n "$displaced" && -d "$displaced/systemd" ]]; then
    for file in "$displaced"/systemd/*.service "$displaced"/systemd/*.timer; do
      [[ -f "$file" ]] || continue
      name="$(basename "$file")"
      [[ -e "$src/systemd/$name" || ! -e "$UNIT_DIR/$name" ]] && continue
      log "removing $name"
      if [[ "$name" == *.timer ]]; then
        state="$(systemctl is-active "$name" 2>/dev/null || true)"
        enabled="$(systemctl is-enabled "$name" 2>/dev/null || true)"
        case "$state" in active|inactive|failed) ;; *) status=1; continue ;; esac
        case "$enabled" in enabled|disabled) ;; *) status=1; continue ;; esac
        log "$name was $state and $enabled before removal"
        REMOVED_UNITS+=("$name")
        REMOVED_UNIT_ACTIVE+=("$state")
        REMOVED_UNIT_ENABLED+=("$enabled")
        if [[ "$state" == active ]] && ! systemctl stop "$name"; then status=1; continue; fi
        if [[ "$enabled" == enabled ]] && ! systemctl disable "$name"; then status=1; continue; fi
      elif [[ $'\n'"$(long_running_services "$displaced")"$'\n' == *$'\n'"$name"$'\n'* ]]; then
        # A service may be mid-restart rather than settled, so it is stopped
        # and disabled whatever its state. Only its enablement is recorded:
        # a rollback restarts the services it ships anyway.
        enabled="$(systemctl is-enabled "$name" 2>/dev/null || true)"
        log "$name was $enabled before removal"
        REMOVED_UNITS+=("$name")
        REMOVED_UNIT_ACTIVE+=("")
        REMOVED_UNIT_ENABLED+=("$enabled")
        systemctl stop "$name" || { status=1; continue; }
        systemctl disable "$name" || { status=1; continue; }
      fi
      if rm -f "$UNIT_DIR/$name"; then units_changed=1; else status=1; fi
    done
  fi
  for file in "$src"/systemd/*.service "$src"/systemd/*.timer; do
    [[ -e "$file" ]] || continue
    name="$(basename "$file")"
    cmp -s "$file" "$UNIT_DIR/$name" && continue
    log "installing $name"
    # Only a service new to the host is enabled; an installed unit keeps
    # whatever enablement the operator gave it.
    # A service a failed release removed is re-enabled by restore_removed_units.
    if [[ ! -e "$UNIT_DIR/$name" && "$services" == *$'\n'"$name"$'\n'* &&
      " ${REMOVED_UNITS[*]-} " != *" $name "* ]]; then
      new_services+=("$name")
    fi
    if place_file "$file" "$UNIT_DIR/$name"; then units_changed=1; else status=1; fi
  done
  if ! cmp -s "$src/Caddyfile" "$CADDYFILE"; then
    log "installing $CADDYFILE"
    if place_file "$src/Caddyfile" "$CADDYFILE"; then caddyfile_changed=1; else status=1; fi
  fi
  if [[ $units_changed -eq 1 ]]; then
    systemctl daemon-reload || status=1
  fi
  for name in ${new_services[@]+"${new_services[@]}"}; do
    [[ -e "$UNIT_DIR/$name" ]] || continue
    systemctl enable "$name" || status=1
  done
  if [[ $caddyfile_changed -eq 1 ]]; then
    systemctl reload caddy.service || status=1
  fi
  return "$status"
}

# Puts back the run state of the first COUNT removed units: the ones the failed
# release removed, not the ones its rollback removes.
restore_removed_units() {
  local count="$1" i name status=0
  for ((i=0; i<count; i++)); do
    name="${REMOVED_UNITS[i]}"
    [[ -e "$UNIT_DIR/$name" ]] || { status=1; continue; }
    if [[ "${REMOVED_UNIT_ENABLED[i]}" == enabled ]]; then
      systemctl enable "$name" || status=1
    fi
    if [[ "${REMOVED_UNIT_ACTIVE[i]}" == active ]]; then
      systemctl start "$name" || status=1
    fi
  done
  return "$status"
}

# The release's user and directory declarations, reconciled with the host like
# its units and then applied. systemd-sysusers leaves an existing user alone
# and systemd-tmpfiles corrects a directory's mode and owner, so both run on
# every deploy, not only when a file changed. Users come first: the
# directories name them. A rollback removes a declaration the previous release
# lacks but keeps the users and directories it made; that release's units name
# none of them.
install_declarations() {
  local src="$1" displaced="${2:-}" kind dir file name status=0
  local -a sysusers=() tmpfiles=()
  for kind in sysusers.d tmpfiles.d; do
    dir="$SYSUSERS_DIR"
    [[ "$kind" == tmpfiles.d ]] && dir="$TMPFILES_DIR"
    if [[ -n "$displaced" ]]; then
      for file in "$displaced/$kind"/*.conf; do
        [[ -f "$file" ]] || continue
        name="$(basename "$file")"
        [[ -e "$src/$kind/$name" || ! -e "$dir/$name" ]] && continue
        log "removing $dir/$name"
        rm -f "$dir/$name" || status=1
      done
    fi
    for file in "$src/$kind"/*.conf; do
      [[ -f "$file" ]] || continue
      name="$(basename "$file")"
      if ! cmp -s "$file" "$dir/$name"; then
        log "installing $dir/$name"
        { mkdir -p "$dir" && place_file "$file" "$dir/$name"; } || return 1
      fi
      if [[ "$kind" == sysusers.d ]]; then sysusers+=("$dir/$name"); else tmpfiles+=("$dir/$name"); fi
    done
  done
  if [[ ${#sysusers[@]} -gt 0 ]]; then
    systemd-sysusers "${sysusers[@]}" || return 1
  fi
  if [[ ${#tmpfiles[@]} -gt 0 ]]; then
    systemd-tmpfiles --create "${tmpfiles[@]}" || return 1
  fi
  return "$status"
}

# The last value UNIT gives KEY, the one systemd uses.
unit_setting() {
  sed -n "s/^[[:space:]]*$2[[:space:]]*=[[:space:]]*//p" "$1" | tail -n 1 | sed 's/[[:space:]]*$//'
}

# The last value UNIT's Environment= lines give VAR. The shipped units set one
# unquoted variable per line.
unit_environment() {
  sed -n "s/^[[:space:]]*Environment[[:space:]]*=[[:space:]]*$2=//p" "$1" | tail -n 1 | sed 's/[[:space:]]*$//'
}

# EnvironmentFile entries override Environment entries in systemd, regardless
# of their order in the unit. Read values as data, never as shell code. The
# shipped web unit has one required file; the loop also honors later files.
effective_unit_environment() {
  local unit="$1" key="$2" value file line raw optional pattern='^[[:space:]]*([A-Za-z_][A-Za-z0-9_]*)=(.*)$'
  value="$(unit_environment "$unit" "$key")"
  while IFS= read -r file; do
    [[ -n "$file" ]] || continue
    optional=0
    if [[ "$file" == -* ]]; then optional=1; file="${file#-}"; fi
    [[ "$file" == /etc/flip/web.env ]] && file="$WEB_ENV"
    if [[ ! -r "$file" ]]; then
      [[ $optional -eq 1 && ! -e "$file" ]] && continue
      log "cannot read $file named by $unit" >&2
      return 1
    fi
    while IFS= read -r line || [[ -n "$line" ]]; do
      [[ "$line" =~ $pattern ]] || continue
      [[ "${BASH_REMATCH[1]}" == "$key" ]] || continue
      raw="${BASH_REMATCH[2]}"
      case "$raw" in
      \"*\" | \'*\') raw="${raw:1:${#raw}-2}" ;;
      esac
      value="$raw"
    done < "$file"
  done < <(sed -n 's/^[[:space:]]*EnvironmentFile[[:space:]]*=[[:space:]]*//p' "$unit")
  printf '%s' "$value"
}

# The scorer and web get their generation directory from their installed
# units at process start. Give this deploy attempt a fresh directory before
# either process starts, including a retry of the same commit. The old web's
# already-captured path continues to refer to its previous generation.
isolate_generation_directory() {
  local dir="$1" commit="$2" base unit path="$commit.$$.$RANDOM" scorer_dir=""
  for unit in flip-scorer.service flip-web.service; do
    [[ -f "$dir/systemd/$unit" ]] || continue
    base="$(unit_environment "$dir/systemd/$unit" FLIP_GENERATION_DIR)"
    [[ "$base" == /* && "$base" != */ ]] || { log "$unit has no absolute FLIP_GENERATION_DIR"; return 1; }
    [[ "$unit" == flip-scorer.service ]] && scorer_dir="$base/$path"
    sed "s|^Environment=FLIP_GENERATION_DIR=.*|Environment=FLIP_GENERATION_DIR=$base/$path|" \
      "$dir/systemd/$unit" > "$dir/systemd/$unit.tmp" || return 1
    mv "$dir/systemd/$unit.tmp" "$dir/systemd/$unit" || return 1
  done
  [[ -z "$scorer_dir" ]] || printf '%s\n' "$scorer_dir" > "$dir/.isolated-generation-dir"
}

# Remove only paths this deploy script recorded for RELEASE. Failed attempts
# retain their directories until a later health check succeeds.
remove_generation_path() {
  local release="$1" generation="$2" name="$(basename "$1")"
  [[ "$generation" =~ ^/.+/"$name"\.[0-9]+\.[0-9]+$ ]] || return 1
  rm -rf "$UNIT_ROOT$generation"
}

remove_retired_generations() {
  local release="$1" generation
  [[ -f "$release/.retired-generation-dirs" ]] || return 0
  while IFS= read -r generation || [[ -n "$generation" ]]; do
    remove_generation_path "$release" "$generation" || return 1
  done < "$release/.retired-generation-dirs"
  rm -f "$release/.retired-generation-dirs"
}

remove_isolated_generation() {
  local release="$1" generation
  remove_retired_generations "$release" || return 1
  [[ -f "$release/deploy/.isolated-generation-dir" ]] || return 0
  generation="$(cat "$release/deploy/.isolated-generation-dir")"
  remove_generation_path "$release" "$generation"
}

# Waits until RELEASE's own binary says a flip web started now would serve
# every tier from the generation its flip-web unit reads: `flip scorer ready`,
# run as that unit's user in its working directory with its
# FLIP_GENERATION_DIR. Only the release's reader knows whether a generation is
# in a format it can read, and a release that moves the directory starts it
# empty. Returns non-zero once the deadline passes, after logging why the last
# answer was no.
wait_servable_generation() {
  local release="$1" unit="$1/deploy/systemd/flip-web.service" user workdir dir scorer_dir answer
  local deadline=$((SECONDS + GENERATION_TIMEOUT))
  [[ -f "$release/deploy/systemd/flip-scorer.service" ]] || return 0
  user="$(unit_setting "$unit" User)"
  workdir="$(unit_setting "$unit" WorkingDirectory)"
  dir="$(effective_unit_environment "$unit" FLIP_GENERATION_DIR)" || return 1
  scorer_dir="$(effective_unit_environment "$release/deploy/systemd/flip-scorer.service" FLIP_GENERATION_DIR)" || return 1
  if [[ "$dir" != "$scorer_dir" ]]; then
    log "flip web would read $dir, but its scorer publishes in $scorer_dir"
    return 1
  fi
  while :; do
    if answer="$(cd "$UNIT_ROOT$workdir" &&
      runuser -u "${user:-flip}" -- env ${dir:+"FLIP_GENERATION_DIR=$dir"} "$release/bin/flip" scorer ready 2>&1)"; then
      log "$answer"
      return
    fi
    if ((SECONDS >= deadline)); then
      log "$answer"
      return 1
    fi
    sleep "$HEALTH_INTERVAL"
  done
}

# Prints "PATH OWNER" for the collector unit UNIT: data/market.db under its
# working directory, and its User:Group. The scorer runs beside it, so the
# collector, which every release ships, says where both expect market.db.
# Fails for a missing unit or one that names no working directory or user.
market_db() {
  local unit="$1" workdir user group
  [[ -f "$unit" ]] || return 1
  workdir="$(unit_setting "$unit" WorkingDirectory)"
  user="$(unit_setting "$unit" User)"
  group="$(unit_setting "$unit" Group)"
  [[ "$workdir" == /* && -n "$user" ]] || return 1
  printf '%s %s:%s\n' "$UNIT_ROOT$workdir/data/market.db" "$user" "${group:-$user}"
}

# A path change requires quiescence even when the old database is absent now:
# the running collector can create it before the stop completes.
market_db_path_changes() {
  local dir="$1" displaced="${2:-}" line target source
  line="$(market_db "$dir/systemd/flip-collect.service")" || return 1
  read -r target _ <<< "$line"
  if line="$(market_db "$UNIT_DIR/flip-collect.service")"; then
    read -r source _ <<< "$line"
    [[ "$source" != "$target" ]] && return 0
    [[ -e "$target" ]] && return 1
  fi
  [[ -n "$displaced" ]] || return 1
  line="$(market_db "$displaced/systemd/flip-collect.service")" || return 1
  read -r source _ <<< "$line"
  [[ "$source" != "$target" ]]
}

# Moves market.db, with its WAL and shared-memory files, to where DIR's
# collector runs and gives them its owner. Only while quiesced: a process
# with market.db open would keep writing the moved file under its old owner.
# The database moves first, so a WAL a failure leaves behind stays beside the
# copy a rollback moves back. An existing destination database or sidecar may
# belong to another SQLite database, so refuse before anything moves.
move_market_db() {
  local dir="$1" displaced="${2:-}" line target owner candidate source suffix
  MARKET_FROM="" MARKET_TO="" MARKET_OWNER=""
  line="$(market_db "$dir/systemd/flip-collect.service")" || return 1
  read -r target owner <<< "$line"
  for candidate in "$UNIT_DIR/flip-collect.service" ${displaced:+"$displaced/systemd/flip-collect.service"}; do
    line="$(market_db "$candidate")" || continue
    read -r source _ <<< "$line"
    if [[ "$source" == "$target" ]]; then
      [[ -e "$target" ]] && return 0
      continue
    fi
    [[ -e "$source" ]] || continue
    if [[ -e "$target" ]]; then
      log "both $source and $target exist; reconcile the databases before deploying"
      return 1
    fi
    MARKET_FROM="$source" MARKET_TO="$target" MARKET_OWNER="$owner"
    break
  done
  [[ -n "$MARKET_FROM" ]] || return 0
  for suffix in -wal -shm; do
    if [[ -e "$MARKET_TO$suffix" ]]; then
      # A failed move in this process can leave the database at the new path
      # and its unmoved sidecars at the old one. They were checked before that
      # move and belong to the database being returned by this rollback.
      if [[ "$MARKET_FROM" != "$PARTIAL_MARKET_TO" || "$MARKET_TO" != "$PARTIAL_MARKET_FROM" ]]; then
        log "$MARKET_TO$suffix exists; reconcile the destination sidecar before deploying"
        return 1
      fi
    fi
  done
  log "moving $MARKET_FROM with its WAL and shared-memory files to $MARKET_TO, owned by $MARKET_OWNER"
  for suffix in "" -wal -shm; do
    [[ -e "$MARKET_FROM$suffix" ]] || continue
    mv "$MARKET_FROM$suffix" "$MARKET_TO$suffix" || return 1
    if [[ -z "$suffix" ]]; then
      PARTIAL_MARKET_FROM="$MARKET_FROM" PARTIAL_MARKET_TO="$MARKET_TO"
    fi
    chown "$MARKET_OWNER" "$MARKET_TO$suffix" || return 1
  done
  PARTIAL_MARKET_FROM="" PARTIAL_MARKET_TO=""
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
    remove_isolated_generation "$dir" || return 1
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

# Stop timer activations first, then wait for every process that can run the
# new binary to exit before observing the final committed schema version.
quiesce_release() {
  local unit state
  # Capture both states before any stop, so cleanup restores only timers that
  # the deploy interrupted.
  for unit in flip-collect.timer flip-backup.timer; do
    state="$(systemctl is-active "$unit" 2>/dev/null || true)"
    case "$state" in
    active)
      if [[ "$unit" == flip-collect.timer ]]; then
        COLLECT_TIMER_WAS_ACTIVE=1
      else
        BACKUP_TIMER_WAS_ACTIVE=1
      fi
      ;;
    inactive|failed) ;;
    unknown) [[ ! -e "$UNIT_DIR/$unit" ]] || return 1 ;;
    *) return 1 ;;
    esac
  done
  TIMERS_STOPPED=1
  # A unit the host does not have runs nothing; a host before the scorer has
  # no flip-scorer.service.
  for unit in flip-collect.timer flip-backup.timer flip-scorer.service flip-web.service flip-collect.service flip-backup.service; do
    [[ -e "$UNIT_DIR/$unit" ]] || continue
    [[ "$unit" == flip-web.service ]] && WEB_STOPPED=1
    systemctl stop "$unit" || return 1
    state="$(systemctl is-active "$unit" 2>/dev/null || true)"
    case "$state" in
    inactive|failed) ;;
    *) return 1 ;;
    esac
  done
}

restore_host_files() {
  local previous="$1" failed="$2"
  if [[ ! -d "$RELEASES/$previous/deploy" ]]; then
    log "$previous has no recorded units or Caddyfile"
    return 1
  fi
  local status=0
  log "reinstalling the declarations, market.db location, units and Caddyfile $previous ran with"
  install_declarations "$RELEASES/$previous/deploy" "$RELEASES/$failed/deploy" || status=1
  if ! move_market_db "$RELEASES/$previous/deploy" "$RELEASES/$failed/deploy"; then
    log "could not move market.db back to where $previous's collector runs"
    status=1
  fi
  install_host_files "$RELEASES/$previous/deploy" "$RELEASES/$failed/deploy" || status=1
  return "$status"
}

fail_after_restarting_selected_release() {
  local commit="$1" message="$2"
  if ! restart_services "$RELEASES/$commit/deploy"; then
    fail "$message; could not restart $RESTART_FAILED on $commit after quiescence"
  fi
  fail "$message; restarted the services of $commit after quiescence"
}

# Called once the new release fails to restart or pass health, with the schema
# version read before it started. Always exits non-zero, so the bad commit
# fails its job even when the rollback succeeds. The rollback is tried once:
# a previous release that is also unhealthy points at the host, not the
# release, and another restart would only hide that.
roll_back() {
  local commit="$1" previous="$2" before="$3" host="$4" reason="$5" after restore_failed=0 removed
  if [[ -z "$previous" ]]; then
    fail "$commit $reason and there is no previous release to roll back to; the release symlink stays on $commit"
  fi
  quiesce_release ||
    fail "$commit $reason and the release services could not be stopped; the release symlink stays on $commit"
  after="$(schema_version)" ||
    fail_after_restarting_selected_release "$commit" "$commit $reason and the journal schema version cannot be read, so it is not rolled back; the release symlink stays on $commit. Check $JOURNAL before rolling back by hand (docs/deployment.md, Failed deploys)"
  if [[ "$after" != "$before" ]]; then
    fail_after_restarting_selected_release "$commit" "$commit $reason after moving the journal from schema version $before to $after; $previous would refuse it, so it is not rolled back and the release symlink stays on $commit. Restore the journal from the pre-upgrade copy $JOURNAL.v$before-pre-v$after-* or the backup this deploy took (docs/deployment.md, Failed deploys)"
  fi
  log "journal schema version $before unchanged; rolling back to $previous"
  swap_symlink "$RELEASES/$previous"
  removed=${#REMOVED_UNITS[@]}
  restore_host_files "$previous" "$commit" || restore_failed=1
  restore_removed_units "$removed" || restore_failed=1
  if ! restart_services "$RELEASES/$previous/deploy"; then
    if [[ $restore_failed -eq 1 ]]; then
      fail "$commit $reason; the rollback to $previous could not restore its declarations, market.db, units and Caddyfile and could not restart $RESTART_FAILED. The release symlink is on $previous (docs/deployment.md, Failed deploys)"
    fi
    fail "$commit $reason; the rollback to $previous could not restart $RESTART_FAILED. The release symlink is on $previous (docs/deployment.md, Failed deploys)"
  fi
  if ! wait_healthy "$host"; then
    if [[ $restore_failed -eq 1 ]]; then
      fail "$commit $reason; the rollback to $previous could not restore its declarations, market.db, units and Caddyfile; its services restarted but /health is unhealthy. The release symlink is on $previous (docs/deployment.md, Failed deploys)"
    fi
    fail "$commit $reason and the rollback to $previous is also unhealthy; not retrying. The release symlink is on $previous (docs/deployment.md, Failed deploys)"
  fi
  if [[ $restore_failed -eq 1 ]]; then
    fail "$commit $reason; the rollback to $previous could not restore its declarations, market.db, units and Caddyfile; its services restarted and /health is healthy. The release symlink is on $previous (docs/deployment.md, Failed deploys)"
  fi
  fail "$commit $reason; rolled back to $previous, which is healthy"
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
  [[ -f "$STAGING/deploy/Caddyfile" && -f "$STAGING/deploy/validate-caddy.sh" ]] ||
    fail "the release has no deploy/Caddyfile and deploy/validate-caddy.sh"
  compgen -G "$STAGING/deploy/systemd/*.service" >/dev/null ||
    fail "the release has no deploy/systemd units"
  printf '%s\n' "$previous" > "$STAGING/.previous-release"
  isolate_generation_directory "$STAGING/deploy" "$commit" ||
    fail "could not give the scorer and web isolated generation directories; the host is unchanged"
  chmod -R u=rwX,go=rX "$STAGING"

  log "checking the release's Caddyfile and units"
  preflight "$STAGING/deploy"

  log "taking the publishing journal backup"
  systemctl start flip-backup.service || fail "backup failed; the release symlink and flip-web are unchanged"

  # Read before the swap: the collector and backup timers run whatever
  # /opt/flip points at, so the new binary can upgrade the journal before
  # flip-web restarts.
  local schema_before
  schema_before="$(schema_version)" ||
    fail "cannot read the journal schema version from $JOURNAL; the release symlink and flip-web are unchanged"
  log "journal schema version before the deploy: $schema_before"

  if [[ -n "$previous" && ! -d "$RELEASES/$previous/deploy" ]]; then
    [[ "$serving" == "$previous" ]] ||
      fail "cannot record the host's files for $previous because $serving is serving; the host is unchanged"
    snapshot_legacy_host_files "$previous" "$STAGING/deploy" ||
      fail "could not record the host's units and Caddyfile for $previous; the host is unchanged"
  fi

  if [[ "$serving" == "$commit" ]]; then
    if [[ ! -f "$release/.previous-release" ]]; then
      mv "$STAGING/.previous-release" "$release/.previous-release"
    fi
    # Even a retry of the same commit needs a new generation directory. Keep
    # the old process's path intact while replacing only its next-start unit
    # files; its binary and web assets are already this commit's.
    if [[ -f "$release/deploy/.isolated-generation-dir" ]]; then
      REPLACED_GENERATION_DIR="$(cat "$release/deploy/.isolated-generation-dir")"
    fi
    if [[ -d "$release/deploy" ]]; then
      mv "$release/deploy" "$release/.deploy-before-retry.$$"
    fi
    if ! mv "$STAGING/deploy" "$release/deploy"; then
      [[ ! -d "$release/.deploy-before-retry.$$" ]] || mv "$release/.deploy-before-retry.$$" "$release/deploy"
      fail "could not install the retry's isolated units; the running web is unchanged"
    fi
    if [[ -n "$REPLACED_GENERATION_DIR" ]]; then
      printf '%s\n' "$REPLACED_GENERATION_DIR" >> "$release/.retired-generation-dirs"
    fi
    rm -rf "$release/.deploy-before-retry.$$"
    log "$commit is already the serving release; restarting it"
  else
    if [[ -e "$release" ]]; then
      log "replacing the retained release $commit"
      if [[ -f "$release/deploy/.isolated-generation-dir" ]]; then
        REPLACED_GENERATION_DIR="$(cat "$release/deploy/.isolated-generation-dir")"
      fi
      if [[ -f "$release/.retired-generation-dirs" ]]; then
        cp "$release/.retired-generation-dirs" "$STAGING/.retired-generation-dirs"
      fi
      rm -rf "$release"
    fi
    mv "$STAGING" "$release"
    STAGING=""
    if [[ -n "$REPLACED_GENERATION_DIR" ]]; then
      printf '%s\n' "$REPLACED_GENERATION_DIR" >> "$release/.retired-generation-dirs"
    fi
    swap_symlink "$release"
    log "release symlink now on $commit (previous: $previous)"
  fi

  local displaced="${previous:+$RELEASES/$previous/deploy}"
  # The users and directories exist before a unit names them, and market.db is
  # where the release's collector looks before its units are installed: a
  # timer firing the new collector first would start an empty one there.
  install_declarations "$release/deploy" "$displaced" ||
    roll_back "$commit" "$previous" "$schema_before" "$host" "could not apply its user and directory declarations"
  if market_db_path_changes "$release/deploy" "$displaced"; then
    log "stopping the timers and services to move market.db"
    quiesce_release ||
      roll_back "$commit" "$previous" "$schema_before" "$host" "could not stop the timers and services to move market.db"
  fi
  move_market_db "$release/deploy" "$displaced" ||
    roll_back "$commit" "$previous" "$schema_before" "$host" "could not move market.db"

  # Units land before the restart so each service starts under the release's own.
  install_host_files "$release/deploy" "$displaced" ||
    roll_back "$commit" "$previous" "$schema_before" "$host" "could not install its units and Caddyfile"
  # The scorer restarts first, and flip web only once the release's binary
  # would serve the scorer's generation, so the restarted flip web answers
  # Recommendations and Quotes at once. Until then the running flip web keeps
  # serving what it installed. A flip web the market.db move already stopped
  # starts at once instead: it serves nothing while it waits.
  if ! restart_services "$release/deploy" market; then
    roll_back "$commit" "$previous" "$schema_before" "$host" "could not restart $RESTART_FAILED"
  fi
  if [[ $WEB_STOPPED -eq 0 ]]; then
    log "waiting up to ${GENERATION_TIMEOUT}s for a generation $commit's flip web can serve"
    wait_servable_generation "$release" ||
      roll_back "$commit" "$previous" "$schema_before" "$host" "published no generation its flip web can serve within ${GENERATION_TIMEOUT}s"
  fi
  if ! restart_services "$release/deploy" web; then
    roll_back "$commit" "$previous" "$schema_before" "$host" "could not restart $RESTART_FAILED"
  fi
  log "restarted $(long_running_services "$release/deploy" | tr '\n' ' ' | sed 's/ $//'); waiting up to ${HEALTH_TIMEOUT}s for https://$host/health"
  wait_healthy "$host" || roll_back "$commit" "$previous" "$schema_before" "$host" "failed its health check"

  remove_retired_generations "$release" || fail "could not remove retired generation directories for $commit"
  prune "$commit" "$previous"
}

main "$@"
