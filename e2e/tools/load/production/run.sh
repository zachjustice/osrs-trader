#!/usr/bin/env bash
# Runs on the production host from the staged directory.
# Usage: run.sh <report.md> [load flags...]
#
# The shim stands in for ssh, so `-ssh root@localhost` runs the host-side
# measures here. Writes <report.md>.time, .stdout and .log, and appends
# "EXIT <status>" to .log so a waiter can tell the run has finished.
cd "$(dirname "${BASH_SOURCE[0]}")" || exit 1
dir=$PWD
export PATH=$dir/shim:$PATH
set -a; . ./admin.env; set +a
out=$1; shift
/usr/bin/time -v -o "$out.time" ./load -url https://flip.zachjustice.dev -ssh root@localhost -root "$dir" -out "$out" "$@" >"$out.stdout" 2>"$out.log"
echo "EXIT $?" >>"$out.log"
