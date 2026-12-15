// Each provider attempt starts from the same immutable input. No bind mounts,
// shared Git directory, inherited environment, Docker socket, or network.
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { invoke } from "./agent-client.mjs";

const limit = 128 * 1024 * 1024;
const text = file => readFileSync(file, "utf8");
const json = file => JSON.parse(text(file));
const write = (file, value) => writeFileSync(file, value, { mode: 0o600 });

function exchange(job, directory) {
  const id = createHash("sha256").update(JSON.stringify(job)).digest("hex");
  const out = join(process.env.AGENT_EXCHANGE_DIR, id);
  mkdirSync(out, { recursive: true, mode: 0o700 });
  write(join(out, "job.json"), JSON.stringify(job, null, 2));
  copyFileSync(join(directory, "repo.bundle"), join(out, "repo.bundle"));
  copyFileSync(join(directory, "schema.json"), join(out, "schema.json"));
  const proposal = join(out, "proposal.sh");
  if (!existsSync(proposal)) {
    throw new Error(`Supervised exchange pending. Review ${out} and supply proposal.sh.`);
  }
  return text(proposal);
}

function docker(args, input) {
  return execFileSync("docker", args, { input, encoding: "utf8", maxBuffer: limit,
    timeout: 3600000, stdio: ["pipe", "pipe", "pipe"] });
}

function isolated(job, directory, input) {
  const options = ["run", "--rm", "--pull=never", "--network=none", "--read-only",
    "--cap-drop=ALL", "--security-opt=no-new-privileges", "--user=10001:10001",
    "--pids-limit=512", "--memory=4g", "--cpus=2", "--tmpfs=/tmp:rw,exec,nosuid,nodev,size=3g,mode=1777",
    "--entrypoint=/usr/bin/env"];
  const command = ["-i", "HOME=/tmp/home", "PATH=/usr/local/go/bin:/usr/local/bin:/usr/bin:/bin",
    "LANG=C.UTF-8", "/bin/bash", "-euc"];
  const setup = "mkdir /tmp/home /tmp/task && cd /tmp/task && tar -xf -";
  if (job.exchange || process.env.CI_TRIAL || job.purpose === "ci-trial") {
    return JSON.parse(docker([...options, "-i", job.image, ...command, setup + " && exec python3 worker.py"], input));
  }
  // A fresh container lives for at most one attempt, including after a driver
  // crash. No mounts, docker socket or provider credentials cross the boundary.
  const id = docker([...options, "-d", job.image, ...command, "exec sleep 3700"]).trim();
  if (!/^[0-9a-f]{64}$/.test(id)) throw new Error("Invalid worker");
  try {
    docker(["exec", "-i", id, "/usr/bin/env", ...command, setup +
      " && if test -d /opt/npm; then cp -R /opt/npm /tmp/home/.npm; fi; exec python3 worker.py prepare"], input);
    const result = invoke(job, directory, id);
    const changes = result.status === 0 && job.mode !== "review"
      ? JSON.parse(docker(["exec", "-w", "/tmp/task", id, "/usr/bin/env", ...command, "exec python3 worker.py collect"]))
      : { patch: "", report: "" };
    return { ...changes, ...result };
  } finally {
    docker(["rm", "-f", id]);
  }
}

function attempt(directory) {
  const [, , mode, provider, model, effort, prompt, output] = process.argv;
  const scope = json(join(process.env.RUNNER_TEMP, "agent-task.json"));
  const job = { ...scope, mode, provider, model, effort, prompt: text(prompt) };
  if (!/^sha256:[a-f0-9]{64}$/.test(job.image)) throw new Error("Pin a local AGENT_IMAGE by image ID.");
  if (!["codex", "claude"].includes(provider)) throw new Error("Unknown provider.");
  execFileSync("git", ["bundle", "create", join(directory, "repo.bundle"), "HEAD",
    `refs/remotes/origin/${job.baseBranch}`], { stdio: "ignore" });
  copyFileSync(new URL("./agent-worker.py", import.meta.url), join(directory, "worker.py"));
  copyFileSync(new URL("./review-findings.schema.json", import.meta.url), join(directory, "schema.json"));
  if (job.phase === "research") {
    mkdirSync(join(directory, "data"));
    for (const { name, sha256 } of job.data) {
      const input = readFileSync(join(process.env.AGENT_DATA_DIR, name));
      if (createHash("sha256").update(input).digest("hex") !== sha256) throw new Error("Research input changed.");
      write(join(directory, "data", name), input);
    }
  }
  if (job.exchange) job.proposal = exchange(job, directory);
  write(join(directory, "job.json"), JSON.stringify(job));

  const input = execFileSync("tar", ["-C", directory, "-cf", "-", "."],
    { env: { ...process.env, COPYFILE_DISABLE: "1" }, maxBuffer: limit });
  const response = isolated(job, directory, input);
  const { status, log, review, patch, report } = response;
  if (![log, review, patch, report].every(value => typeof value === "string")
      || !Number.isInteger(status) || status < 0 || status > 255) throw new Error("Invalid worker response.");
  write(join(process.env.RUNNER_TEMP, "agent-changes.json"), JSON.stringify({ patch, report }));
  if (mode === "review") write(output, review);
  process.stdout.write(log);
  process.exitCode = status > 74 ? 1 : status;
}

const directory = mkdtempSync(join(tmpdir(), "ticket-worker-"));
try {
  attempt(directory);
} catch (error) {
  console.error(error.message.startsWith("Supervised exchange") ? error.message
    : "The isolated worker is unavailable or returned invalid output. Check Docker and run bash .github/scripts/agent-setup.sh.");
  process.exitCode = 77;
} finally {
  rmSync(directory, { recursive: true, force: true });
}
