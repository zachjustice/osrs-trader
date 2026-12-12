#!/bin/bash
# Inside the container: every 10 s, the host cgroup's memory, swap and CPU,
# each flip cgroup's CPU, and the largest processes' RSS and swap.
h=/sys/fs/cgroup/host
while true; do
  echo "== $(date -u +%T)"
  echo "host mem $(($(cat $h/memory.current)/1048576))MiB swap $(($(cat $h/memory.swap.current)/1048576))MiB"
  grep -E "^(anon|file|pgmajfault|workingset_refault_anon|workingset_refault_file|pswpin|pswpout) " $h/memory.stat | tr '\n' ' '; echo
  for c in host host/web host/scorer host/other harness; do
    echo "cpu $c $(grep -E '^(usage_usec|nr_throttled|throttled_usec)' /sys/fs/cgroup/$c/cpu.stat | tr '\n' ' ')"
  done
  for p in /proc/[0-9]*; do
    awk -v pid=${p#/proc/} '/^Name:/{n=$2} /^VmRSS:/{r=$2} /^VmSwap:/{s=$2} END{if (r+s>20000) printf "  %s %s rss=%dMiB swap=%dMiB\n", pid, n, r/1024, s/1024}' $p/status 2>/dev/null
  done
  sleep 10
done
