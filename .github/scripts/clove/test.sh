#!/bin/bash
set -euo pipefail
export HOME=$PWD
pool=seed.clove
worker() { python3 worker.py "$@"; }
declare -A ids names
start() {
  ids[$1]=$(worker start "$1")
  names[$1]=$(docker inspect --format '{{.Name}}' "${ids[$1]}")
  names[$1]=${names[$1]#/}
}
inside() {
  local id=${ids[$1]}
  shift
  worker exec "$id" "$@"
}
groups() { sudo btrfs qgroup show --raw "$pool" | awk '/^0\// {print $1}'; }
finished() {
  inside "$1" 'touch /tmp/finished'
  test "$(docker wait "${ids[$1]}")" = 0
}
clean='
  test "$(cat tracked)" = original
  test "$(cat node_modules/example/index.js)" = original
  status=$(git status --porcelain)
  test -z "$status"
  test "$(git rev-list --count HEAD)" = 1
  branches=$(git branch --list private)
  test -z "$branches"
  git config --get private.value && exit 1 || test "$?" = 1
'
worker reap
baseline=$(groups)
start a
start b
if worker start a 2>error; then exit 1; fi
grep -q 'Worker slot occupied' error
inside a '
  test "$(id -u)" = 10001
  test ! -e /var/run/docker.sock
  test ! -e "$1"
  test ! -e /work/../.clove-env
  remotes=$(git remote)
  test -z "$remotes"
  if touch /base/write 2>/dev/null; then exit 1; fi
  git switch -c private
  git config private.value mine
  echo edited > tracked
  echo replaced > node_modules/example/index.js
  git commit -qam edit
' "$HOME"
# Docker exposes exactly two mounts. Only the snapshot interior is writable.
docker inspect "${ids[a]}" | python3 -c '
import json, os, sys
info, = json.load(sys.stdin)
assert info["HostConfig"]["NetworkMode"] == "none"
assert info["HostConfig"]["ReadonlyRootfs"]
assert {(m["Source"], m["Destination"], m["RW"]) for m in info["Mounts"]} == {
    (os.path.abspath("seed.clove/" + sys.argv[1] + "/seed"), "/work", True),
    (os.path.abspath("seed/.git/objects"), "/base", False)}
' "${names[a]}"
private=$(inside a 'git rev-parse HEAD')
inside b 'if git cat-file -e "$1" 2>/dev/null; then exit 1; fi' "$private"
inside b "$clean"
(cd "$pool/.clove-golden/seed" && bash -euc "$clean")
status=$(git -C seed status --porcelain)
branches=$(git -C seed branch --list private)
test -z "$status$branches"
git -C seed config --get private.value && exit 1 || test "$?" = 1

# A restarted driver has no in-memory inventory. Never traverse the dead checkout.
inside a 'mv .git private-git; ln -s "$1" .git' "$HOME/seed/.git"
docker kill "${ids[a]}"
worker reap
worker reap
test ! -e "$pool/${names[a]}"
test ! -e "seed/.git/worktrees/clove-${names[a]}"
inside b "$clean"

# Interrupt the provisioning driver after Clove has registered the worktree,
# before a container owns it. The next process must find the orphan on disk.
mkdir -p interrupt
cat > interrupt/clove <<'SH'
#!/bin/bash
set -eu
"$REAL_CLOVE" "$@"
test "$(cat /proc/$PPID/comm)" = python3
kill -KILL "$PPID"
SH
chmod +x interrupt/clove
REAL_CLOVE=$(command -v clove) PATH="$PWD/interrupt:$PATH" python3 worker.py start a \
  && exit 1 || test "$?" = 137
orphans=(reservations/flip809-a-*)
test "${#orphans[@]}" = 1
orphan=${orphans[0]##*/}
test -d "seed/.git/worktrees/clove-$orphan"
worker reap
test ! -e "seed/.git/worktrees/clove-$orphan"
test ! -e "reservations/$orphan"
inside b "$clean"

# Break one live limit. Admission must fail before creating a clone.
sudo btrfs qgroup limit none "$pool/${names[b]}"
if worker start a 2>error; then exit 1; fi
grep -q 'Invalid worker quota' error
if compgen -G "reservations/flip809-a-*" >/dev/null; then exit 1; fi
sudo btrfs qgroup limit 64M "$pool/${names[b]}"
old=${ids[a]}
start a
if worker exec "$old" true 2>error; then exit 1; fi
inside a "$clean"
# Delay an already-issued privileged deletion after killing its original driver.
# sudo normally closes the inherited lock FD. The replacement needs its own
# generation name so the old command can never delete it.
finished a
old_name=${names[a]}
mkdir -p delayed
cat > delayed/sudo <<'PYTHON'
#!/usr/bin/python3
import os
from pathlib import Path
import signal
import subprocess
import sys
import time

args = sys.argv[1:]
sudo = os.environ["REAL_SUDO"]
if args[:3] != ["btrfs", "subvolume", "delete"]:
    os.execv(sudo, [sudo, *args])
os.closerange(3, os.sysconf("SC_OPEN_MAX"))
os.kill(os.getppid(), signal.SIGKILL)
lab = Path(os.environ["HOME"]) / "delayed"
(lab / "ready").touch()
for _ in range(300):
    if (lab / "release").exists():
        break
    time.sleep(0.1)
else:
    sys.exit("Timed out waiting for replacement")
result = subprocess.run([sudo, *args], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
(lab / "status").write_text(str(result.returncode))
PYTHON
chmod +x delayed/sudo
REAL_SUDO=$(command -v sudo) PATH="$PWD/delayed:$PATH" python3 worker.py reap \
  && exit 1 || test "$?" = 137
for i in {1..100}; do test -f delayed/ready && break; sleep 0.1; done
test -f delayed/ready
start a
test "${names[a]}" != "$old_name"
touch delayed/release
for i in {1..100}; do test -s delayed/status && break; sleep 0.1; done
test "$(cat delayed/status)" != 0
inside a "$clean"
inside b "$clean"
worker reap
inside a "$clean"
rm -r delayed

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
test -z "$(ls -A reservations)"
registrations=$(ls -A .clove/repos/seed-*/clones)
test -z "$registrations"
test "$(ls seed/.git/worktrees)" = seed
echo 'Clove isolation and cleanup passed'
