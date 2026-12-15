"""Run curl against a disposable TLS monitor. Simulate systemd's credential
directory and successful ExecStart gate, which require host verification.
"""
import http.server
import os
from pathlib import Path
import secrets
import shlex
import ssl
import subprocess
import tempfile
import threading
import unittest


class Monitor(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        self.server.received.append(self.path)
        body = self.path.encode()
        self.send_response(self.server.status)
        # Frame the response so curl need not rely on a TLS close_notify.
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


class Heartbeat(unittest.TestCase):
    def test_publication(self):
        unit = Path(__file__).with_name("systemd") / "flip-backup.service"
        lines = unit.read_text().replace("\\\n", " ").splitlines()
        post, = [line.split("=", 1)[1] for line in lines if line.startswith("ExecStartPost=")]
        with tempfile.TemporaryDirectory() as work:
            cert = str(Path(work) / "cert.pem")
            key = str(Path(work) / "key.pem")
            subprocess.run(["openssl", "req", "-x509", "-newkey", "rsa:2048", "-nodes",
                            "-days", "1", "-subj", "/CN=localhost", "-addext",
                            "subjectAltName=IP:127.0.0.1", "-keyout", key, "-out", cert],
                           check=True, stderr=subprocess.DEVNULL)
            credential, = [line.split("=", 1)[1] for line in lines if line.startswith("LoadCredential=")]
            self.assertEqual(Path(credential).name, credential)
            config = Path(work) / credential
            context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
            context.load_cert_chain(cert, key)
            with http.server.HTTPServer(("127.0.0.1", 0), Monitor) as server:
                server.socket = context.wrap_socket(server.socket, server_side=True)
                server.received = []
                server.status = 200
                thread = threading.Thread(target=server.serve_forever, daemon=True)
                thread.start()
                try:
                    secret = secrets.token_hex(20)
                    url = f"https://127.0.0.1:{server.server_port}/{secret}"
                    config.write_text(f'url = "{url}"\n')
                    config.chmod(0o600)
                    command = shlex.split(post.replace("%d", work))
                    self.assertNotIn(secret, " ".join(command))

                    def service(publish):
                        # systemd runs ExecStartPost only on a successful ExecStart.
                        result = subprocess.run([publish], check=False)
                        if result.returncode:
                            return result.returncode
                        result = subprocess.run(command, capture_output=True, timeout=15,
                                                env={"CURL_CA_BUNDLE": cert, "NO_PROXY": "*",
                                                     "PATH": os.defpath})
                        self.assertEqual(result.stdout + result.stderr, b"")
                        return result.returncode

                    self.assertNotEqual(service("false"), 0)
                    self.assertEqual(server.received, [])
                    self.assertEqual(service("true"), 0)
                    self.assertEqual(server.received, ["/" + secret])
                    server.status = 503
                    self.assertNotEqual(service("true"), 0)
                    self.assertEqual(len(server.received), 5)  # original, failure and three retries
                    config.write_text(f'url = "http://127.0.0.1:{server.server_port}/{secret}"\n')
                    self.assertNotEqual(service("true"), 0)
                    self.assertEqual(len(server.received), 5)
                    config.unlink()
                    self.assertNotEqual(service("true"), 0)
                    self.assertEqual(len(server.received), 5)
                finally:
                    server.shutdown()
                    thread.join()


if __name__ == "__main__":
    unittest.main()
