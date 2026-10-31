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
set -euo pipefail

bin=${1:?usage: stage.sh <linux-amd64 load binary>}
host=${FLIP_LOAD_SSH_HOST:-flipprod}
admin=${FLIP_LOAD_ADMIN_ENV:-$HOME/.config/flip/flip-load-admin.env}
dir=${FLIP_LOAD_REMOTE_DIR:-/root/flip-load}
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
meta=$here/../../../testdata/wiki/meta.json

for f in "$bin" "$admin" "$meta"; do
  [[ -f $f ]] || { echo "stage.sh: $f not found" >&2; exit 1; }
done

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
