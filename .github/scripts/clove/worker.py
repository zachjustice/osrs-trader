"""Manage private Clove generations inside Colima with a dedicated HOME."""
import fcntl
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import time
import uuid

HOME = Path.home()
SEED = HOME / "seed"
POOL = HOME / "seed.clove"
RESERVATIONS = HOME / "reservations"
ADMISSIONS = HOME / "admissions"
ADMISSION_SECONDS = 120
# Fixed reservations bound writes to 4 GiB in the runner’s 6 GiB pool,
# or 128 MiB in the supervised isolation lab’s 1 GiB pool.
RUNNER = os.environ.get("FLIP_CLOVE_RUNNER") == "1"
LIMIT = (2 << 30) if RUNNER else (64 << 20)
RUNNER_POOL_SIZE = 6 << 30
SLOTS = ("a", "b")
LABEL = "flip.lab=" + str(HOME)


def run(*args):
    if RUNNER and args[0] == "sudo":
        args = ("sudo", "-n", *args[1:])
    return subprocess.check_output(args, cwd=SEED, text=True, pass_fds=lock_fds,
                                   env={**os.environ, "CLOVE_NO_BACKGROUND_MEASURE": "1"}).strip()


def reservations():
    for path in RESERVATIONS.iterdir():
        if not re.fullmatch(r"flip809-[ab]-[0-9a-f]{32}", path.name) or not path.is_dir():
            raise RuntimeError("Invalid reservation")
        yield path


def reserve(slot, attempt=None):
    prefix = "flip809-" + slot + "-"
    if any(path.name.startswith(prefix) for path in reservations()):
        raise RuntimeError("Worker slot occupied")
    # An atomic directory records the unique name before provisioning. A
    # delayed sudo command may outlive the lock but cannot target a replacement.
    path = RESERVATIONS / (prefix + (attempt or uuid.uuid4().hex))
    path.mkdir()
    return path.name


def quotas():
    uuid = run("findmnt", "-n", "-o", "UUID", "-M", POOL, "-t", "btrfs")
    root = Path("/sys/fs/btrfs") / uuid / "qgroups"
    for key, expected in {"enabled": "1", "mode": "squota", "inconsistent": "0"}.items():
        if (root / key).read_text().strip() != expected:
            raise RuntimeError("Unreliable quota accounting")
    inventory = list(reservations())
    if len(inventory) > len(SLOTS) or len({p.name.split("-")[1] for p in inventory}) != len(inventory):
        raise RuntimeError("Invalid reservation inventory")
    remaining = len(SLOTS) * LIMIT
    for reservation in inventory:
        clone = POOL / reservation.name
        if not clone.exists():
            continue
        ident = run("btrfs", "inspect-internal", "rootid", clone)
        group = root / ("0_" + ident)
        used = int((group / "referenced").read_text())
        if (int((group / "limit_flags").read_text()) != 1 or
                int((group / "max_referenced").read_text()) != LIMIT or used > LIMIT):
            raise RuntimeError("Invalid worker quota")
        remaining -= used
    if RUNNER:
        disk = os.statvfs(POOL)
        if (disk.f_blocks * disk.f_frsize != RUNNER_POOL_SIZE or
                disk.f_bavail * disk.f_frsize < remaining + (256 << 20)):
            raise RuntimeError("Insufficient Clove pool capacity")


def start(slot, meta=None, attempt=None):
    quotas()
    name = reserve(slot, attempt)
    try:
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
        mounts = ["--mount", f"type=bind,src={work},dst=" + ("/tmp/work" if meta else "/work"),
                  "--mount", f"type=bind,src={SEED}/.git/objects,dst=/base,readonly"]
        identity = ["--name", name, "--label", LABEL, "--log-driver=none"]
        if meta:
            cid = run("docker", *meta["options"], "-d", *identity, *mounts,
                      meta["image"], *meta["command"], "exec sleep 3700")
        else:
            cid = run("docker", "run", "-d", *identity, "--pull=never", "--network=none",
                      "--read-only", "--user=10001:10001", "--cap-drop=ALL",
                      "--security-opt=no-new-privileges", "--pids-limit=128", "--memory=512m",
                      "--tmpfs=/tmp:size=64m,nosuid,nodev", *mounts,
                      "-w", "/work", "--entrypoint=/usr/bin/timeout", os.environ["IMAGE"],
                      "600", "bash", "-c", "until test -f /tmp/finished; do sleep 0.2; done")
            execute(cid, """
                git init -q -b main
                echo /base > .git/objects/info/alternates
                git config user.name Worker
                git config user.email worker@example.invalid
                git reset -q --mixed "$1"
            """, run("git", "rev-parse", "HEAD"))
        if not re.fullmatch(r"[0-9a-f]{64}", cid):
            raise RuntimeError("Invalid worker container")
        print(cid)
    except Exception:
        reap(force_name=name)
        raise


def runner_meta(base, image, version):
    if not (HOME / "ready").is_file():
        raise RuntimeError("Clove seed is not ready")
    meta = json.loads((HOME / "metadata.json").read_text())
    if (meta["base"], meta["image"], meta["version"]) != (base, image, version):
        raise RuntimeError("Stale Clove seed")
    if run("git", "rev-parse", "HEAD") != base or run("git", "status", "--porcelain"):
        raise RuntimeError("Invalid Clove seed checkout")
    if run("docker", "image", "inspect", "--format", "{{.Id}}", image) != image:
        raise RuntimeError("Missing Clove image")
    return meta


def attempt_names(attempt):
    return [path.name for path in reservations() if path.name.endswith("-" + attempt)]


def expire_admissions():
    for path in ADMISSIONS.iterdir():
        if not re.fullmatch(r"[0-9a-f]{32}", path.name) or not path.is_dir():
            raise RuntimeError("Invalid admission record")
        if time.time() - path.stat().st_mtime > ADMISSION_SECONDS:
            path.rmdir()


def register_attempt(attempt):
    if not (HOME / "ready").is_file() or attempt_names(attempt):
        raise RuntimeError("Invalid Clove admission")
    (ADMISSIONS / attempt).mkdir()


def stop_attempt(attempt):
    pending = ADMISSIONS / attempt
    if pending.exists():
        pending.rmdir()
    names = attempt_names(attempt)
    if len(names) > 1:
        raise RuntimeError("Duplicate Clove attempt")
    if (HOME / "ready").exists() or names:
        reap(force_name=names[0] if names else None)


def discard():
    if (HOME / "ready").exists():
        reap()
    if list(reservations()) or list(ADMISSIONS.iterdir()):
        raise RuntimeError("Clove workers or admissions still active")
    mounted = subprocess.run(["findmnt", "-M", POOL], stdout=subprocess.DEVNULL).returncode == 0
    if mounted:
        run("sudo", "umount", POOL)
    shutil.rmtree(HOME)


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


def reap(force_name=None):
    state, = (HOME / ".clove/repos").glob("seed-*")
    run("findmnt", "-M", POOL, "-t", "btrfs")
    for reservation in list(reservations()):
        name = reservation.name
        cid = run("docker", "ps", "-aq", "--no-trunc", "--filter", f"name=^/{name}$")
        if cid:
            if inspect_worker(cid)["State"]["Running"] and name != force_name:
                if not (POOL / name).exists():
                    raise RuntimeError("Missing live clone")
                continue
            run("docker", "rm", "-f", cid)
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
    if not RUNNER and action == "exec" and len(args) >= 2 and len(args[0]) == 64:
        execute(*args)
        sys.exit()
    if RUNNER and (not re.fullmatch(r"/var/tmp/flip-clove\.[a-zA-Z0-9]+", str(HOME)) or
                   HOME.resolve() != HOME or HOME.stat().st_uid != os.getuid()):
        sys.exit("Expected dedicated Clove guest directory")
    token = args and re.fullmatch(r"[0-9a-f]{32}", args[0])
    if not ((action == "reap" and not args) or
            (not RUNNER and action == "start" and len(args) == 1 and args[0] in SLOTS) or
            (RUNNER and action == "start-auto" and len(args) == 4 and token) or
            (RUNNER and action in ("register-attempt", "stop-attempt") and len(args) == 1 and token) or
            (RUNNER and action == "discard" and not args)):
        sys.exit("Invalid Clove worker operation")
    with (HOME / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        lock_fds = (lock.fileno(),)
        RESERVATIONS.mkdir(exist_ok=True)
        if RUNNER:
            ADMISSIONS.mkdir(exist_ok=True)
            expire_admissions()
        if action == "discard":
            discard()
        elif action == "register-attempt":
            register_attempt(*args)
        elif action == "stop-attempt":
            stop_attempt(*args)
        elif action == "start-auto":
            attempt, *expected = args
            # A canceled or expired admission must never provision a late
            # worker. Consume the token under the same lock as reservation.
            (ADMISSIONS / attempt).rmdir()
            if (HOME / "ready").is_file():
                reap()
            meta = runner_meta(*expected)
            occupied = {p.name.split("-")[1] for p in reservations()}
            slot = next((slot for slot in SLOTS if slot not in occupied), None)
            if slot is None:
                raise RuntimeError("All Clove worker slots occupied")
            start(slot, meta, attempt)
        else:
            reap()
            if action == "start":
                start(*args)
