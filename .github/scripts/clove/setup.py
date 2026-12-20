"""Prepare a trusted base in a dedicated guest directory. No ticket code runs here."""
import fcntl
import json
import os
from pathlib import Path
import subprocess

HOME = Path.home()
SEED = HOME / "seed"
meta = json.loads((HOME / "metadata.json").read_text())
os.environ["CLOVE_NO_BACKGROUND_MEASURE"] = "1"
# A dedicated HOME excludes the operator's Git and Clove settings.
for key in ("GIT_DIR", "GIT_WORK_TREE", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM"):
    os.environ.pop(key, None)
with (HOME / "lock").open("a") as lock:
    fcntl.flock(lock, fcntl.LOCK_EX)
    SEED.mkdir()


    def run(*args):
        return subprocess.check_output(args, cwd=SEED, text=True, pass_fds=(lock.fileno(),)).strip()


    if run("docker", "image", "inspect", "--format", "{{.Id}}", meta["image"]) != meta["image"]:
        raise RuntimeError("Missing pinned image")
    run("git", "init", "-q", "-b", "main")
    run("git", "bundle", "unbundle", HOME / "base.bundle")
    run("git", "reset", "--hard", meta["base"])
    if run("git", "rev-parse", "HEAD") != meta["base"] or run("git", "status", "--porcelain"):
        raise RuntimeError("Invalid base checkout")
    (HOME / "base.bundle").unlink()
    run("clove", "config", "set", "base", "main")
    run("clove", "config", "set", "image_size", "6G")
    run("clove", "config", "set", "fetch", "false")
    run("clove", "config", "set", "detect", "false")
    # Explicit step overrides detection. The only warm command starts a pinned
    # offline container; no package manager or repository code runs on the guest.
    with (HOME / ".config/clove/repos/seed.toml").open("a") as config:
        config.write('\n[[step]]\nname = "web"\nwarm = "python3 ' + str(HOME / "warm.py") + '"\n')
    run("clove", "init", "-y")
    (HOME / "ready").touch()
