#!/bin/bash
# The container side of run.sh, under cg.sh. Samples the host cgroup, runs
# the harness with run.sh's flags, applies HOST_CPU_MAX once the load starts
# and profiles flip web over the soak. Setup runs unthrottled: at
# production's speed its sign-ins and history uploads contend for the journal
# far longer than on the host, where the Test Accounts already exist.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
log=/out/load.log

# seconds converts a Go duration such as 1h5m0s.
seconds() {
  awk -v d="$1" 'BEGIN {
    while (match(d, /^[0-9.]+(h|ms|m|s)/)) {
      v = substr(d, 1, RLENGTH); n = v + 0; u = v; sub(/^[0-9.]+/, "", u)
      s += (u == "h") ? n * 3600 : (u == "m") ? n * 60 : (u == "ms") ? n / 1000 : n
      d = substr(d, RLENGTH + 1)
    }
    printf "%d", s
  }'
}

sar -u -r -W -b 10 > /out/sar.txt 2>&1 &
"$here/sample.sh" >> /out/samples.txt 2>&1 & # appends, so the line below survives
(
  until grep -q '^soak ' $log 2>/dev/null; do sleep 1; done
  started=$(date +%s)
  echo "$HOST_CPU_MAX" > /sys/fs/cgroup/host/cpu.max
  echo "inside.sh: host cpu.max $(cat /sys/fs/cgroup/host/cpu.max) from $(date -u +%T)" >> /out/samples.txt
  read -r from to < <(awk '$1 == "soak" { print $2, $4; exit }' $log)
  from=$(seconds "$from"); to=$(seconds "$to")
  sleep $((started + from - $(date +%s)))
  curl -s --max-time $((to - from + 60)) -o /out/cpu.pprof \
    "http://127.0.0.1:6060/debug/pprof/profile?seconds=$((to - from))" # run.sh's wrapper
) &
profiler=$!

/src/linuxbin/load -root /src -bin /src/onecpu/flip \
  -wiki /data/wiki -market-db /data/market/market.db \
  -config "$here/operator-config.yaml" -age 10 -keep -out /out/report.md "$@" > $log 2>&1
status=$?
echo "load exited $status" >> $log
if grep -q '^soak ' $log; then # let the soak's profile finish writing
  for _ in $(seq 90); do kill -0 $profiler 2>/dev/null || break; sleep 1; done
fi
kill $profiler 2>/dev/null
cp /var/tmp/flip-load-*/server.log /out/ 2>/dev/null
exit $status
