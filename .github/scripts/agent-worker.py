"""Inside the offline container only. Return data, never a Git directory."""

import json
import os
import stat
from pathlib import Path
import subprocess
import sys

TASK = Path("/tmp/task")
WORK = Path("/tmp/work")
BASE_OBJECTS = Path("/base")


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


def web_inputs():
    # npm can use these workspace and install configuration files as well as
    # the two manifests. Compare bytes and require regular files.
    inputs = []
    for directory in (Path("."), Path("web")):
        for name in ("package.json", "package-lock.json", "npm-shrinkwrap.json", ".npmrc", "binding.gyp"):
            path = directory / name
            if not path.exists() and not path.is_symlink():
                inputs.append(None)
            else:
                if not stat.S_ISREG(path.lstat().st_mode):
                    raise RuntimeError("Unsupported npm input")
                inputs.append(path.read_bytes())
    return inputs


def local_install_inputs():
    # Automatic installation runs before provider work. Only install when
    # ignoring scripts has the same semantics and no local executable inputs
    # can influence npm. Otherwise the explicit standard install is needed.
    if any(Path(name).exists() or Path(name).is_symlink() for name in ("package.json", ".npmrc", "npm-shrinkwrap.json",
                                            "web/.npmrc", "web/npm-shrinkwrap.json", "web/binding.gyp")):
        return True
    package = json.loads(Path("web/package.json").read_text())
    lifecycle = ("preinstall", "install", "postinstall", "prepublish", "preprepare", "prepare", "postprepare")
    if (any(key in package.get("scripts", {}) for key in lifecycle) or
            any(key in package for key in ("workspaces", "overrides", "bundledDependencies", "bundleDependencies"))):
        return True
    for kind in ("dependencies", "devDependencies", "optionalDependencies", "peerDependencies"):
        for dependency in package.get(kind, {}).values():
            if (not isinstance(dependency, str) or "/" in dependency or
                    dependency.startswith(("file:", "link:", "workspace:", "git", "github:", "gitlab:", "bitbucket:", "ssh:"))):
                return True
    lock = json.loads(Path("web/package-lock.json").read_text())
    installed = json.loads(Path("web/node_modules/.package-lock.json").read_text())
    if lock.get("lockfileVersion") not in (2, 3) or not isinstance(lock.get("packages"), dict):
        return True
    for entry in lock["packages"].values():
        resolved = entry.get("resolved") or ""
        if entry.get("link") or (resolved and not resolved.startswith(("https://", "http://"))):
            return True
        platforms = entry.get("os", [])
        # An optional package restricted to another OS (for example fsevents)
        # will not be installed by this Linux worker.
        excluded = entry.get("optional") and ("!linux" in platforms or
            (any(not platform.startswith("!") for platform in platforms) and "linux" not in platforms))
        if entry.get("hasInstallScript") and not excluded:
            return True
    return any(entry.get("hasInstallScript") for entry in installed.get("packages", {}).values())

def installed_requires_code():
    # npm's input lock can omit lifecycle metadata. Inspect the installed
    # registry packages after the script-free install before allowing reuse.
    root = Path("web").absolute()
    installed = json.loads((root / "node_modules/.package-lock.json").read_text())
    packages = installed.get("packages")
    if not isinstance(packages, dict):
        return True
    for name, entry in packages.items():
        if not name:
            continue  # The root package was checked before installation.
        relative = Path(name)
        if not relative.parts or relative.parts[0] != "node_modules" or ".." in relative.parts:
            return True
        package = root / relative
        manifest = package / "package.json"
        if (package.resolve() != package or not stat.S_ISREG(manifest.lstat().st_mode) or
                entry.get("hasInstallScript") or (package / "binding.gyp").exists() or
                (package / "binding.gyp").is_symlink()):
            return True
        contents = json.loads(manifest.read_text())
        if (any(key in contents.get("scripts", {}) for key in ("preinstall", "install", "postinstall")) or
                any(contents.get(key) for key in ("bundleDependencies", "bundledDependencies"))):
            return True
    return False


def verify_refs(job):
    if (git("rev-parse", "HEAD") != job["head"] or
            git("rev-parse", "refs/remotes/origin/" + job["baseBranch"]) != job["base"]):
        raise RuntimeError("Worker refs differ from task")


def prepare(job):
    prepared = job.get("prepared") is True
    if not prepared:
        WORK.mkdir()
    os.chdir(WORK)
    if prepared and (Path(".git").exists() or Path(".git").is_symlink()):
        raise RuntimeError("Prepared checkout contains Git metadata")
    git("init", "-q", "-b", "ticket/" + job["ticket"])
    git("config", "user.name", "Ticket worker")
    git("config", "user.email", "worker@example.invalid")
    if prepared:
        Path(".git/objects/info/alternates").write_text(str(BASE_OBJECTS) + "\n")
        git("reset", "--mixed", job["base"])
        if git("status", "--porcelain"):
            raise RuntimeError("Prepared checkout differs from pinned base")
        dependencies = Path("web/node_modules")
        if not dependencies.is_dir() or dependencies.is_symlink() or not (dependencies / ".package-lock.json").is_file():
            raise RuntimeError("Prepared web dependencies missing")
        seed_inputs = web_inputs()
        seed_requires_code = job["head"] != job["base"] and (local_install_inputs() or installed_requires_code())
    if not prepared or (TASK / "repo.bundle").exists():
        git("bundle", "unbundle", str(TASK / "repo.bundle"))
    git("update-ref", "refs/remotes/origin/" + job["baseBranch"], job["base"])
    git("reset", "--hard", job["head"])
    verify_refs(job)
    Path(".scratch").mkdir(exist_ok=True)
    if job["phase"] == "conflict":
        merge = subprocess.run(["git", "merge", "--no-commit", "--no-ff", job["base"]],
                               stdout=subprocess.DEVNULL)
        if merge.returncode and not git("ls-files", "-u"):
            raise RuntimeError("Unable to recreate the base merge")
    if prepared:
        if git("ls-files", "web/node_modules"):
            raise RuntimeError("Cannot reuse tracked dependencies")
        changed = web_inputs() != seed_inputs
        if (changed or job["head"] != job["base"]) and (seed_requires_code or local_install_inputs()):
            raise RuntimeError("Dependency installation needs explicit worker execution")
        if changed:
            if job["phase"] == "conflict":
                raise RuntimeError("Install dependencies after resolving the merge")
            env = {**os.environ, "PATH": "/opt/agent/bin:" + os.environ["PATH"],
                   "npm_config_offline": "true", "npm_config_cache": "/tmp/home/.npm"}
            subprocess.run(["npm", "ci", "--offline", "--ignore-scripts"], cwd="web", env=env, check=True)
            if installed_requires_code():
                raise RuntimeError("Installed packages need explicit worker execution")
            if git("status", "--porcelain", "--untracked-files=no"):
                raise RuntimeError("Dependency installation modified tracked files")
    # Installation lifecycle scripts or merge hooks can move refs without
    # leaving tracked changes. Bind the final checkout to the requested task.
    verify_refs(job)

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


if __name__ == "__main__":
    if not Path("/.dockerenv").exists() or Path.cwd() != TASK or os.getuid() != 10001:
        sys.exit("Expected an isolated ticket worker")
    job = json.loads((TASK / "job.json").read_text())
    if sys.argv[1:] == ["prepare"]:
        prepare(job)
    elif sys.argv[1:] == ["collect"]:
        os.chdir(WORK)
        print(json.dumps(collect(job, subprocess.CompletedProcess([], 0, stdout=""))))
    else:
        prepare(job)
        print(json.dumps(collect(job, invoke(job))))
