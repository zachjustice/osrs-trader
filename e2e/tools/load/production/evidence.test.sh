#!/usr/bin/env bash
# Behavioural tests for evidence.sh. journalctl and sar stubs on PATH serve
# fixture logs and record their arguments, so the tests see what the script
# reports from a host's journal and which sar files and times it reads.
#
# Run: bash e2e/tools/load/production/evidence.test.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

mkdir -p "$WORK/bin" "$WORK/logs"
cat > "$WORK/bin/journalctl" <<'STUB'
#!/usr/bin/env bash
printf 'journalctl %s\n' "$*" >> "$CALLS"
case " $* " in
*" -u flip-web "*) f=web ;;
*" -u flip-scorer "*) f=scorer ;;
*" -u flip-deploy-* "*) f=deploy ;;
*" -k "*) f=kernel ;;
*) exit 9 ;;
esac
[[ -f $LOGS/$f ]] && cat "$LOGS/$f"
exit 0
STUB
cat > "$WORK/bin/sar" <<'STUB'
#!/usr/bin/env bash
printf 'sar %s\n' "$*" >> "$CALLS"
printf 'Linux banner\n\n%s row\n' "$1"
STUB
chmod +x "$WORK/bin/journalctl" "$WORK/bin/sar"
export PATH="$WORK/bin:$PATH" CALLS="$WORK/calls" LOGS="$WORK/logs" FLIP_EVIDENCE_SA_DIR=/sa

failures=0
fail() { echo "FAIL: $*"; failures=$((failures + 1)); }
run() { : > "$CALLS"; bash "$SCRIPT_DIR/evidence.sh" "$@" > "$WORK/out" 2>&1; }
has() { grep -qF -- "$1" "$WORK/out" || fail "$2: no '$1' in: $(cat "$WORK/out")"; }
lacks() { ! grep -qF -- "$1" "$WORK/out" || fail "$2: unexpected '$1' in: $(cat "$WORK/out")"; }
called() { grep -qF -- "$1" "$CALLS" || fail "$2: no call '$1' in: $(cat "$CALLS")"; }

j='ubuntu flip[42]: 2026/12/15'
cat > "$LOGS/web" <<EOF
2026-12-15T15:40:01+00:00 $j 15:40:01 flip web: slow request GET /api/tax-config status=200 total=300.0ms
2026-12-15T15:40:02+00:00 $j 15:40:02 journal: write lock held 1.5s by journal.(*Journal).Save (statements 1.2s, commit 300ms, committed; waited 0s to acquire)
2026-12-15T15:41:02+00:00 $j 15:41:02 journal: write lock held 1m2.5s by journal.(*Journal).Save (statements 1m2s, commit 500ms, rolled back; waited 2.25s to acquire)
2026-12-15T15:41:03+00:00 $j 15:41:03 flip web: notify: upstream 502 after 3 tries
2026-12-15T15:42:03+00:00 $j 15:42:03 flip web: notify: upstream 504 after 7 tries
EOF
cat > "$LOGS/scorer" <<EOF
2026-12-15T15:40:20+00:00 $j 15:40:20 flip scorer: market pass scored in 48.3s: score 48s
2026-12-15T15:40:21+00:00 $j 15:40:21 flip scorer: published generation 12: scored
EOF
printf '2026-12-15T15:50:00+00:00 ubuntu bash[9]: deploy: installed release abc\n' > "$LOGS/deploy"
printf '2026-12-15T15:51:00+00:00 ubuntu kernel: Out of memory: Killed process 42 (flip)\n' > "$LOGS/kernel"

# A window within one day reads every source for that window and sar's file
# for the day.
run "2026-12-15 15:23:30" "2026-12-15 16:09:30"
[[ $? -eq 0 ]] || fail "run exited non-zero: $(cat "$WORK/out")"
called "-u flip-web -o short-iso --since 2026-12-15 15:23:30 --until 2026-12-15 16:09:30" "journal window"
for flag in -u -W -r -b; do
  called "sar $flag -f /sa/sa15 -s 15:23:30 -e 16:09:30" "sar $flag"
  has "$flag row" "sar $flag output"
done
lacks "Linux banner" "sar banner"

# Write-lock holds total by holder, with Go durations in seconds.
has "count 2" "write-lock count"
has "journal.(*Journal).Save: 2 (1 rolled back), mean 32.00s, max held 62.50s, statements 62.00s, commit 0.50s, waited 2.25s" "write-lock summary"
has "15:40=1" "write locks per minute"
has "15:41=1" "write locks per minute"

# Lines the report already reads are left out; the rest count by shape.
has "2 flip web: notify: upstream N after N tries" "unexpected web line"
lacks "slow request" "slow requests"
lacks "market pass" "market pass"
lacks "published generation" "publications"
has "deploy: installed release abc" "deploys"
has "Killed process 42" "OOM kill"

# An empty window says so instead of printing nothing.
rm "$LOGS"/*
run "2026-12-15 15:23:30" "2026-12-15 16:09:30"
has "count 0" "no write locks"
[[ $(grep -cx none "$WORK/out") -eq 4 ]] || fail "empty log lines, deploys and OOM kills: $(cat "$WORK/out")"

# A window across midnight reads both days' sar files.
run "2026-12-15 23:40:00" "2026-12-16 00:25:00"
called "sar -u -f /sa/sa15 -s 23:40:00 -e 23:59:59" "first day"
called "sar -u -f /sa/sa16 -s 00:00:00 -e 00:25:00" "second day"

# Malformed times fail before reading anything.
for args in "2026-12-15T15:23:30Z|2026-12-15 16:09:30" "15:23:30|16:09:30"; do
  IFS='|' read -r a b <<<"$args"
  run "$a" "$b"
  [[ $? -eq 2 ]] || fail "'$a' '$b' did not exit 2"
  [[ ! -s $CALLS ]] || fail "'$a' '$b' read the host: $(cat "$CALLS")"
done
run "2026-12-15 15:23:30"
[[ $? -ne 0 ]] || fail "one argument succeeded"

if [[ $failures -gt 0 ]]; then
  echo "$failures failure(s)"
  exit 1
fi
echo "ok"
