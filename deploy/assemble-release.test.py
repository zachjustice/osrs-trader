"""Rehearse the artifact handoff with a disposable checkout and stubbed GitHub API."""

import hashlib
import io
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tarfile
import tempfile
import unittest
import warnings
import zipfile


REPO = Path(__file__).resolve().parent.parent
COMMIT = "a" * 40


def artifact(entries):
    buffer = io.BytesIO()
    with zipfile.ZipFile(buffer, "w", zipfile.ZIP_DEFLATED) as archive:
        for key, value in entries:
            archive.writestr(key, value)
    return buffer.getvalue()


class Handoff(unittest.TestCase):
    def setUp(self):
        self.files = [("COMMIT", COMMIT + "\n"), ("bin/flip", "binary"),
                      ("web/dist/index.html", "website"), ("web/dist/assets/main.js", "script")]

    def run_release(self, *, entries=None, metadata=None, source=None, env=None, tamper=False, ok=False):
        data = artifact(self.files if entries is None else entries)
        digest = hashlib.sha256(data).hexdigest()
        info = {"id": 99, "name": f"quality-flipping-algorithm-123-2-{COMMIT}", "expired": False,
                "digest": "sha256:" + digest, "size_in_bytes": len(data),
                "workflow_run": {"id": 123, "repository_id": 7, "head_repository_id": 7,
                                 "head_branch": "main", "head_sha": COMMIT, **(source or {})},
                **(metadata or {})}
        with tempfile.TemporaryDirectory() as work:
            root = Path(work)
            (root / "metadata").write_text(json.dumps(info))
            (root / "download").write_bytes(data[:-1] + b"!" if tamper else data)
            api = root / "gh"
            api.write_text("""#!/bin/sh
case "$*" in
  'api repos/owner/repo/actions/artifacts/99') cat "$RUNNER_TEMP/metadata" ;;
  'api repos/owner/repo/actions/artifacts/99/zip') cat "$RUNNER_TEMP/download" ;;
  *) exit 1 ;;
esac
""")
            api.chmod(0o700)
            context = dict(PATH=work + os.pathsep + os.environ["PATH"], RUNNER_TEMP=work,
                           GITHUB_SHA=COMMIT, GITHUB_REPOSITORY="owner/repo", GITHUB_REPOSITORY_ID="7",
                           GITHUB_RUN_ID="123", GITHUB_RUN_ATTEMPT="2", ARTIFACT_ID="99",
                           ARTIFACT_DIGEST=digest)
            context.update(env or {})
            result = subprocess.run([sys.executable, "-I", "deploy/assemble-release.py"], cwd=REPO,
                                    env=context, capture_output=True, text=True)
            output = root / "release.tar.gz"
            if not ok:
                self.assertNotEqual(result.returncode, 0)
                self.assertFalse(output.exists())
                return
            self.assertEqual(result.returncode, 0, result.stderr)
            with tarfile.open(output) as release:
                self.assertTrue(release.getmember("bin/flip").mode & 0o111)
                self.assertNotIn("COMMIT", release.getnames())
                for name, value in self.files[1:]:
                    self.assertEqual(release.extractfile(name).read(), value.encode())
                for path in ["deploy/Caddyfile", "deploy/systemd/flip-web.service",
                             "deploy/validate-caddy.sh", "deploy/tmpfiles.d/flip-market.conf",
                             "deploy/sysusers.d/flip-market.conf"]:
                    self.assertEqual(release.extractfile(path).read(), (REPO / path).read_bytes())

    def test_application_and_independent_host_files(self):
        self.run_release(ok=True)

    def test_missing_or_mismatched_evidence(self):
        for field in ["ARTIFACT_ID", "ARTIFACT_DIGEST", "GITHUB_SHA"]:
            with self.subTest(field=field):
                self.run_release(env={field: ""})
        for field, value in [("id", 42), ("name", f"quality-flipping-algorithm-123-1-{COMMIT}"), ("expired", True),
                             ("digest", "sha256:" + "b" * 64), ("workflow_run", None)]:
            with self.subTest(field=field):
                self.run_release(metadata={field: value})
        for field, value in [("head_branch", "other"), ("head_sha", "b" * 40), ("id", 1),
                             ("head_repository_id", 8), ("repository_id", 8)]:
            with self.subTest(field=field):
                self.run_release(source={field: value})

    def test_altered_or_incomplete_download(self):
        self.run_release(tamper=True)
        self.run_release(entries=[("COMMIT", "b" * 40 + "\n"), *self.files[1:]])
        for missing in self.files[:3]:
            with self.subTest(missing=missing):
                self.run_release(entries=[entry for entry in self.files if entry != missing])

    def test_no_installer_files_or_unsafe_members(self):
        link = zipfile.ZipInfo("web/dist/link")
        link.external_attr = stat.S_IFLNK << 16
        for name in ["deploy/deploy-release.sh", "deploy/systemd/flip-web.service", "bin/other",
                     "/home/runner/file", "web/dist/../../deploy/Caddyfile", link]:
            with self.subTest(name=name):
                self.run_release(entries=[*self.files, (name, "unexpected")])
        with warnings.catch_warnings():
            warnings.simplefilter("ignore", UserWarning)
            self.run_release(entries=[*self.files, ("bin/flip", "duplicate")])


if __name__ == "__main__":
    unittest.main()
