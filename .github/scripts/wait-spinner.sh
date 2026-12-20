#!/usr/bin/env bash
# Sleeps for a while, and on a terminal shows that it is doing so.
#
# usage: wait-spinner.sh <seconds> <label>
#
# ticket-afk.sh waits out usage limits for hours, unattended but often watched.
# On a terminal this redraws ONE line in place: spinner, label, time left, and
# the clock time the wait ends. Anywhere else (a pipe, a file, TERM=dumb) it is
# a silent sleep: an animation written to a log is a pile of carriage returns,
# and the driver's banner already records the wait there.
#
# Two things keep it from leaving a mess behind. The cursor is hidden while it
# draws, so it is restored from an EXIT trap, which bash also runs when ^C or a
# SIGTERM kills it; deliberately no INT/TERM trap, because a script that traps
# INT and then exits normally is not seen by its parent as having died of SIGINT,
# and the driver would carry on past the operator's ^C. And if the driver itself
# is killed, nothing signals this process, so it checks its parent is still there
# each frame rather than animate an abandoned terminal until the wait runs out.
set -uo pipefail

total="${1:-}"
label="${2:-waiting}"
if [[ ! "$total" =~ ^[0-9]+$ ]]; then
  echo "usage: wait-spinner.sh <seconds> <label>" >&2
  exit 2
fi
# "08" is a valid duration and an invalid octal literal.
total=$((10#$total))

if [[ ! -t 1 || "${TERM:-dumb}" == dumb ]]; then
  exec sleep "$total"
fi

case "${LC_ALL:-${LC_CTYPE:-${LANG:-}}}" in
  *[Uu][Tt][Ff]-8*|*[Uu][Tt][Ff]8*) frames=(⠋ ⠙ ⠹ ⠸ ⠼ ⠴ ⠦ ⠧ ⠇ ⠏) ;;
  *)                                 frames=('-' '\' '|' '/') ;;
esac

# `date -d @N` is GNU, `date -r N` is BSD; each fails on the other.
resume_epoch=$(( $(date +%s) + total ))
resume="$(date -d "@$resume_epoch" +%H:%M 2>/dev/null || date -r "$resume_epoch" +%H:%M 2>/dev/null || true)"

# The line is redrawn with \r, so one that wraps would leave a stripe of old
# frames behind it.
cols="$(tput cols 2>/dev/null || true)"
[[ "$cols" =~ ^[0-9]+$ && $cols -gt 20 ]] || cols=80

cyan=$'\033[36m'; reset=$'\033[0m'
[[ -n "${NO_COLOR:-}" ]] && { cyan=""; reset=""; }

duration() {
  local s="$1"
  if   [[ $s -ge 3600 ]]; then printf '%dh%02dm%02ds' $((s / 3600)) $((s % 3600 / 60)) $((s % 60))
  elif [[ $s -ge 60 ]];   then printf '%dm%02ds' $((s / 60)) $((s % 60))
  else                         printf '%ds' "$s"
  fi
}

parent=$PPID
trap 'printf "\r\033[K\033[?25h"' EXIT
printf '\033[?25l'

# Elapsed whole seconds from SECONDS, so time the machine spends asleep counts
# toward the wait. The loop runs until MORE than `total` have elapsed: a
# whole-second counter reads one tick early for up to a second, and a limit that
# resets at a given moment should not be retried just before it.
start=$SECONDS
frame=0
while :; do
  elapsed=$((SECONDS - start))
  [[ $elapsed -le $total ]] || break
  kill -0 "$parent" 2>/dev/null || break
  text="$label  $(duration $((total - elapsed))) left"
  [[ -n "$resume" ]] && text="$text, resumes ~$resume"
  printf '\r\033[K%s%s%s %s' "$cyan" "${frames[frame % ${#frames[@]}]}" "$reset" "${text:0:cols-3}"
  frame=$((frame + 1))
  sleep 0.1
done

# Temporary verification PR: scripts path filter (#752).
