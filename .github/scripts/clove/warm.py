"""Called by trusted Clove setup in the golden checkout."""
import json
import os
from pathlib import Path
import subprocess

HOME = Path.home()
meta = json.loads((HOME / "metadata.json").read_text())
options = meta["options"].copy()
options[options.index("--user=10001:10001")] = f"--user={os.getuid()}:{os.getgid()}"
subprocess.run(["docker", *options, "--mount", f"type=bind,src={Path.cwd()},dst=/tmp/work",
                meta["image"], *meta["command"][:-2],
                "python3", "-I", "-c", (HOME / "guard.py").read_text(), "--exec", *meta["command"][-2:],
                "mkdir /tmp/home; cd /tmp/work/web; "
                "export PATH=/opt/agent/bin:$PATH npm_config_offline=true npm_config_cache=/tmp/home/.npm; "
                "agent-web-install"], check=True)
