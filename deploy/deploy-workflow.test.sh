#!/usr/bin/env bash
# Rehearses the workflow's SSH-disconnect cleanup without contacting a host.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

if ! awk '
  /^      - name: Set up Go$/ { setup = NR }
  /^      - name: Compare with the commit the host is running$/ { plan = NR }
  END { exit !(setup && plan && setup < plan) }
' "$repo/.github/workflows/deploy.yml"; then
  printf 'FAIL Go setup must precede the comparison step\n'
  exit 1
fi
printf 'ok   Go setup precedes the comparison step\n'

awk '
  /^      - name: Compare with the commit the host is running$/ { plan=1; next }
  plan && /^        run: \|$/ { script=1; next }
  script {
    if ($0 !~ /^          / && $0 != "") exit
    sub(/^          /, "")
    print
  }
' "$repo/.github/workflows/deploy.yml" > "$work/plan-step.sh"
[[ -s "$work/plan-step.sh" ]]

awk '
  /^      - name: Deploy$/ { deploy=1; next }
  deploy && /^        run: \|$/ { script=1; next }
  script {
    if ($0 !~ /^          / && $0 != "") exit
    sub(/^          /, "")
    print
  }
' "$repo/.github/workflows/deploy.yml" > "$work/deploy-step.sh"
[[ -s "$work/deploy-step.sh" ]]

mkdir -p "$work/bin"
cat > "$work/bin/ssh" <<'STUB'
#!/usr/bin/env bash
while [[ "$1" != "deploy@$DEPLOY_HOST" ]]; do shift; done
shift
# SSH joins remote arguments into one command for the host shell to parse.
remote_command="$*"
eval "set -- $remote_command"
case " $* " in
  *" readlink /opt/flip "*) printf '%s\n' "$PLAN_RELEASE" ;;
  *" mktemp -d /tmp/flip-deploy.XXXXXXXX ")
    mkdir -p "$HOST_UPLOAD"
    printf '%s\n' "$HOST_UPLOAD"
    ;;
  *" sudo -n systemd-run "*) exit 255 ;;
  *" systemctl is-active "*)
    n=$(( $(cat "$STATE_COUNT" 2>/dev/null || echo 0) + 1 ))
    echo "$n" > "$STATE_COUNT"
    set -- $UNIT_STATES
    state="${!#}"
    (( n <= $# )) && state="${!n}"
    printf '%s\n' "$state"
    [[ "$state" == active ]] && exit 0
    exit 4
    ;;
  *" pgrep -f "*)
    if [[ $# -ne 3 || "$3" != '[s]ystemd-run --unit=flip-deploy-1-1' ]]; then
      printf 'pgrep did not receive the matching pattern as one argument\n' >&2
      exit 2
    fi
    if [[ "${START_PENDING:-0}" == 1 && "$(cat "$STATE_COUNT")" -eq 1 ]]; then
      exit 0
    fi
    exit 1
    ;;
  *" journalctl "*) exit 0 ;;
  *" rm -rf "*)
    if [[ "${START_PENDING:-0}" == 1 && "$(cat "$STATE_COUNT")" -lt 3 ]]; then
      printf 'upload removed while systemd-run could still start the unit\n' >&2
      exit 1
    fi
    printf 'removed\n' >> "$REMOVALS"
    rm -rf "$HOST_UPLOAD"
    ;;
  *) printf 'unexpected ssh call: %s\n' "$*" >&2; exit 1 ;;
esac
STUB
cat > "$work/bin/scp" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
cat > "$work/bin/sleep" <<'STUB'
#!/usr/bin/env bash
exit 0
STUB
chmod +x "$work/bin/ssh" "$work/bin/scp" "$work/bin/sleep"

export PATH="$work/bin:$PATH"
export DEPLOY_SSH_KEY=test DEPLOY_HOST=example.test DEPLOY_HOST_KEY=test
export COMMIT=dddddddddddddddddddddddddddddddddddddddd
export GITHUB_RUN_ID=1 GITHUB_RUN_ATTEMPT=1
export RUNNER_TEMP="$work/runner"
mkdir -p "$RUNNER_TEMP"
: > "$RUNNER_TEMP/release.tar.gz"

# git diff reports 128 for an unknown comparison commit. The plan must fail,
# rather than writing skip=true as it does for the intentional exit 1.
export PLAN_RELEASE="$(git -C "$repo" rev-parse HEAD)"
export COMMIT="$(printf 'f%.0s' {1..40})"
export GITHUB_OUTPUT="$work/plan-output"
: > "$GITHUB_OUTPUT"
if (cd "$repo" && bash "$work/plan-step.sh") > "$work/plan-log" 2>&1; then
  printf 'FAIL invalid comparison commit: plan unexpectedly succeeded\n'
  exit 1
fi
if [[ -s "$GITHUB_OUTPUT" ]]; then
  printf 'FAIL invalid comparison commit: plan wrote %s\n' "$(tr '\n' ' ' < "$GITHUB_OUTPUT")"
  exit 1
fi
printf 'ok   invalid comparison commit: plan failed without skipping\n'

export COMMIT=dddddddddddddddddddddddddddddddddddddddd

check_disconnect() {
  local name="$1"
  export UNIT_STATES="$2"
  export HOST_UPLOAD="$work/flip-deploy.upload"
  export STATE_COUNT="$work/state-count"
  export REMOVALS="$work/removals"
  rm -f "$STATE_COUNT" "$REMOVALS"
  (cd "$repo" && bash "$work/deploy-step.sh") > "$work/output" 2>&1 && {
    printf 'FAIL %s: disconnected deploy unexpectedly succeeded\n' "$name"
    exit 1
  }
  [[ ! -e "$HOST_UPLOAD" ]] || { printf 'FAIL %s: upload retained\n' "$name"; exit 1; }
  [[ "$(wc -l < "$REMOVALS")" -eq 1 ]] || { printf 'FAIL %s: upload cleanup count\n' "$name"; exit 1; }
  printf 'ok   %s: uploaded directory removed\n' "$name"
}

check_disconnect 'disconnect before unit creation' unknown
check_disconnect 'disconnect while unit is active' 'active inactive'
export START_PENDING=1
check_disconnect 'unit appears after reconnect' 'unknown active inactive'
check_disconnect 'inactive while unit start is pending' 'inactive active inactive'
