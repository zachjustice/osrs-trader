"""Assemble a host release from the pinned checkout and one verified Actions artifact."""

import hashlib
import json
import os
from pathlib import Path
import re
import stat
import subprocess
import tarfile
import zipfile


MAX_BYTES = 256 * 1024 * 1024


def require(condition, message):
    if not condition:
        raise ValueError(message)


def fetch(directory):
    commit = os.environ["GITHUB_SHA"]
    repository = os.environ["GITHUB_REPOSITORY"]
    repository_id = int(os.environ["GITHUB_REPOSITORY_ID"])
    run = int(os.environ["GITHUB_RUN_ID"])
    attempt = int(os.environ["GITHUB_RUN_ATTEMPT"])
    artifact = os.environ["ARTIFACT_ID"]
    digest = os.environ["ARTIFACT_DIGEST"]
    require(re.fullmatch("[0-9a-f]{40}", commit), "invalid release revision")
    require(re.fullmatch("[1-9][0-9]*", artifact), "invalid artifact ID")
    require(re.fullmatch("[0-9a-f]{64}", digest), "invalid artifact digest")

    endpoint = f"repos/{repository}/actions/artifacts/{artifact}"
    info = json.loads(subprocess.check_output(["gh", "api", endpoint]))
    source = info["workflow_run"]
    require(info["id"] == int(artifact) and info["expired"] is False
            and info["name"] == f"quality-flipping-algorithm-{run}-{attempt}-{commit}"
            and source["id"] == run and source["head_sha"] == commit
            and source["head_branch"] == "main"
            and source["repository_id"] == source["head_repository_id"] == repository_id,
            "unexpected release artifact")
    require(info["digest"] == f"sha256:{digest}", "artifact digest mismatch")
    require(0 < info["size_in_bytes"] <= MAX_BYTES, "unexpected artifact size")

    # Hash GitHub's raw zip before opening it. A checksum inside the build
    # would only establish that the build agrees with itself.
    archive = directory / "application.zip"
    with archive.open("xb") as output:
        subprocess.run(["gh", "api", endpoint + "/zip"], stdout=output, check=True)
    require(archive.stat().st_size == info["size_in_bytes"]
            and hashlib.sha256(archive.read_bytes()).hexdigest() == digest,
            "downloaded bytes differ from the uploaded artifact")
    return archive, commit


def application(archive, commit, release):
    # Never extract untrusted paths on the runner or pass archive metadata
    # through to the root installer. Only regular application files cross.
    seen = set()
    with zipfile.ZipFile(archive) as source:
        require(sum(item.file_size for item in source.infolist()) <= MAX_BYTES,
                "application exceeds the release size limit")
        for item in source.infolist():
            name = item.filename
            require(name == item.orig_filename and name not in seen
                    and stat.S_IFMT(item.external_attr >> 16) in (0, stat.S_IFREG)
                    and not re.search(r"[\\\x00-\x1f]", name)
                    and not any(part in ("", ".", "..") for part in name.split("/")),
                    "unsafe or duplicate application entry")
            seen.add(name)
            if name == "COMMIT":
                require(source.read(item) == (commit + "\n").encode(), "incorrect application revision")
                continue
            require(name == "bin/flip" or name.startswith("web/dist/"), "unexpected application path")
            if name in ("bin/flip", "web/dist/index.html"):
                require(item.file_size > 0, "empty application file")
            member = tarfile.TarInfo(name)
            member.size = item.file_size
            member.mode = 0o755 if name == "bin/flip" else 0o644
            with source.open(item) as stream:
                release.addfile(member, stream)
    require({"COMMIT", "bin/flip", "web/dist/index.html"} <= seen, "incomplete application")


def assemble(directory):
    archive, commit = fetch(directory)
    # Service units, declarations and the Caddy validator run with host
    # privileges. Their only source is this job's checkout of GITHUB_SHA.
    temporary = directory / "release.partial"
    with tarfile.open(temporary, "x:gz") as release:
        application(archive, commit, release)
        for name in ("Caddyfile", "validate-caddy.sh", "systemd", "sysusers.d", "tmpfiles.d"):
            release.add("deploy/" + name)
    temporary.rename(directory / "release.tar.gz")


if __name__ == "__main__":
    assemble(Path(os.environ["RUNNER_TEMP"]))
