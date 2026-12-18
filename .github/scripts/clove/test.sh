#!/bin/bash
set -euo pipefail
export HOME=$PWD
pool=seed.clove
worker() { python3 worker.py "$@"; }
inside() { worker exec "$@"; }
groups() { sudo btrfs qgroup show --raw "$pool" | awk '/^0\// {print $1}'; }
finished() {
  inside "$1" 'touch /tmp/finished'
  test "$(docker wait "flip809-$1")" = 0
}
clean='
  test "$(cat tracked)" = original
  test "$(cat node_modules/example/index.js)" = original
  test -z "$(git status --porcelain)"
  test "$(git rev-list --count HEAD)" = 1
  test -z "$(git branch --list private)"
  test -z "$(git config --get private.value)"
'
worker reap
baseline=$(groups)
worker start a
worker start b
if worker start a 2>error; then exit 1; fi
grep -q 'Worker slot occupied' error
inside a '
  test "$(id -u)" = 10001
  test ! -e /var/run/docker.sock
  test ! -e "$1"
  test ! -e /work/../.clove-env
  test -z "$(git remote)"
  if touch /base/write 2>/dev/null; then exit 1; fi
  git switch -c private
  git config private.value mine
  echo edited > tracked
  echo replaced > node_modules/example/index.js
  git commit -qam edit
' "$HOME"
# Docker exposes exactly two mounts. Only the snapshot interior is writable.
docker inspect flip809-a | python3 -c '
import json, os, sys
info, = json.load(sys.stdin)
assert info["HostConfig"]["NetworkMode"] == "none"
assert info["HostConfig"]["ReadonlyRootfs"]
assert {(m["Source"], m["Destination"], m["RW"]) for m in info["Mounts"]} == {
    (os.path.abspath("seed.clove/flip809-a/seed"), "/work", True),
    (os.path.abspath("seed/.git/objects"), "/base", False)}
'
private=$(inside a 'git rev-parse HEAD')
inside b 'if git cat-file -e "$1" 2>/dev/null; then exit 1; fi' "$private"
inside b "$clean"
(cd "$pool/.clove-golden/seed" && bash -euc "$clean")
test -z "$(git -C seed status --porcelain)"
test -z "$(git -C seed branch --list private)"
test -z "$(git -C seed config --get private.value)"

# A restarted driver has no in-memory inventory. Never traverse the dead checkout.
inside a 'mv .git private-git; ln -s "$1" .git' "$HOME/seed/.git"
docker kill flip809-a
worker reap
worker reap
test ! -e "$pool/flip809-a"
test ! -e seed/.git/worktrees/clove-flip809-a
inside b "$clean"

# Interrupt the provisioning driver after Clove has registered the worktree,
# before a container owns it. The next process must find the orphan on disk.
bash -ec '
  cd seed
  clove new --detach --name flip809-a --no-fetch --no-setup --json > ../created
  kill -KILL "$$"
' && exit 1 || test "$?" = 137
test -d seed/.git/worktrees/clove-flip809-a
worker reap
test ! -e seed/.git/worktrees/clove-flip809-a
inside b "$clean"

# Break one live limit. Admission must fail before creating a clone.
sudo btrfs qgroup limit none "$pool/flip809-b"
if worker start a 2>error; then exit 1; fi
grep -q 'Invalid worker quota' error
test ! -e "$pool/flip809-a"
sudo btrfs qgroup limit 64M "$pool/flip809-b"
worker start a
inside a "$clean"
# BTRFS_IOC_SUBVOL_CREATE would provide an unmetered nested filesystem.
inside a 'python3 -c "$1"' "$(cat <<'PYTHON'
import fcntl, os
try:
    fcntl.ioctl(os.open(".", os.O_RDONLY), 0x5000940e, bytearray(8) + b"nested" + bytearray(4082))
except PermissionError:
    pass
else:
    raise RuntimeError("Nested subvolume allowed")
PYTHON
)"
inside a '
  if dd if=/dev/zero of=fill bs=1M count=80 conv=fsync 2>/tmp/error; then exit 1; fi
  grep -i "quota exceeded" /tmp/error
  test "$(stat -c %s fill)" -gt 50000000
'
inside b 'echo usable > proof; git add proof; git commit -qm proof'
finished a
worker reap
inside b 'test "$(cat proof)" = usable'
finished b
worker reap
worker reap
test "$(groups)" = "$baseline"
test -z "$(ls -A .clove/repos/seed-*/clones)"
test "$(ls seed/.git/worktrees)" = seed
echo 'Clove isolation and cleanup passed'
