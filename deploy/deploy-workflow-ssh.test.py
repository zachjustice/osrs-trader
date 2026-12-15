#!/usr/bin/env python3
"""Run the Deploy step through real OpenSSH and SFTP on a disposable host.

Only the host's systemd boundary is simulated. The detached worker represents
the unit that must survive a lost runner transport. The same host, restricted
to classical key exchange, stands in for a peer that is not ready for
DEPLOY_SSH_KEX=required.
"""

import getpass
import json
import os
from pathlib import Path
import re
import shlex
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest


REPO = Path(__file__).resolve().parent.parent


def wait_for(predicate, description, timeout=15):
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline:
        if predicate():
            return
        time.sleep(0.05)
    raise AssertionError(f"timed out waiting for {description}")


def remote(case):
    command = shlex.split(os.environ["SSH_ORIGINAL_COMMAND"])
    if command == ["true"]:  # the preflight's whole session
        return
    config = json.loads((case / "config.json").read_text())
    if command == [config["sftp"]]:
        if config.get("fail_upload"):
            sys.exit(1)
        os.execv(command[0], command)
    if command[:2] == ["mktemp", "-d"]:
        (case / "upload").mkdir()
        print(case / "upload")
    elif command[:3] == ["sudo", "-n", "systemd-run"]:
        unit = next(arg for arg in command if arg.startswith("--unit="))[7:]
        with (case / "submissions").open("a") as log:
            log.write(unit + "\n")
        assert (case / "upload/release.tar.gz").read_bytes() == b"release fixture"
        assert (case / "upload/deploy-release.sh").read_bytes() == (
            REPO / "deploy/deploy-release.sh"
        ).read_bytes()
        subprocess.Popen(
            [sys.executable, __file__, "--unit", str(case)],
            start_new_session=True,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        wait_for(lambda: (case / "result").exists(), "host unit", timeout=30)
        sys.exit(int((case / "result").read_text()))
    elif command[:2] == ["systemctl", "is-active"]:
        assert command[2] == (case / "submissions").read_text().strip()
        (case / "probed").touch()
        if not (case / "result").exists():
            print("active")
        else:
            print("inactive")
            sys.exit(3)
    elif command[:2] == ["pgrep", "-f"]:
        sys.exit(1)
    elif command[0] == "journalctl":
        assert command[1] == "--unit=" + (case / "submissions").read_text().strip()
        print("deploy: private host diagnostic")
        print("deploy: finished" if (case / "result").read_text() == "0" else "deploy: backup failed")
    elif command[:2] == ["rm", "-rf"]:
        assert not (case / "submissions").exists() or (case / "result").exists(), "upload removed while host unit was active"
        assert command[2] == str(case / "upload")
        shutil.rmtree(case / "upload")
        (case / "removed").touch()
        if config.get("hold_cleanup"):
            wait_for(lambda: (case / "finish_cleanup").exists(), "cleanup release", timeout=30)
    else:
        raise AssertionError(f"unexpected remote command: {command}")


def unit(case):
    config = json.loads((case / "config.json").read_text())
    (case / "active").touch()
    if config["drop"]:
        wait_for(lambda: (case / "finish").exists(), "unit release", timeout=30)
    (case / "result").write_text(str(config["status"]))


# What DEPLOY_SSH_KEX=required offers, as deploy/ssh-policy.sh filters it for
# this client.
HYBRID_KEX = [kex for kex in ["mlkem768x25519-sha256", "sntrup761x25519-sha512",
                              "sntrup761x25519-sha512@openssh.com"]
              if kex in subprocess.run(["ssh", "-Q", "kex"], capture_output=True,
                                       text=True, check=True).stdout.split()]
CLASSICAL_KEX = "curve25519-sha256,curve25519-sha256@libssh.org,ecdh-sha2-nistp256"


class SSHHostCase(unittest.TestCase):
    # None keeps sshd's own key exchange list.
    server_kex = None

    def setUp(self):
        self.work = Path(tempfile.mkdtemp(prefix="flip-ssh-test.", dir="/tmp"))
        self.addCleanup(shutil.rmtree, self.work)
        self.ssh = shutil.which("ssh")
        self.scp = shutil.which("scp")
        sshd = shutil.which("sshd") or "/usr/sbin/sshd"
        sftp = next((p for p in ["/usr/libexec/sftp-server", "/usr/lib/openssh/sftp-server"]
                     if Path(p).exists()), None)
        self.assertIsNotNone(sftp, "OpenSSH sftp-server is required")
        for name in ["host", "identity"]:
            subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(self.work / name)], check=True)
        with socket.socket() as listener:
            listener.bind(("127.0.0.1", 0))
            self.port = listener.getsockname()[1]
        self.case = self.work / "host-state"
        self.case.mkdir()
        self.config = {"sftp": sftp, "drop": False, "status": 0}
        self.runner = self.work / ("long-runner-path-" * 5)
        self.runner.mkdir()
        (self.runner / "release.tar.gz").write_bytes(b"release fixture")
        force = shlex.join([sys.executable, str(Path(__file__).resolve()), "--remote", str(self.case)])
        (self.work / "sshd_config").write_text(f"""\
ListenAddress 127.0.0.1
Port {self.port}
HostKey {self.work}/host
PidFile {self.work}/sshd.pid
AuthorizedKeysFile {self.work}/identity.pub
StrictModes no
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
PermitRootLogin yes
AllowUsers {getpass.getuser()}
LogLevel VERBOSE
Subsystem sftp {sftp}
ForceCommand {force}
""" + (f"KexAlgorithms {self.server_kex}\n" if self.server_kex else ""))
        self.server_log = (self.work / "sshd.log").open("w")
        self.addCleanup(self.server_log.close)
        self.server = subprocess.Popen(
            [sshd, "-D", "-e", "-f", str(self.work / "sshd_config")],
            stdout=self.server_log, stderr=subprocess.STDOUT,
        )
        self.addCleanup(self.stop_server)

        def listening():
            if self.server.poll() is not None:
                self.fail((self.work / "sshd.log").read_text())
            try:
                with socket.create_connection(("127.0.0.1", self.port), timeout=0.1):
                    return True
            except OSError:
                return False

        wait_for(listening, "test sshd")
        # These adapters only route the fixed production destination to our
        # unprivileged loopback sshd. Both clients and authentication are real.
        adapters = self.work / "bin"
        adapters.mkdir()
        wrapper = f"""\
#!{sys.executable}
import json, os, re, subprocess, sys
from pathlib import Path
kind = Path(sys.argv[0]).name
args = [arg.replace('deploy@127.0.0.1', {getpass.getuser()!r} + '@127.0.0.1') for arg in sys.argv[1:]]
client = {{'ssh': {self.ssh!r}, 'scp': {self.scp!r}}}[kind]
if args[:1] == ['-Q']:
    os.execv(client, [client, *args])
status = subprocess.run([client, '-o', 'Port={self.port}', '-o', 'HostKeyAlias=127.0.0.1', *args]).returncode
control = next((arg.split('=', 1)[1] for arg in args if arg.startswith('ControlPath=')), None)
kex = next((arg.split('=', 1)[1] for arg in args if arg.startswith('-oKexAlgorithms=')), None)
pid = None
if control:
    check = subprocess.run([{self.ssh!r}, '-F', 'none', '-S', control, '-O', 'check', 'unused'], capture_output=True, text=True)
    match = re.search(r'pid=(\\d+)', check.stderr)
    pid = int(match[1]) if match else None
with open({str(self.work / 'clients.jsonl')!r}, 'a') as log:
    log.write(json.dumps({{'kind': kind, 'control': control, 'pid': pid, 'kex': kex}}) + '\\n')
sys.exit(status)
"""
        for name in ["ssh", "scp"]:
            (adapters / name).write_text(wrapper)
            (adapters / name).chmod(0o700)
        (adapters / "sleep").write_text("#!/bin/sh\nexec /bin/sleep 0.05\n")
        (adapters / "sleep").chmod(0o700)
        workflow = (REPO / ".github/workflows/release.yml").read_text()
        step = workflow.split("      - name: Deploy\n", 1)[1].split("        run: |\n", 1)[1]
        self.script = self.work / "deploy-step.sh"
        self.script.write_text("\n".join(line[10:] for line in step.splitlines()) + "\n")
        self.env = dict(os.environ, PATH=str(adapters) + os.pathsep + os.environ["PATH"],
                        RUNNER_TEMP=str(self.runner), DEPLOY_HOST="127.0.0.1",
                        DEPLOY_SSH_KEY=(self.work / "identity").read_text(),
                        DEPLOY_HOST_KEY=" ".join((self.work / "host.pub").read_text().split()[:2]),
                        COMMIT="d" * 40, GITHUB_RUN_ID="417", GITHUB_RUN_ATTEMPT="1")

    def preflight(self, *args):
        return subprocess.run(["bash", str(REPO / "deploy/ssh-kex-preflight.sh"), *args],
                              cwd=self.work, env=self.env, capture_output=True, text=True, timeout=20)

    def operator_args(self, host_key):
        """An operator's own connection: their identity and known_hosts. The
        ssh adapter supplies the port and host key alias."""
        known_hosts = self.work / "operator_known_hosts"
        known_hosts.write_text(f"127.0.0.1 {host_key}\n")
        return ["-F", "none", "-i", str(self.work / "identity"), "-o", "BatchMode=yes",
                "-o", f"UserKnownHostsFile={known_hosts}", "-o", "StrictHostKeyChecking=yes",
                f"{getpass.getuser()}@127.0.0.1"]

    def host_key(self):
        return " ".join((self.work / "host.pub").read_text().split()[:2])

    def wrong_host_key(self):
        return " ".join((self.work / "identity.pub").read_text().split()[:2])

    def stop_server(self):
        self.server.terminate()
        self.server.wait(timeout=5)

    def client_calls(self):
        path = self.work / "clients.jsonl"
        return [json.loads(line) for line in path.read_text().splitlines()] if path.exists() else []

    def run_attempt(self):
        (self.case / "config.json").write_text(json.dumps(self.config))
        output = (self.work / "output").open("w")
        self.addCleanup(output.close)
        process = subprocess.Popen(["bash", str(self.script)], cwd=REPO, env=self.env,
                                   stdout=output, stderr=subprocess.STDOUT)
        self.addCleanup(self.stop_attempt, process)
        return process

    def stop_attempt(self, process):
        (self.case / "finish").touch()
        (self.case / "finish_cleanup").touch()
        if process.poll() is None:
            process.terminate()
            process.wait(timeout=5)
        # Also clean up a master left by a failing implementation under test.
        for control in {call["control"] for call in self.client_calls()} - {None}:
            subprocess.run([self.ssh, "-F", "none", "-S", control, "-O", "exit", "unused"],
                           stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            shutil.rmtree(Path(control).parent, ignore_errors=True)

    def check_local_cleanup(self):
        calls = self.client_calls()
        controls = {call["control"] for call in calls}
        self.assertEqual(len(controls), 1)
        self.assertNotIn(None, controls)
        for control in controls:
            self.assertFalse(Path(control).parent.exists(), "control directory left behind")
        for pid in {call["pid"] for call in calls} - {None}:
            with self.assertRaises(ProcessLookupError, msg="master process left behind"):
                os.kill(pid, 0)
        self.assertEqual(list(self.runner.iterdir()), [self.runner / "release.tar.gz"], "local credentials left behind")

    def check_result(self, process, transports, status):
        actual = process.wait(timeout=20)
        output = (self.work / "output").read_text()
        self.assertEqual(actual, status, output + (self.work / "sshd.log").read_text())
        self.assertEqual((self.case / "submissions").read_text().splitlines(), ["flip-deploy-417-1"])
        self.assertTrue((self.case / "removed").exists(), "remote upload was not cleaned up")
        self.assertFalse((self.case / "upload").exists())
        self.assertNotIn("deploy: ", output)
        if status != 0:
            self.assertIn("Inspect the flip-deploy-417-1 journal on the production host.", output)
        authentications = (self.work / "sshd.log").read_text().count("Accepted publickey")
        self.assertEqual(authentications, transports, "authenticated SSH transport count")
        self.assertIn("scp", [call["kind"] for call in self.client_calls()])
        self.check_local_cleanup()



class DeploySSHTest(SSHHostCase):
    def test_healthy_attempt_uses_one_authenticated_transport(self):
        self.check_result(self.run_attempt(), transports=1, status=0)

    def test_failed_deploy_closes_master(self):
        self.config["status"] = 7
        self.check_result(self.run_attempt(), transports=1, status=7)

    def recover_after_drop(self, host_status):
        self.config.update(drop=True, status=host_status)
        process = self.run_attempt()
        wait_for(lambda: (self.case / "active").exists(), "host unit start")
        calls = self.client_calls()
        master = next(call for call in calls if call["pid"] is not None)
        control_dir = Path(master["control"]).parent
        self.assertEqual(control_dir.stat().st_mode & 0o777, 0o700)
        self.assertEqual((control_dir / "key").stat().st_mode & 0o777, 0o600)
        os.kill(master["pid"], signal.SIGKILL)
        wait_for(lambda: (self.case / "probed").exists(), "probe after reconnection")
        self.assertFalse((self.case / "result").exists(), "disconnect stopped the host unit")
        self.assertTrue((self.case / "upload/release.tar.gz").exists(), "active unit lost its upload")
        (self.case / "finish").touch()
        self.check_result(process, transports=2, status=0 if host_status == 0 else 1)

    def test_connection_loss_observes_original_successful_unit(self):
        self.recover_after_drop(host_status=0)

    def test_connection_loss_observes_original_failed_unit(self):
        self.recover_after_drop(host_status=7)

    def test_dead_master_during_cleanup_does_not_block_local_cleanup(self):
        self.config["hold_cleanup"] = True
        process = self.run_attempt()
        wait_for(lambda: (self.case / "removed").exists(), "remote upload cleanup")
        master = next(call for call in self.client_calls() if call["pid"] is not None)
        os.kill(master["pid"], signal.SIGKILL)
        self.check_result(process, transports=1, status=0)

    def test_upload_failure_closes_master_without_deployment(self):
        self.config["fail_upload"] = True
        process = self.run_attempt()
        self.assertNotEqual(process.wait(timeout=20), 0)
        self.assertFalse((self.case / "submissions").exists())
        self.assertTrue((self.case / "removed").exists())
        self.check_local_cleanup()

    def test_unpinned_host_key_is_rejected(self):
        self.env["DEPLOY_HOST_KEY"] = " ".join((self.work / "identity.pub").read_text().split()[:2])
        process = self.run_attempt()
        self.assertNotEqual(process.wait(timeout=20), 0)
        self.assertFalse((self.case / "upload").exists())
        self.assertIn("Host key verification failed", (self.work / "output").read_text())
        self.check_local_cleanup()

    def test_unauthorized_deploy_identity_is_rejected(self):
        self.env["DEPLOY_SSH_KEY"] = (self.work / "host").read_text()
        process = self.run_attempt()
        self.assertNotEqual(process.wait(timeout=20), 0)
        self.assertFalse((self.case / "upload").exists())
        self.assertIn("Permission denied", (self.work / "output").read_text())
        self.check_local_cleanup()

    def test_required_kex_deploys_over_a_hybrid_exchange(self):
        self.env["DEPLOY_SSH_KEX"] = "required"
        self.check_result(self.run_attempt(), transports=1, status=0)
        offers = {call["kex"] for call in self.client_calls()}
        # Every ssh and scp call, upload included, offered only hybrids.
        self.assertEqual(offers, {",".join(HYBRID_KEX)})

    def test_required_kex_still_rejects_unpinned_host_key(self):
        self.env.update(DEPLOY_SSH_KEX="required", DEPLOY_HOST_KEY=self.wrong_host_key())
        process = self.run_attempt()
        self.assertNotEqual(process.wait(timeout=20), 0)
        self.assertFalse((self.case / "upload").exists())
        self.assertIn("Host key verification failed", (self.work / "output").read_text())
        self.check_local_cleanup()

    def test_unknown_kex_policy_fails_before_connecting(self):
        self.env["DEPLOY_SSH_KEX"] = "hybrid"
        process = self.run_attempt()
        self.assertNotEqual(process.wait(timeout=20), 0)
        self.assertIn("DEPLOY_SSH_KEX must be preferred or required", (self.work / "output").read_text())
        self.assertEqual(self.client_calls(), [])

    def test_preflight_confirms_hybrid_deploy_connection(self):
        result = self.preflight()
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"ok   deploy@127.0.0.1 negotiated hybrid key exchange {HYBRID_KEX[0]}", result.stdout)
        self.assertEqual([call["kex"] for call in self.client_calls()], [",".join(HYBRID_KEX)])

    def test_preflight_confirms_hybrid_operator_connection(self):
        result = self.preflight(*self.operator_args(self.host_key()))
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"negotiated hybrid key exchange {HYBRID_KEX[0]}", result.stdout)

    def test_preflight_bypasses_an_existing_classical_operator_master(self):
        control = self.work / "operator-control"
        master = [self.ssh, "-f", "-N", "-F", "none", "-i", str(self.work / "identity"),
                  "-o", "BatchMode=yes", "-o", f"Port={self.port}",
                  "-o", "HostKeyAlias=127.0.0.1", "-o", f"UserKnownHostsFile={self.work / 'operator_known_hosts'}",
                  "-o", "StrictHostKeyChecking=yes", "-o", f"KexAlgorithms={CLASSICAL_KEX}",
                  "-o", "ControlMaster=yes", "-o", "ControlPersist=yes", "-o", f"ControlPath={control}",
                  f"{getpass.getuser()}@127.0.0.1"]
        (self.work / "operator_known_hosts").write_text(f"127.0.0.1 {self.host_key()}\n")
        subprocess.run(master, check=True)
        self.addCleanup(subprocess.run, [self.ssh, "-F", "none", "-S", str(control), "-O", "exit", "unused"],
                        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)

        operator = self.operator_args(self.host_key())
        result = self.preflight(*operator[:-1], "-o", "ControlMaster=auto", "-o", f"ControlPath={control}",
                                operator[-1])
        self.assertEqual(result.returncode, 0, result.stdout + result.stderr)
        self.assertIn(f"negotiated hybrid key exchange {HYBRID_KEX[0]}", result.stdout)

    def test_preflight_rejects_unpinned_host_key(self):
        self.env["DEPLOY_HOST_KEY"] = self.wrong_host_key()
        result = self.preflight()
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("did not present the pinned host key", result.stdout)
        self.assertNotIn("Accepted publickey", (self.work / "sshd.log").read_text())

    def test_preflight_rejects_unpinned_operator_host_key(self):
        result = self.preflight(*self.operator_args(self.wrong_host_key()))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("did not present the pinned host key", result.stdout)


class ClassicalOnlyHostTest(SSHHostCase):
    server_kex = CLASSICAL_KEX

    def test_preferred_kex_still_deploys(self):
        self.check_result(self.run_attempt(), transports=1, status=0)

    def test_required_kex_fails_before_upload(self):
        self.env["DEPLOY_SSH_KEX"] = "required"
        process = self.run_attempt()
        self.assertNotEqual(process.wait(timeout=20), 0)
        self.assertFalse((self.case / "upload").exists())
        self.assertIn("no matching key exchange method found", (self.work / "output").read_text())
        self.assertNotIn("Accepted publickey", (self.work / "sshd.log").read_text())
        self.check_local_cleanup()

    def test_preflight_explains_classical_only_host(self):
        result = self.preflight()
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn(f"deploy@127.0.0.1 offers no hybrid key exchange; its offer: {CLASSICAL_KEX}", result.stdout)
        self.assertIn("Keep DEPLOY_SSH_KEX=preferred", result.stdout)
        self.assertIn("sshd -T | grep kexalgorithms", result.stdout)

    def test_preflight_explains_classical_only_operator_host(self):
        result = self.preflight(*self.operator_args(self.host_key()))
        self.assertEqual(result.returncode, 1, result.stdout + result.stderr)
        self.assertIn("offers no hybrid key exchange", result.stdout)


if __name__ == "__main__":
    if len(sys.argv) > 1 and sys.argv[1] in ["--remote", "--unit"]:
        {"--remote": remote, "--unit": unit}[sys.argv[1]](Path(sys.argv[2]))
    else:
        unittest.main()
