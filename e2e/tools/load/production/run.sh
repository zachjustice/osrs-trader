#!/usr/bin/env bash
# Runs on the production host from the staged directory.
# Usage: run.sh <report.md> [load flags...]
#
# The shim stands in for ssh, so `-ssh root@localhost` runs the host-side
# measures here. Writes <report.md>.time, .stdout and .log, and appends
# "EXIT <status>" to .log so a waiter can tell the run has finished.
#
# The harness takes its own backup in the soak, so flip-backup.timer is
# stopped for the run: an hourly backup in another phase would load the host
# where the report does not expect one. The timer's earlier state comes back
# however the run ends, and both steps are logged in .log.
cd "$(dirname "${BASH_SOURCE[0]}")" || exit 1
dir=$PWD
export PATH=$dir/shim:$PATH
set -a; . ./admin.env; set +a
out=$1; shift
log=$out.log
: >"$log"

say() { printf 'run.sh: %s\n' "$*" | tee -a "$log" >&2; }

restore=0
finish() {
  local status=$?
  if [[ $restore -eq 1 ]]; then
    if systemctl start flip-backup.timer; then
      say "started flip-backup.timer"
    else
      say "could not start flip-backup.timer; start it by hand, or the host has no hourly backups"
      status=1
    fi
  fi
  echo "EXIT $status" >>"$log"
  exit "$status"
}
trap finish EXIT
# Before the harness starts, a signal ends the run; after, $! is the harness's
# process group, and the signal goes to it (below).
forward() {
  if [[ -n $! ]]; then kill -INT -- "-$!" 2>/dev/null; else exit "$1"; fi
}
trap 'forward 130' INT
trap 'forward 143' TERM
trap 'forward 129' HUP

state=$(systemctl is-active flip-backup.timer)
case $state in
active)
  restore=1
  systemctl stop flip-backup.timer || { say "could not stop flip-backup.timer"; exit 1; }
  say "stopped flip-backup.timer; it starts again when the run ends"
  ;;
inactive | failed) say "flip-backup.timer was already $state; leaving it stopped" ;;
*) say "flip-backup.timer is $state; refusing to start"; exit 1 ;;
esac

# Checked after the timer stops, so the timer cannot start a backup between
# the check and the harness. A oneshot backup reads "activating" while it runs.
state=$(systemctl is-active flip-backup.service)
case $state in
inactive | failed) ;;
*) say "flip-backup.service is $state; wait for the backup to finish"; exit 1 ;;
esac

# Job control gives the harness its own process group, so a terminal's Ctrl-C
# or tmux's SIGHUP reaches only this script, which passes one SIGINT on to the
# whole group: GNU time ignores it, and the harness signs its Accounts out
# before exiting. A second signal is a second Ctrl-C and skips the sign-out.
# `command` finds PATH's time, since bash's keyword has no -v.
set -m
command time -v -o "$out.time" ./load -url https://flip.zachjustice.dev -ssh root@localhost -root "$dir" -out "$out" "$@" \
  </dev/null >"$out.stdout" 2>>"$log" &
harness=$!
set +m
# A trapped signal interrupts wait before the harness has finished; once it
# has, wait still reports its status.
while kill -0 "$harness" 2>/dev/null; do wait "$harness"; done
wait "$harness"
exit
