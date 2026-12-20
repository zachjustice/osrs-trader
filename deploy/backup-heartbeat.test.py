"""Run the unit command with a stub publisher and real curl on loopback.

Only the main service invocation receives the simulated credential directory.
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
        start, = [line.split("=", 1)[1] for line in lines if line.startswith("ExecStart=")]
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
                    # Run the real success gate. Only the backup binary is replaced.
                    publisher = Path(work) / "flip"
                    publisher.write_text("""#!/bin/sh
test "$1 $2" = "journal backup" || exit 80
test "$7" = "--publish" || exit 81
exit "$PUBLISH_STATUS"
""")
                    publisher.chmod(0o700)
                    self.assertEqual(start.count("/opt/flip/bin/flip"), 1)
                    command = shlex.split(start.replace("/opt/flip/bin/flip", "./flip").replace("%d", work))
                    self.assertFalse(any(secret in arg for arg in command))

                    def service(publish_status=0):
                        result = subprocess.run(command, cwd=work, capture_output=True, timeout=15,
                                                env={"CURL_CA_BUNDLE": cert, "NO_PROXY": "*",
                                                     "PUBLISH_STATUS": str(publish_status), "PATH": os.defpath})
                        expected = b"" if publish_status else b"backup: published, sending heartbeat\n"
                        self.assertEqual(result.stdout + result.stderr, expected)
                        return result.returncode

                    self.assertEqual(service(42), 42)
                    self.assertEqual(server.received, [])
                    self.assertEqual(service(), 0)
                    self.assertEqual(server.received, ["/" + secret])
                    server.status = 503
                    self.assertEqual(service(), 22)  # curl --fail, after retries
                    self.assertEqual(len(server.received), 5)  # original, failure and three retries
                    config.write_text(f'url = "http://127.0.0.1:{server.server_port}/{secret}"\n')
                    self.assertNotEqual(service(), 0)
                    self.assertEqual(len(server.received), 5)
                    config.unlink()
                    self.assertNotEqual(service(), 0)
                    self.assertEqual(len(server.received), 5)
                finally:
                    server.shutdown()
                    thread.join()


if __name__ == "__main__":
    unittest.main()
