"""Supervised experiment only. Run inside Colima with a dedicated lab HOME."""
import fcntl
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import uuid

HOME = Path.home()
SEED = HOME / "seed"
POOL = HOME / "seed.clove"
RESERVATIONS = HOME / "reservations"
# Fixed reservations bound worker writes to 128 MiB in the 1 GiB pool.
LIMIT = 64 << 20
SLOTS = ("a", "b")
LABEL = "flip.lab=" + str(HOME)


def run(*args):
    return subprocess.check_output(args, cwd=SEED, text=True, pass_fds=lock_fds,
                                   env={**os.environ, "CLOVE_NO_BACKGROUND_MEASURE": "1"}).strip()


def reservations():
    for path in RESERVATIONS.iterdir():
        if not re.fullmatch(r"flip809-[ab]-[0-9a-f]{32}", path.name) or not path.is_dir():
            raise RuntimeError("Invalid reservation")
        yield path


def reserve(slot):
    prefix = "flip809-" + slot + "-"
    if any(path.name.startswith(prefix) for path in reservations()):
        raise RuntimeError("Worker slot occupied")
    # An atomic directory records the unique name before provisioning. A
    # delayed sudo command may outlive the lock but cannot target a replacement.
    path = RESERVATIONS / (prefix + uuid.uuid4().hex)
    path.mkdir()
    return path.name


def quotas():
    uuid = run("findmnt", "-n", "-o", "UUID", "-M", POOL, "-t", "btrfs")
    root = Path("/sys/fs/btrfs") / uuid / "qgroups"
    for key, expected in {"enabled": "1", "mode": "squota", "inconsistent": "0"}.items():
        if (root / key).read_text().strip() != expected:
            raise RuntimeError("Unreliable quota accounting")
    for reservation in reservations():
        clone = POOL / reservation.name
        if not clone.exists():
            continue
        ident = run("btrfs", "inspect-internal", "rootid", clone)
        group = root / ("0_" + ident)
        if (int((group / "limit_flags").read_text()) != 1 or
                int((group / "max_referenced").read_text()) != LIMIT or
                int((group / "referenced").read_text()) > LIMIT):
            raise RuntimeError("Invalid worker quota")


def start(slot):
    quotas()
    name = reserve(slot)
    info = json.loads(run("clove", "new", "--detach", "--name", name,
                          "--no-fetch", "--no-setup", "--json"))
    work = POOL / name / "seed"
    if info["path"] != str(work):
        raise RuntimeError("Unexpected Clove layout")
    run("sudo", "btrfs", "qgroup", "limit", str(LIMIT), work.parent)
    quotas()
    # Never expose the linked worktree administrator or the seed's refs.
    (work / ".git").unlink()
    run("sudo", "chown", "-hR", "10001:10001", work)
    cid = run("docker", "run", "-d", "--name", name, "--label", LABEL, "--pull=never", "--network=none",
        "--read-only", "--user=10001:10001", "--cap-drop=ALL",
        "--security-opt=no-new-privileges", "--pids-limit=128", "--memory=512m",
        "--log-driver=none", "--tmpfs=/tmp:size=64m,nosuid,nodev",
        "--mount", f"type=bind,src={work},dst=/work",
        "--mount", f"type=bind,src={SEED}/.git/objects,dst=/base,readonly",
        "-w", "/work", "--entrypoint=/usr/bin/timeout", os.environ["IMAGE"],
        "600", "bash", "-c", "until test -f /tmp/finished; do sleep 0.2; done")
    execute(cid, """
        git init -q -b main
        echo /base > .git/objects/info/alternates
        git config user.name Worker
        git config user.email worker@example.invalid
        git reset -q --mixed "$1"
    """, run("git", "rev-parse", "HEAD"))
    print(cid)


def inspect_worker(cid):
    info, = json.loads(run("docker", "container", "inspect", cid))
    if info["Id"] != cid or info["Config"]["Labels"].get("flip.lab") != str(HOME):
        raise RuntimeError("Foreign container")
    return info


def execute(cid, script, *args):
    inspect_worker(cid)
    subprocess.run(["docker", "exec", cid, "env", "-i", "HOME=/tmp",
                    "PATH=/usr/bin:/bin", "python3", "-I", "-c",
                    (HOME / "guard.py").read_text(), script, "worker", *args],
                   check=True)


def reap():
    state, = (HOME / ".clove/repos").glob("seed-*")
    run("findmnt", "-M", POOL, "-t", "btrfs")
    for reservation in list(reservations()):
        name = reservation.name
        cid = run("docker", "ps", "-aq", "--no-trunc", "--filter", f"name=^/{name}$")
        if cid:
            if inspect_worker(cid)["State"]["Running"]:
                if not (POOL / name).exists():
                    raise RuntimeError("Missing live clone")
                continue
            run("docker", "rm", cid)
        # Never run Git, Clove teardown or a recursive walk on worker data.
        # Only the subvolume's interior was writable by the worker.
        if (POOL / name).exists():
            run("sudo", "btrfs", "subvolume", "delete", "-c", POOL / name)
        for path in (SEED / ".git/worktrees" / ("clove-" + name),
                     state / "clones" / name):
            if path.exists():
                shutil.rmtree(path)
        reservation.rmdir()
    run("sudo", "btrfs", "subvolume", "sync", "-s", "1", POOL)
    run("btrfs", "filesystem", "sync", POOL)
    run("sudo", "btrfs", "qgroup", "clear-stale", POOL)


# Keep the lock in mutating subprocesses if possible. Privileged commands
# may close inherited file descriptors, so their paths use unique reservations.
lock_fds = ()
if __name__ == "__main__":
    action, *args = sys.argv[1:]
    if action == "exec" and len(args) >= 2 and len(args[0]) == 64:
        execute(*args)
        sys.exit()
    if not ((action == "reap" and not args) or
            (action == "start" and len(args) == 1 and args[0] in SLOTS)):
        sys.exit("Expected reap, start SLOT, or exec CONTAINER_ID SCRIPT [ARG ...]")
    with (HOME / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        lock_fds = (lock.fileno(),)
        RESERVATIONS.mkdir(exist_ok=True)
        reap()
        if action == "start":
            start(*args)
