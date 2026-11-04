#!/usr/bin/env bash
# Behavioural tests for run.sh. A systemctl stub on PATH keeps the backup
# units' states in files and records every call, and a stub harness records
# what it saw and the signals it got, so the tests see what run.sh does to the
# host's backup timer however the run ends.
#
# Run: bash e2e/tools/load/production/run.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/bin" "$WORK/units"
cat > "$WORK/bin/systemctl" <<'STUB'
#!/usr/bin/env bash
printf 'systemctl %s\n' "$*" >> "$CALLS"
case $1 in
is-active)
  state=$(cat "$UNITS/$2")
  echo "$state"
  [[ $state == active ]]
  ;;
stop) echo inactive > "$UNITS/$2" ;;
start) [[ ! -e "$UNITS/fail-start" ]] && echo active > "$UNITS/$2" ;;
esac
STUB
# GNU time's -v and -o. It hands the harness over by exec, since a script
# cannot run a child that traps the SIGINT its parent ignores, as GNU time does.
cat > "$WORK/bin/time" <<'STUB'
#!/usr/bin/env bash
[[ $1 == -v && $2 == -o ]] || exit 99
: > "$3"
shift 3
exec "$@"
STUB
chmod +x "$WORK/bin/systemctl" "$WORK/bin/time"
export PATH="$WORK/bin:$PATH" CALLS="$WORK/calls" UNITS="$WORK/units"

# The harness notes the timer's state as it starts and every signal it gets.
# HARNESS_EXIT is its exit status; with HARNESS_WAIT it waits for a signal and
# exits 130 a moment after the first, as the real one does after sign-out.
cat > "$WORK/load" <<'STUB'
#!/usr/bin/env bash
echo "timer $(cat "$UNITS/flip-backup.timer")" >> "$HARNESS"
echo "args $*" >> "$HARNESS"
if [[ -n ${HARNESS_WAIT:-} ]]; then
  got=0
  trap 'echo INT >> "$HARNESS"; got=1' INT
  trap 'echo TERM >> "$HARNESS"; got=1' TERM
  trap 'echo HUP >> "$HARNESS"; got=1' HUP
  touch "$HARNESS.ready"
  while [[ $got -eq 0 ]]; do sleep 0.1; done
  sleep 0.5
  exit 130
fi
exit "${HARNESS_EXIT:-0}"
STUB
chmod +x "$WORK/load"

failures=0
fail() { echo "FAIL: $*"; failures=$((failures + 1)); }

# fresh stages run.sh with the timer and the service in the given states.
fresh() {
  rm -rf "$WORK/stage" && mkdir -p "$WORK/stage/shim"
  cp "$SCRIPT_DIR/run.sh" "$WORK/load" "$WORK/stage/"
  printf 'FLIP_LOAD_ADMIN_EMAIL=a@example.com\n' > "$WORK/stage/admin.env"
  echo "$1" > "$WORK/units/flip-backup.timer"
  echo "$2" > "$WORK/units/flip-backup.service"
  rm -f "$WORK/units/fail-start" "$WORK/harness" "$WORK/harness.ready"
  : > "$CALLS"
  export HARNESS="$WORK/harness"
}
report="$WORK/stage/report.md"
run() { env "$@" bash "$WORK/stage/run.sh" "$report" -smoke >"$WORK/out" 2>&1; }
timer() { cat "$WORK/units/flip-backup.timer"; }
logged() { grep -q "$1" "$report.log" || fail "$2: no '$1' in the log: $(cat "$report.log")"; }

# A run stops the timer before the harness starts, passes its flags through,
# starts the timer again after, and logs both before the harness's exit.
fresh active inactive
run
[[ $? -eq 0 ]] || fail "run exited non-zero: $(cat "$WORK/out")"
grep -qx "timer inactive" "$HARNESS" || fail "harness started with the timer $(head -n 1 "$HARNESS")"
grep -q "^args .* -out $report -smoke$" "$HARNESS" || fail "harness args: $(grep ^args "$HARNESS")"
[[ $(timer) == active ]] || fail "timer $(timer) after the run, want active"
logged "stopped flip-backup.timer" "success"
logged "started flip-backup.timer" "success"
[[ $(tail -n 1 "$report.log") == "EXIT 0" ]] || fail "last log line $(tail -n 1 "$report.log"), want EXIT 0"

# A failed harness still gets the timer back, and its status is the run's.
fresh active inactive
run HARNESS_EXIT=3
[[ $? -eq 3 ]] || fail "failed harness: run exited $?, want 3"
[[ $(timer) == active ]] || fail "timer $(timer) after a failed harness, want active"
[[ $(tail -n 1 "$report.log") == "EXIT 3" ]] || fail "failed harness: last log line $(tail -n 1 "$report.log")"

# A timer that was already stopped stays stopped.
fresh inactive inactive
run
grep -qx "timer inactive" "$HARNESS" || fail "harness did not run with the timer already stopped"
[[ $(timer) == inactive ]] || fail "timer $(timer) after a run that found it stopped"
grep -q "start flip-backup.timer" "$CALLS" && fail "a stopped timer was started"
logged "already inactive; leaving it stopped" "stopped timer"

# A backup under way refuses the run, with the timer as it was.
for state in active activating; do
  fresh active "$state"
  run
  [[ $? -ne 0 ]] || fail "run started with flip-backup.service $state"
  [[ ! -e $HARNESS ]] || fail "harness ran with flip-backup.service $state"
  [[ $(timer) == active ]] || fail "timer $(timer) after refusing a $state backup, want active"
  logged "flip-backup.service is $state" "busy service"
  [[ $(tail -n 1 "$report.log") == "EXIT 1" ]] || fail "busy service: last log line $(tail -n 1 "$report.log")"
done

# A timer that will not start again fails the run loudly.
fresh active inactive
touch "$WORK/units/fail-start"
run
[[ $? -ne 0 ]] || fail "run succeeded without restarting the timer"
logged "could not start flip-backup.timer" "failed restart"

# A signal to run.sh alone (a terminal's Ctrl-C, tmux closing the window, a
# kill) reaches the harness once, as SIGINT so it signs its Accounts out; the
# timer comes back only after the harness has exited.
for sig in INT TERM HUP; do
  fresh active inactive
  # Job control, so the backgrounded run.sh does not start with SIGINT ignored.
  set -m
  HARNESS_WAIT=1 bash "$WORK/stage/run.sh" "$report" >"$WORK/out" 2>&1 &
  pid=$!
  set +m
  for _ in $(seq 100); do [[ -e $HARNESS.ready ]] && break; sleep 0.1; done
  [[ -e $HARNESS.ready ]] || fail "$sig: harness never started: $(cat "$WORK/out")"
  kill -s "$sig" "$pid"
  sleep 0.2
  [[ $(timer) == inactive ]] || fail "$sig: timer restarted before the harness exited"
  wait "$pid"
  status=$?
  [[ $status -eq 130 ]] || fail "$sig: run exited $status, want the harness's 130"
  [[ $(grep -cx 'INT\|TERM\|HUP' "$HARNESS") -eq 1 ]] && grep -qx INT "$HARNESS" ||
    fail "$sig: harness got $(grep -x 'INT\|TERM\|HUP' "$HARNESS" | tr '\n' ' '), want one INT"
  [[ $(timer) == active ]] || fail "$sig: timer $(timer) after the run, want active"
  logged "started flip-backup.timer" "$sig"
  [[ $(tail -n 1 "$report.log") == "EXIT 130" ]] || fail "$sig: last log line $(tail -n 1 "$report.log")"
done

if [[ $failures -gt 0 ]]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "ok"
