// Probe the same image, isolation and resource limits as a real attempt.
import { spawnSync } from "node:child_process";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const options = ["run", "--rm", "--pull=never", "--network=none", "--read-only",
    "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=10001:10001",
    "--pids-limit=512", "--memory=4g", "--cpus=2", "--tmpfs=/tmp:rw,exec,nosuid,nodev,size=3g,mode=1777",
    "--entrypoint=/usr/bin/env"];
export const command = ["-i", "HOME=/tmp/home", "PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin",
    "LANG=C.UTF-8", "/bin/bash", "-euc"];

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  const image = process.argv[2];
  const probe = `
    [[ $(id -u) == 10001 && ! -e /var/run/docker.sock ]]
    mkdir /tmp/home
    for tool in git python3 tar go node npm java javac; do command -v "$tool" >/dev/null; done
    git init -q /tmp/home/test
  `;
  const result = spawnSync("docker", [...options, image, ...command, probe], { stdio: "inherit", timeout: 60000 });
  if (result.status !== 0) {
    console.error("Worker isolation check failed. Enable Linux containers with 2 CPUs and 4 GiB memory and rerun --check.");
    process.exitCode = 1;
  }
}
