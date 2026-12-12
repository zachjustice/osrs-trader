#!/bin/bash
# Prints the HOST_CPU_MAX that makes this machine's perf host run flip's kind
# of work at production's speed (e2e/README.md).
#
#   e2e/tools/perfhost/calibrate.sh
#
# It times tools/perfhost/calibrate on CPU 0 unthrottled, then under
# HOST_CPU_MAX (default "1700 10000"), the way cg.sh confines flip.
set -euo pipefail
# On the Apple M4 the perf host was calibrated on, unthrottled, the workload
# takes ref seconds; there, 17 % of a core came closest to production's p95s.
ref=1.90
here=$(cd "$(dirname "$0")" && pwd)
limit=${HOST_CPU_MAX:-1700 10000}
work=$(mktemp -d "$HOME/.perfhost-calibrate.XXXXXX") # Colima mounts only $HOME
trap 'rm -rf "$work"' EXIT
arch=$(docker version -f '{{.Server.Arch}}')
(cd "$here/../.." && GOOS=linux GOARCH=$arch CGO_ENABLED=0 go build -o "$work/calibrate" ./tools/perfhost/calibrate)
cp "$here/cg.sh" "$work/"
docker run --rm --privileged --cgroupns=private -e HOST_SWAP=0 -e LIMIT="$limit" -e REF="$ref" \
  -v "$work:/cal:ro" debian:bookworm-slim /cal/cg.sh bash -c '
    run() { (echo $BASHPID > /sys/fs/cgroup/host/other/cgroup.procs; exec env GOMAXPROCS=1 /cal/calibrate); }
    full=$(run)
    echo "$LIMIT" > /sys/fs/cgroup/host/cpu.max
    limited=$(run)
    awk -v full="$full" -v limited="$limited" -v ref="$REF" -v limit="$LIMIT" "BEGIN {
      split(limit, l, \" \")
      printf \"unthrottled: %.2f s (the reference M4: %.2f s)\n\", full, ref
      printf \"at cpu.max %s: %.2f s, %.1f %% of this core (want %.1f %%)\n\", limit, limited, 100 * full / limited, 100 * l[1] / l[2]
      printf \"production speed here: HOST_CPU_MAX=\\\"%d 10000\\\"\n\", 1700 * full / ref
    }"'
