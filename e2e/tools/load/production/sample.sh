#!/usr/bin/env bash
# Runs on the production host beside run.sh.
# Usage: sample.sh <file>
#
# Every 10 s while the harness runs, appends the harness's own memory and the
# host's swap and available memory. The harness shares the host it measures,
# so its footprint is part of the host's memory pressure.
out=$1
sleep 5
while pid=$(pgrep -xo load); do
  printf '%s load_rss_kib=%s load_anon_kib=%s swap_used_mib=%s mem_avail_mib=%s\n' "$(date -u +%FT%TZ)" \
    "$(awk '/^VmRSS/{print $2}' "/proc/$pid/status")" "$(awk '/^RssAnon/{print $2}' "/proc/$pid/status")" \
    "$(free -m | awk '/^Swap/{print $3}')" "$(free -m | awk '/^Mem/{print $7}')" >>"$out"
  sleep 10
done
