"""Real Git fixture for the prepared checkout and full bundle paths."""
import importlib.util
import os
from pathlib import Path
import sys
import subprocess
import tempfile
import unittest
from unittest.mock import patch

sys.dont_write_bytecode = True
source = Path(__file__).resolve().parent.parent / "agent-worker.py"
spec = importlib.util.spec_from_file_location("worker", source)
worker = importlib.util.module_from_spec(spec)
spec.loader.exec_module(worker)


class Fixture(unittest.TestCase):
    def setUp(self):
        self.previous = Path.cwd()
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.repo = self.root / "repo"
        self.repo.mkdir()
        self.environment = patch.dict(os.environ, {"GIT_CONFIG_NOSYSTEM": "1", "GIT_CONFIG_GLOBAL": os.devnull})
        self.environment.start()
        self.git("init", "-q", "-b", "main")
        self.git("config", "user.name", "Fixture")
        self.git("config", "user.email", "fixture@example.invalid")
        self.git("config", "commit.gpgsign", "false")
        (self.repo / "web").mkdir()
        (self.repo / "hello").write_text("original\n")
        (self.repo / ".gitignore").write_text("node_modules/\n.scratch/\n")
        (self.repo / "web/package.json").write_text('{"name":"web","version":"1.0.0"}\n')
        (self.repo / "web/package-lock.json").write_text('{"name":"web","lockfileVersion":3,"packages":{}}\n')
        self.git("add", ".")
        self.git("commit", "-qm", "root")
        self.initial = self.git("rev-parse", "HEAD")
        self.git("switch", "-qc", "ticket/42")
        self.base = self.initial

    def tearDown(self):
        os.chdir(self.previous)
        self.temp.cleanup()
        self.environment.stop()

    def git(self, *args, cwd=None):
        return subprocess.check_output(["git", *args], cwd=cwd or self.repo, text=True).strip()

    def commit(self, path, text):
        (self.repo / path).write_text(text)
        self.git("commit", "-qam", "edit")

    def seed(self):
        self.git("update-ref", "refs/remotes/origin/main", self.base)
        seed = self.root / "base.git"
        self.git("init", "-q", "--bare", str(seed))
        bundle = self.root / "base.bundle"
        self.git("bundle", "create", str(bundle), "refs/remotes/origin/main")
        self.git("bundle", "unbundle", str(bundle), cwd=seed)
        worker.BASE_OBJECTS = seed / "objects"

    def prepare(self, prepared, phase="implement", corrupt=False):
        self.git("update-ref", "refs/remotes/origin/main", self.base)
        head = self.git("rev-parse", "HEAD")
        directory = Path(tempfile.mkdtemp(dir=self.root))
        worker.TASK = directory / "task"
        worker.TASK.mkdir()
        worker.WORK = directory / "work"
        bundle = worker.TASK / "repo.bundle"
        if prepared:
            if subprocess.run(["git", "merge-base", "--is-ancestor", head, self.base], cwd=self.repo).returncode != 0:
                self.git("bundle", "create", str(bundle), "HEAD", "^" + self.base)
            worker.WORK.mkdir()
            archive = subprocess.check_output(["git", "archive", self.base], cwd=self.repo)
            subprocess.run(["tar", "-xf", "-", "-C", worker.WORK], input=archive, check=True)
            dependencies = worker.WORK / "web/node_modules"
            dependencies.mkdir()
            (dependencies / ".package-lock.json").write_text('{"packages":{}}')
            if corrupt:
                (worker.WORK / "hello").write_text("corrupted")
        else:
            self.git("bundle", "create", str(bundle), "HEAD", "refs/remotes/origin/main")
        job = {"ticket": "42", "phase": phase, "head": head, "base": self.base, "baseBranch": "main", "prepared": prepared}
        worker.prepare(job)
        self.assertEqual(worker.git("rev-parse", "HEAD"), head)
        self.assertEqual(worker.git("rev-parse", "origin/main"), self.base)
        return job

    def edit_patch(self, prepared, phase="implement"):
        job = self.prepare(prepared, phase)
        if phase == "conflict":
            self.assertTrue(worker.git("ls-files", "-u"))
        Path("hello").write_text("resolution\n")
        worker.git("add", "hello")
        worker.git("commit", "-qm", "resolve")
        if phase == "conflict":
            self.assertEqual(worker.git("rev-parse", "HEAD^2"), self.base)
        return worker.collect(job, subprocess.CompletedProcess([], 0, stdout=""))["patch"]

    def assert_patches_apply(self, phase="implement"):
        for prepared in (False, True):
            with self.subTest(prepared=prepared):
                diff = self.edit_patch(prepared, phase)
                # The source repo stays on the ticket while the worker commits its edit.
                target = Path(tempfile.mkdtemp(dir=self.root))
                hello = target / "hello"
                hello.write_bytes((self.repo / "hello").read_bytes())
                result = subprocess.run(["git", "apply", "-"], cwd=target, input=diff,
                                        text=True, capture_output=True)
                self.assertEqual(result.returncode, 0, result.stderr)
                self.assertEqual(hello.read_text(), "resolution\n")

    def test_equal_head_reuses_snapshot_without_bundle(self):
        self.seed()
        self.assert_patches_apply()
        self.assertFalse((worker.TASK / "repo.bundle").exists())
        self.assertTrue(Path("web/node_modules/.package-lock.json").is_file())

    def test_ancestor_head_uses_base_objects_without_bundle(self):
        self.git("switch", "-q", "main")
        self.commit("hello", "advanced base\n")
        self.base = self.git("rev-parse", "HEAD")
        self.git("switch", "-q", "ticket/42")
        self.seed()
        self.assert_patches_apply()
        self.assertFalse((worker.TASK / "repo.bundle").exists())

    def test_delta_and_conflict_preserve_patch(self):
        self.commit("hello", "ticket\n")
        self.git("switch", "-q", "main")
        self.commit("hello", "base\n")
        self.base = self.git("rev-parse", "HEAD")
        self.git("switch", "-q", "ticket/42")
        self.seed()
        self.assert_patches_apply("conflict")

    def test_each_changed_manifest_installs_offline(self):
        self.seed()
        for name in ("package.json", "package-lock.json"):
            with self.subTest(name=name):
                self.git("reset", "--hard", self.base)
                self.commit("web/" + name, (self.repo / "web" / name).read_text().rstrip() + "\n\n")
                # Track only npm invocation, while all Git commands run for real.
                real_run = subprocess.run
                installs = []
                def run(args, **kwargs):
                    if args[0] == "npm":
                        installs.append(args)
                        return subprocess.CompletedProcess(args, 0)
                    return real_run(args, **kwargs)
                with patch.object(worker.subprocess, "run", side_effect=run):
                    self.prepare(True)
                self.assertEqual(installs, [["npm", "ci", "--offline", "--ignore-scripts"]])

    def test_executable_install_inputs_fall_back_before_running_npm(self):
        self.seed()
        inputs = {
            "web/package.json": '{"scripts":{"preinstall":"setsid sh mutate.sh &"}}',
            "web/package-lock.json": '{"lockfileVersion":3,"packages":{"node_modules/example":{"hasInstallScript":true}}}',
        }
        for path, contents in inputs.items():
            with self.subTest(path=path):
                self.git("reset", "--hard", self.base)
                self.commit(path, contents)
                real_run = subprocess.run
                def run(args, **kwargs):
                    self.assertNotEqual(args[0], "npm", "must not run ticket lifecycle code before provider")
                    return real_run(args, **kwargs)
                with patch.object(worker.subprocess, "run", side_effect=run):
                    with self.assertRaisesRegex(RuntimeError, "needs explicit worker execution"):
                        self.prepare(True)

    def test_implicit_node_gyp_falls_back_before_running_npm(self):
        self.seed()
        (self.repo / "web/binding.gyp").write_text("{}")
        self.git("add", "web/binding.gyp")
        self.git("commit", "-qm", "implicit node-gyp")
        with self.assertRaisesRegex(RuntimeError, "needs explicit worker execution"):
            self.prepare(True)

    def test_removing_seed_lifecycle_still_requires_explicit_install(self):
        self.git("switch", "-q", "main")
        self.commit("web/package.json", '{"name":"web","scripts":{"preinstall":"sh build.sh"}}')
        self.base = self.git("rev-parse", "HEAD")
        self.git("switch", "-q", "ticket/42")
        self.git("reset", "--hard", self.base)
        self.commit("web/package.json", '{"name":"web"}')
        self.seed()
        with self.assertRaisesRegex(RuntimeError, "needs explicit worker execution"):
            self.prepare(True)

    def test_installed_manifest_detects_unreported_lifecycle(self):
        self.seed()
        self.commit("web/package-lock.json", (self.repo / "web/package-lock.json").read_text() + "\n")
        real_run = subprocess.run
        def run(args, **kwargs):
            if args[0] == "npm":
                self.assertIn("--ignore-scripts", args)
                deps = worker.WORK / "web/node_modules"
                (deps / "example").mkdir()
                (deps / "example/package.json").write_text('{"scripts":{"postinstall":"sh mutate.sh"}}')
                (deps / ".package-lock.json").write_text('{"packages":{"node_modules/example":{}}}')
                return subprocess.CompletedProcess(args, 0)
            return real_run(args, **kwargs)
        with patch.object(worker.subprocess, "run", side_effect=run):
            with self.assertRaisesRegex(RuntimeError, "Installed packages need explicit worker execution"):
                self.prepare(True)

    def test_install_cannot_move_requested_refs(self):
        self.seed()
        self.commit("web/package.json", (self.repo / "web/package.json").read_text() + "\n")
        real_run = subprocess.run
        for ref in ("HEAD", "origin/main"):
            with self.subTest(ref=ref):
                def run(args, **kwargs):
                    if args[0] == "npm":
                        mutation = ["git", "commit", "--allow-empty", "-qm", "lifecycle"] if ref == "HEAD" else ["git", "update-ref", "refs/remotes/origin/main", "HEAD"]
                        real_run(mutation, cwd=worker.WORK, check=True)
                        return subprocess.CompletedProcess(args, 0)
                    return real_run(args, **kwargs)
                with patch.object(worker.subprocess, "run", side_effect=run):
                    with self.assertRaisesRegex(RuntimeError, "refs differ from task"):
                        self.prepare(True)

    def test_invalid_seed_rejected(self):
        self.seed()
        with self.assertRaisesRegex(RuntimeError, "differs from pinned base"):
            self.prepare(True, corrupt=True)


if __name__ == "__main__":
    unittest.main()
