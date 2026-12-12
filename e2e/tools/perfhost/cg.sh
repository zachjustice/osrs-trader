#!/bin/bash
# Container entrypoint: split the container's cgroup so flip runs inside a
# "host" cgroup shaped like production's droplet, while the harness and its
# fake Wiki, which production doesn't have, stay outside it.
#
#   harness/   the entrypoint, the harness, tools/qa, the fake Wiki, on
#              $HARNESS_CPUS (default: every CPU after CPU 0)
#   host/      CPU $HOST_CPU, memory $HOST_MEM, swap $HOST_SWAP; its CPU
#              limit starts unthrottled (inside.sh applies HOST_CPU_MAX)
#     web/     flip web, cpu.weight 100 (flip-web.service's default)
#     scorer/  flip scorer, cpu.weight 50 (flip-scorer.service)
#     other/   any other flip invocation (backup, account setup)
#   idle/      a spinner that keeps CPU $HOST_CPU busy at idle priority
set -euo pipefail
cg=/sys/fs/cgroup
cpu=${HOST_CPU:-0}
if [[ ${HOST_SWAP:-2G} != 0 ]] && ! awk 'NR > 1 { found = 1 } END { exit !found }' /proc/swaps; then
  echo "cg.sh: the VM has no swap, so flip can't page out as production does (e2e/README.md)" >&2
  exit 2
fi
mkdir -p $cg/harness
for p in $(cat $cg/cgroup.procs); do echo "$p" > $cg/harness/cgroup.procs 2>/dev/null || true; done
echo "+cpu +cpuset +memory" > $cg/cgroup.subtree_control
mkdir -p $cg/host
echo "$cpu" > $cg/host/cpuset.cpus
echo "max 100000" > $cg/host/cpu.max
echo "${HOST_MEM:-720M}" > $cg/host/memory.max
echo "${HOST_SWAP:-2G}" > $cg/host/memory.swap.max
echo "${HARNESS_CPUS:-1-$(($(nproc) - 1))}" > $cg/harness/cpuset.cpus
echo "+cpu +memory" > $cg/host/cgroup.subtree_control
for c in web scorer other; do mkdir -p $cg/host/$c; done
echo 100 > $cg/host/web/cpu.weight
echo 50 > $cg/host/scorer/cpu.weight
echo 100 > $cg/host/other/cpu.weight
# Under a fractional CPU limit alone, macOS moves the lightly loaded vCPU to
# an efficiency core and the same work costs about 3x the CPU. The spinner
# keeps it busy and yields to every task in host/.
mkdir -p $cg/idle
echo "$cpu" > $cg/idle/cpuset.cpus
echo 1 > $cg/idle/cpu.idle
(echo $BASHPID > $cg/idle/cgroup.procs; exec chrt -i 0 sh -c 'while :; do :; done') &
echo "cg.sh: host CPU $(cat $cg/host/cpuset.cpus), memory $(cat $cg/host/memory.max), swap $(cat $cg/host/memory.swap.max); harness CPUs $(cat $cg/harness/cpuset.cpus)"
exec "$@"
