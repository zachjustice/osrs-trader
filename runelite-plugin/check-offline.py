"""From the repository root, run python3 runelite-plugin/check-offline.py (3.11+, JDK 11).

Use the configured Clove step and a fresh Gradle home, then compile a
second copy of committed HEAD offline. No Clove registration is required.
"""

import os
from pathlib import Path
import subprocess
import tempfile
import tomllib

steps = tomllib.loads(Path(".clove.toml").read_text())["step"]
step = next(s for s in steps if s["name"] == "gradle-runelite-plugin")


def triggers(filename):
    return any(Path("runelite-plugin", filename).match(pattern) for pattern in step["watch"])


for path in ["gradle.lockfile", "gradle/verification-metadata.xml"]:
    if not triggers(path):
        raise SystemExit(f"Clove would miss a change to {path}")
if triggers("src/main/java/com/qualityflippingalgorithm/QfaPlugin.java"):
    raise SystemExit("A source change would trigger Gradle preparation")

with tempfile.TemporaryDirectory() as directory:
    root = Path(directory)
    env = dict(os.environ, GRADLE_USER_HOME=str(root / "gradle"))
    archive = subprocess.check_output(["git", "archive", "HEAD", "runelite-plugin"])
    for name in ["prepare", "offline"]:
        checkout = root / name
        checkout.mkdir()
        subprocess.run(["tar", "-xf", "-"], input=archive, cwd=checkout, check=True)
        if name == "prepare":
            subprocess.run(["sh", "-ec", step["warm"]], cwd=checkout, env=env, check=True)
        else:
            subprocess.run(["./gradlew", "--offline", "--no-daemon", "testClasses", "panelPreview"],
                           cwd=checkout / "runelite-plugin", env=env, check=True)
            png = checkout / "runelite-plugin/panel-preview.png"
            if not png.is_file() or not png.stat().st_size:
                raise SystemExit("The offline preview did not write an image")
