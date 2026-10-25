#!/usr/bin/env bash
# Behavioural tests for wait-spinner.sh, which has to be driven through a real
# pseudo-terminal: what matters is what a terminal is left showing -- one
# animated line, no scrolling, the cursor visible again however the wait ended --
# and none of that exists for a script whose stdout is a pipe.
#
# Run: bash .github/scripts/wait-spinner.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
SPINNER="$SCRIPT_DIR/wait-spinner.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

# Runs argv on a pty and prints {out, status, elapsed} as JSON. With
# --interrupt-after S it types ^C after S seconds, as an operator would. With
# --kill-parent-after S the spinner runs under a stand-in for the driver, which is
# SIGKILLed to orphan it; the JSON then says whether the spinner was still alive
# a moment later.
cat > "$WORK/pty_run.py" <<'PY'
import json, os, pty, select, signal, subprocess, sys, time

# A wedged run must fail the check, not hang the suite.
signal.alarm(60)

args = sys.argv[1:]
interrupt_after = kill_parent_after = None
while args and args[0].startswith("--"):
    flag, value = args[0], float(args[1])
    args = args[2:]
    if flag == "--interrupt-after":
        interrupt_after = value
    elif flag == "--kill-parent-after":
        kill_parent_after = value

if kill_parent_after is not None:
    inner = '"$@" & echo "SPINNER_PID=$!"; wait'
    # The outer shell outlives the kill. A pty hangs up its foreground group when
    # its session leader exits, which would end the orphan for the wrong reason.
    outer = 'bash -c "$0" driver "$@" & echo "DRIVER_PID=$!"; wait; sleep 10'
    args = ["bash", "-c", outer, inner] + args

pid, fd = pty.fork()
if pid == 0:
    os.execvp(args[0], args)

start = time.monotonic()
out = b""
eof = False
acted = False
killed_at = spinner_pid = driver_pid = survived = alive_before = None


def running(target):
    stat = subprocess.run(["ps", "-o", "stat=", "-p", str(target)],
                          capture_output=True, text=True).stdout.strip()
    # A zombie has exited; it is only waiting on a parent that never reaps.
    return bool(stat) and not stat.startswith("Z")


while True:
    if eof:
        time.sleep(0.05)
    elif select.select([fd], [], [], 0.05)[0]:
        try:
            chunk = os.read(fd, 4096)
        except OSError:
            chunk = b""
        if chunk:
            out += chunk
        else:
            eof = True
    now = time.monotonic() - start
    if interrupt_after is not None and not acted and now > interrupt_after:
        os.write(fd, b"\x03")
        acted = True
    if kill_parent_after is not None and not acted and now > kill_parent_after:
        text = out.decode(errors="replace")
        spinner_pid = int(text.split("SPINNER_PID=")[1].split()[0])
        driver_pid = int(text.split("DRIVER_PID=")[1].split()[0])
        alive_before = running(spinner_pid)
        os.kill(driver_pid, signal.SIGKILL)
        acted, killed_at = True, now
    if spinner_pid is not None and now > killed_at + 2.0:
        survived = running(spinner_pid)
        os.killpg(pid, signal.SIGKILL)
        break
    if eof and kill_parent_after is None:
        break

# Read to the end before reaping: a session leader cannot finish exiting until
# the output still queued on its terminal has been read.
while select.select([fd], [], [], 5)[0]:
    try:
        if not os.read(fd, 4096):
            break
    except OSError:
        break
try:
    _, status = os.waitpid(pid, 0)
except ChildProcessError:
    status = 0
print(json.dumps({"out": out.decode(errors="replace"), "status": status,
                  "elapsed": time.monotonic() - start, "survived": survived,
                  "alive_before": alive_before}))
PY

FAILURES=0
check() {
  local what="$1"; shift
  if "$@"; then
    printf 'ok   %s\n' "$what"
  else
    printf 'FAIL %s\n' "$what"
    FAILURES=$((FAILURES + 1))
  fi
}
# jq -e on the run's JSON: the filter must be truthy.
jq_ok() { local file="$1"; shift; jq -e --arg braille '[⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏]' "$@" "$file" > /dev/null; }

printf -- '--- on a terminal ---\n'
env LANG=en_US.UTF-8 LC_ALL=en_US.UTF-8 TERM=xterm \
  python3 "$WORK/pty_run.py" bash "$SPINNER" 2 "waiting out the usage limit" > "$WORK/tty.json"
check "it exits 0" jq_ok "$WORK/tty.json" '.status == 0'
check "it waits at least the requested time" jq_ok "$WORK/tty.json" '.elapsed >= 2'
check "it animates through several distinct frames" \
  jq_ok "$WORK/tty.json" '[.out | match($braille; "g").string] | unique | length >= 3'
check "it names what it is waiting for" \
  jq_ok "$WORK/tty.json" '.out | contains("waiting out the usage limit")'
check "it counts the time left down" \
  jq_ok "$WORK/tty.json" '.out | contains("2s left") and contains("1s left")'
check "it says when the wait ends" \
  jq_ok "$WORK/tty.json" '.out | test("resumes ~[0-9]{2}:[0-9]{2}")'
check "it redraws one line in place and never scrolls" \
  jq_ok "$WORK/tty.json" '(.out | contains("\r")) and (.out | contains("\n") | not)'
check "it hides the cursor once" \
  jq_ok "$WORK/tty.json" '[.out | match("\u001b\\[\\?25l"; "g")] | length == 1'
check "it leaves a clear line and a visible cursor" \
  jq_ok "$WORK/tty.json" '.out | endswith("\r\u001b[K\u001b[?25h")'

printf -- '--- without a UTF-8 locale ---\n'
env LANG=C LC_ALL=C TERM=xterm \
  python3 "$WORK/pty_run.py" bash "$SPINNER" 1 "waiting" > "$WORK/ascii.json"
check "it falls back to ASCII frames" \
  jq_ok "$WORK/ascii.json" '(.out | test($braille) | not) and (.out | test("[-\\\\|/](\u001b\\[0m)? waiting"))'

printf -- '--- NO_COLOR ---\n'
env LANG=en_US.UTF-8 TERM=xterm NO_COLOR=1 \
  python3 "$WORK/pty_run.py" bash "$SPINNER" 1 "waiting" > "$WORK/plain.json"
check "NO_COLOR draws no color codes" jq_ok "$WORK/plain.json" '(.out | contains("\u001b[3") | not) and (.out | contains("waiting"))'

printf -- '--- a duration with a leading zero ---\n'
env LANG=en_US.UTF-8 TERM=xterm \
  python3 "$WORK/pty_run.py" --interrupt-after 0.5 bash "$SPINNER" 08 "waiting" > "$WORK/octal.json"
check "08 seconds is eight, not an invalid octal number" \
  jq_ok "$WORK/octal.json" '.out | contains("8s left")'

printf -- '--- not on a terminal ---\n'
start=$SECONDS
plain="$(TERM=xterm bash "$SPINNER" 1 "waiting" 2>&1)"
check "it prints nothing a log would have to carry" test -z "$plain"
check "it still waits the requested time" test $((SECONDS - start)) -ge 1
plain="$(TERM=dumb bash "$SPINNER" 0 "waiting" 2>&1)"
check "a zero wait returns at once and silently" test -z "$plain"
check "a non-numeric duration is refused" bash -c '! bash "$1" soon "waiting" >/dev/null 2>&1' _ "$SPINNER"

printf -- '--- interrupted ---\n'
env LANG=en_US.UTF-8 TERM=xterm \
  python3 "$WORK/pty_run.py" --interrupt-after 0.6 bash "$SPINNER" 60 "waiting" > "$WORK/int.json"
check "^C ends the wait at once" jq_ok "$WORK/int.json" '.elapsed < 5'
check "it dies of the signal so a calling script stops too" \
  jq_ok "$WORK/int.json" '.status == 2'
check "the cursor is back and the line cleared after ^C" \
  jq_ok "$WORK/int.json" '.out | endswith("\r\u001b[K\u001b[?25h")'

printf -- '--- orphaned ---\n'
env LANG=en_US.UTF-8 TERM=xterm \
  python3 "$WORK/pty_run.py" --kill-parent-after 0.6 bash "$SPINNER" 60 "waiting" > "$WORK/orphan.json"
check "the spinner was running when its caller was killed" \
  jq_ok "$WORK/orphan.json" '.alive_before == true'
check "a spinner whose caller died stops instead of animating for hours" \
  jq_ok "$WORK/orphan.json" '.survived == false'

if [[ $FAILURES -ne 0 ]]; then
  printf '\nwait-spinner.sh: %s check(s) failed\n' "$FAILURES"
  exit 1
fi
printf '\nwait-spinner.sh: all checks passed\n'
