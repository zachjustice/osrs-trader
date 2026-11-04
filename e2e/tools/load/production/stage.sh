#!/usr/bin/env bash
# Stages the load harness on the production host, so it runs there under tmux
# and measures the server without the network round trip (#463).
#
# Usage: stage.sh <linux-amd64 load binary>
#
# Build the binary from the same commit as this script, so the harness and the
# host-side files match. Everything goes over the ssh alias, not scp: one
# allow rule (`ssh flipprod *`) then covers the whole run, and the alias lives
# in the operator's own ~/.ssh/config, not in a shared directory.
#
# FLIP_LOAD_SSH_HOST overrides the alias (default flipprod);
# FLIP_LOAD_ADMIN_ENV the administrator credentials file
# (default ~/.config/flip/flip-load-admin.env); FLIP_LOAD_REMOTE_DIR the host
# directory (default /root/flip-load).
#
# It stages only on a host whose /health answers 200, and prints what the
# pre-flight compares (#463): the release /opt/flip resolves to, each
# service's GOMEMLIMIT, free -m and the OOM kills since boot.
set -euo pipefail

bin=${1:?usage: stage.sh <linux-amd64 load binary>}
host=${FLIP_LOAD_SSH_HOST:-flipprod}
admin=${FLIP_LOAD_ADMIN_ENV:-$HOME/.config/flip/flip-load-admin.env}
dir=${FLIP_LOAD_REMOTE_DIR:-/root/flip-load}
# The production host exposes process environments through procfs. Keeping the
# root configurable lets the local ssh fake exercise that host-only check.
proc_root=${FLIP_LOAD_PROC_ROOT:-/proc}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
meta=$here/../../../testdata/wiki/meta.json

for f in "$bin" "$admin" "$meta"; do
  [[ -f $f ]] || { echo "stage.sh: $f not found" >&2; exit 1; }
done

# Asked on the host, through Caddy, as run.sh's harness will ask.
code=$(ssh "$host" "curl -s -o /dev/null -w '%{http_code}' --max-time 10 https://flip.zachjustice.dev/health" || true)
if [[ $code != 200 ]]; then
  echo "stage.sh: /health on $host answered ${code:-nothing}, not 200; not staging" >&2
  exit 1
fi
printf -v quoted_proc_root '%q' "$proc_root"
ssh "$host" "bash -s -- $quoted_proc_root" <<'PREFLIGHT'
set -euo pipefail

fail() {
  echo "stage.sh: pre-flight: $*" >&2
  exit 1
}

if ! release=$(readlink -f /opt/flip); then
  fail "cannot resolve /opt/flip"
fi
[[ -n $release ]] || fail "/opt/flip resolved to an empty release"
echo "release: $release"

proc_root=$1
for unit in flip-web flip-scorer; do
  if ! pid=$(systemctl show -p MainPID --value "$unit.service"); then
    fail "cannot inspect $unit.service MainPID"
  fi
  [[ $pid =~ ^[1-9][0-9]*$ ]] || fail "$unit.service is not running (MainPID=$pid)"

  environ=$proc_root/$pid/environ
  [[ -r $environ ]] || fail "cannot read $unit.service environment at $environ"
  if ! environment=$(tr '\0' '\n' < "$environ"); then
    fail "cannot read $unit.service environment at $environ"
  fi

  limit=
  while IFS= read -r entry; do
    if [[ $entry == GOMEMLIMIT=* ]]; then
      limit=$entry
      break
    fi
  done <<< "$environment"
  echo "$unit: ${limit:-GOMEMLIMIT unset}"
done

if ! free -m; then
  fail "cannot inspect host memory with free -m"
fi
if ! journal=$(journalctl -k -b -q --no-pager); then
  fail "cannot inspect kernel journal"
fi

kills=()
while IFS= read -r entry; do
  [[ $entry == *"Killed process"* ]] && kills+=("$entry")
done <<< "$journal"
echo "OOM kills since boot: ${#kills[@]}"
((${#kills[@]} == 0)) || printf '%s\n' "${kills[@]}"
PREFLIGHT

# A directory left from an earlier run may still hold admin.env or a running
# harness; the operator cleans it up, not this script.
if ! ssh "$host" "test ! -e '$dir'"; then
  echo "stage.sh: $dir already exists on $host; clean up the earlier run first" >&2
  exit 1
fi

# -root points the harness here, and it finds e2e/testdata/wiki/meta.json
# relative to that.
ssh "$host" "umask 077 && mkdir -p '$dir/shim' '$dir/e2e/testdata/wiki'"
put() { ssh "$host" "umask 077 && cat > '$dir/$2'" < "$1"; }
put "$bin" load
put "$meta" e2e/testdata/wiki/meta.json
put "$admin" admin.env
put "$here/run.sh" run.sh
put "$here/sample.sh" sample.sh
put "$here/shim/ssh" shim/ssh
ssh "$host" "chmod 700 '$dir/load' '$dir/run.sh' '$dir/sample.sh' '$dir/shim/ssh' && ls -lR '$dir'"
echo "staged in $host:$dir"
