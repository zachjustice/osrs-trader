"""Inside the offline container only. Return data, never a Git directory."""

import json
import os
from pathlib import Path
import subprocess
import sys

TASK = Path("/tmp/task")
WORK = Path("/tmp/work")
if not Path("/.dockerenv").exists() or Path.cwd() != TASK or os.getuid() != 10001:
    sys.exit("Expected an isolated ticket worker")


def git(*args):
    return subprocess.check_output(["git", *args], text=True).strip()


def invoke(job):
    # The supervised adapter replays a proposed shell script in exactly the
    # same disposable worktree as an image's own provider clients.
    if "proposal" in job:
        return subprocess.run(["bash", "-eu", "-o", "pipefail", "-c", job["proposal"]],
                              stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)

    args = [job["provider"]]
    review = job["mode"] == "review"
    if job["provider"] == "codex":
        args += ["exec", "-m", job["model"], "-s", "workspace-write",
                 "-c", 'approval_policy="never"']
        if job["effort"]:
            args += ["-c", "model_reasoning_effort=" + job["effort"]]
        if review:
            args += ["--output-schema", str(TASK / "schema.json"), "-o", "/tmp/review.json"]
        args += ["-"]
    else:
        args += ["--model", job["model"], "--permission-mode",
                 "auto" if review or job["safe"] else "acceptEdits"]
        if job["effort"]:
            args += ["--effort", job["effort"]]
        if review:
            args += ["--output-format", "json", "--json-schema", (TASK / "schema.json").read_text()]
        args += ["-p"]
    return subprocess.run(args, input=job["prompt"], text=True, stdout=subprocess.PIPE,
                          stderr=subprocess.PIPE if review else subprocess.STDOUT)


def prepare(job):
    WORK.mkdir()
    os.chdir(WORK)
    git("init", "-q", "-b", "ticket/" + job["ticket"])
    git("config", "user.name", "Ticket worker")
    git("config", "user.email", "worker@example.invalid")
    git("bundle", "unbundle", str(TASK / "repo.bundle"))
    git("update-ref", "refs/remotes/origin/" + job["baseBranch"], job["base"])
    git("reset", "--hard", job["head"])
    Path(".scratch").mkdir(exist_ok=True)
    if job["phase"] == "conflict":
        merge = subprocess.run(["git", "merge", "--no-commit", "--no-ff", job["base"]],
                               stdout=subprocess.DEVNULL)
        if merge.returncode and not git("ls-files", "-u"):
            raise RuntimeError("Unable to recreate the base merge")


def collect(job, result):
    response = {"status": result.returncode, "log": (result.stderr or "") + result.stdout,
                "review": "", "patch": "", "report": ""}
    if result.returncode:
        return response
    if job["phase"] == "review":
        if "proposal" not in job and job["provider"] == "claude":
            try:
                response["review"] = json.dumps(json.loads(result.stdout)["structured_output"])
            except (ValueError, TypeError, KeyError):
                pass  # The driver classifies limits and validates the result.
        elif Path("/tmp/review.json").is_file():
            response["review"] = Path("/tmp/review.json").read_text()
    elif job["phase"] != "research":
        if git("status", "--porcelain"):
            raise RuntimeError("Uncommitted changes in the worker")
        if job["phase"] == "conflict":
            git("merge-base", "--is-ancestor", job["base"], "HEAD")
        response["patch"] = subprocess.check_output(
            ["git", "diff", "--no-ext-diff", "--binary", "--full-index", job["head"], "HEAD"]
        ).decode()
    report = {"implement": ".scratch/pr-body.md", "research": ".scratch/research-comment.md"}
    if job["phase"] in report:
        path = Path(report[job["phase"]])
        if path.is_file():
            response["report"] = path.read_text()
    return response


job = json.loads((TASK / "job.json").read_text())
if sys.argv[1:] == ["prepare"]:
    prepare(job)
elif sys.argv[1:] == ["collect"]:
    os.chdir(WORK)
    print(json.dumps(collect(job, subprocess.CompletedProcess([], 0, stdout=""))))
else:
    prepare(job)
    print(json.dumps(collect(job, invoke(job))))
