#!/usr/bin/env bash
# Behavioural tests for stage.sh. An ssh stub on PATH runs each remote command
# locally against a throwaway directory and records the host it was given, so
# the tests see the staged files and their modes as the host would. Stubs for
# curl and the host's pre-flight commands answer as a healthy host would,
# unless a test says otherwise.
#
# Run: bash e2e/tools/load/production/stage.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
STAGE="$SCRIPT_DIR/stage.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/bin"
cat > "$WORK/bin/ssh" <<'STUB'
#!/usr/bin/env bash
# The host is the first argument; the remote command is the last.
printf '%s\n' "$1" >> "$SSH_HOSTS"
exec bash -c "${@: -1}"
STUB
# /health answers HEALTH_CODE (default 200), as curl's -w '%{http_code}' prints it.
cat > "$WORK/bin/curl" <<'STUB'
#!/usr/bin/env bash
[[ " $* " == *" https://flip.zachjustice.dev/health "* ]] || exit 99
printf '%s' "${HEALTH_CODE:-200}"
STUB
# Only the release link is stubbed; anything else is the real readlink.
cat > "$WORK/bin/readlink" <<'STUB'
#!/usr/bin/env bash
[[ ${FAIL_PREFLIGHT_COMMAND:-} != readlink ]] || exit 88
[[ $* == "-f /opt/flip" ]] && { echo /opt/flip-releases/abc1234; exit; }
exec /usr/bin/readlink "$@"
STUB
cat > "$WORK/bin/systemctl" <<'STUB'
#!/usr/bin/env bash
[[ ${FAIL_PREFLIGHT_COMMAND:-} != systemctl ]] || exit 88
case $* in
"show -p MainPID --value flip-web.service") echo 1001 ;;
"show -p MainPID --value flip-scorer.service") echo 1002 ;;
*) exit 99 ;;
esac
STUB
cat > "$WORK/bin/free" <<'STUB'
#!/usr/bin/env bash
[[ ${FAIL_PREFLIGHT_COMMAND:-} != free ]] || exit 88
[[ $* == -m ]] || exit 99
echo "Mem:            957         601         111"
echo "Swap:          2047         312        1735"
STUB
cat > "$WORK/bin/journalctl" <<'STUB'
#!/usr/bin/env bash
[[ ${FAIL_PREFLIGHT_COMMAND:-} != journalctl ]] || exit 88
[[ $* == "-k -b -q --no-pager" ]] || exit 99
echo "Nov 01 00:10:00 host kernel: eth0: link up"
[[ ${NO_OOM_KILLS:-} == 1 ]] && exit
echo "Nov 01 00:12:00 host kernel: Out of memory: Killed process 4242 (flip) total-vm:1234kB"
STUB
chmod +x "$WORK/bin/"*
export PATH="$WORK/bin:$PATH"

# The web service's /etc/flip/web.env override takes precedence over the
# unit's Environment=GOMEMLIMIT=430MiB. The pre-flight must report this
# process environment, not the unit declaration.
mkdir -p "$WORK/proc/1001" "$WORK/proc/1002"
printf 'FLIP_ADDR=127.0.0.1:8080\0GOMEMLIMIT=400MiB\0' > "$WORK/proc/1001/environ"
printf 'GOMEMLIMIT=320MiB\0GOMAXPROCS=1\0' > "$WORK/proc/1002/environ"

printf 'binary' > "$WORK/load"
printf 'FLIP_LOAD_ADMIN_EMAIL=a@example.com\n' > "$WORK/admin.env"

failures=0
fail() { echo "FAIL: $*"; failures=$((failures + 1)); }
# GNU first: GNU stat -f succeeds with filesystem status, BSD stat rejects -c.
mode() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }

# stage runs stage.sh against a fresh host directory; extra env goes first.
stage() {
  rm -rf "$WORK/host" && mkdir "$WORK/host"
  : > "$WORK/hosts"
  env SSH_HOSTS="$WORK/hosts" FLIP_LOAD_ADMIN_ENV="$WORK/admin.env" \
    FLIP_LOAD_REMOTE_DIR="$WORK/host/flip-load" FLIP_LOAD_PROC_ROOT="$WORK/proc" \
    "$@" bash "$STAGE" "$WORK/load" >"$WORK/out" 2>&1
}

# Every file lands with the content it was given; the directory and the
# credentials are private, and the scripts are executable.
stage
[[ $? -eq 0 ]] || fail "staging exited non-zero: $(cat "$WORK/out")"
d="$WORK/host/flip-load"
cmp -s "$WORK/load" "$d/load" || fail "load binary differs"
cmp -s "$WORK/admin.env" "$d/admin.env" || fail "admin.env differs"
cmp -s "$SCRIPT_DIR/../../../testdata/wiki/meta.json" "$d/e2e/testdata/wiki/meta.json" || fail "meta.json differs"
for f in run.sh sample.sh shim/ssh; do
  cmp -s "$SCRIPT_DIR/$f" "$d/$f" || fail "$f differs"
done
[[ $(mode "$d") == 700 ]] || fail "directory mode $(mode "$d"), want 700"
[[ $(mode "$d/admin.env") == 600 ]] || fail "admin.env mode $(mode "$d/admin.env"), want 600"
for f in load run.sh sample.sh shim/ssh; do
  [[ $(mode "$d/$f") == 700 ]] || fail "$f mode $(mode "$d/$f"), want 700"
done
[[ $(sort -u "$WORK/hosts") == flipprod ]] || fail "hosts used: $(sort -u "$WORK/hosts" | tr '\n' ' '), want flipprod"

# Staging prints what the pre-flight compares: the release, each service's
# memory limit, the host's memory and the OOM kills since boot.
for want in "release: /opt/flip-releases/abc1234" "flip-web: GOMEMLIMIT=400MiB" "flip-scorer: GOMEMLIMIT=320MiB" \
  "Swap:          2047         312        1735" "OOM kills since boot: 1" "Killed process 4242 (flip)"; do
  grep -qF "$want" "$WORK/out" || fail "pre-flight output lacks '$want': $(cat "$WORK/out")"
done

# FLIP_LOAD_SSH_HOST replaces the alias for every call.
stage FLIP_LOAD_SSH_HOST=otherhost
[[ $(sort -u "$WORK/hosts") == otherhost ]] || fail "override hosts used: $(sort -u "$WORK/hosts" | tr '\n' ' ')"

# A directory left from an earlier run is not touched: staging stops before
# writing credentials into it.
rm -rf "$WORK/host" && mkdir -p "$WORK/host/flip-load"
: > "$WORK/hosts"
SSH_HOSTS="$WORK/hosts" FLIP_LOAD_ADMIN_ENV="$WORK/admin.env" FLIP_LOAD_REMOTE_DIR="$WORK/host/flip-load" FLIP_LOAD_PROC_ROOT="$WORK/proc" \
  bash "$STAGE" "$WORK/load" >"$WORK/out" 2>&1
[[ $? -ne 0 ]] || fail "staging over an existing directory succeeded"
[[ ! -e "$WORK/host/flip-load/admin.env" ]] || fail "admin.env written into an existing directory"
grep -q "already exists" "$WORK/out" || fail "no explanation for the existing directory: $(cat "$WORK/out")"

# A host whose /health does not answer 200 is not staged on, and the output
# says what it answered.
for code in 503 000; do
  stage HEALTH_CODE=$code
  [[ $? -ne 0 ]] || fail "staging succeeded with /health answering $code"
  [[ ! -e "$WORK/host/flip-load" ]] || fail "staged with /health answering $code"
  grep -q "answered $code" "$WORK/out" || fail "no explanation for /health $code: $(cat "$WORK/out")"
done

# A service without a memory limit says so, and a host without OOM kills
# reports none.
printf 'FLIP_ADDR=127.0.0.1:8080\0' > "$WORK/proc/1001/environ"
printf 'GOMAXPROCS=1\0' > "$WORK/proc/1002/environ"
stage NO_OOM_KILLS=1
[[ $? -eq 0 ]] || fail "staging without limits or kills exited non-zero: $(cat "$WORK/out")"
for want in "flip-web: GOMEMLIMIT unset" "flip-scorer: GOMEMLIMIT unset" "OOM kills since boot: 0"; do
  grep -qF "$want" "$WORK/out" || fail "pre-flight output lacks '$want': $(cat "$WORK/out")"
done

# A failed host inspection fails the remote pre-flight before it creates the
# staging directory. A successful journal query without kills above remains
# valid; this loop covers actual command failures instead.
for command in readlink systemctl free journalctl; do
  stage FAIL_PREFLIGHT_COMMAND="$command"
  [[ $? -ne 0 ]] || fail "staging succeeded when $command failed"
  [[ ! -e "$WORK/host/flip-load" ]] || fail "staging directory created when $command failed"
  grep -q "pre-flight" "$WORK/out" || fail "no pre-flight error when $command failed: $(cat "$WORK/out")"
done

# Missing credentials fail before the host is contacted.
stage FLIP_LOAD_ADMIN_ENV="$WORK/missing.env"
[[ $? -ne 0 ]] || fail "staging without credentials succeeded"
[[ ! -s "$WORK/hosts" ]] || fail "host contacted without credentials"

if [[ $failures -gt 0 ]]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "ok"
