// Each provider attempt starts from the same immutable input. Clove may mount
// only a private guest snapshot and read-only base objects; all other workers
// use private tmpfs. No host checkout, Docker socket, or network crosses in.
import { execFileSync, spawnSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { copyFileSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { options, command } from "./worker-runtime.mjs";
import { invoke, workerExit } from "./agent-client.mjs";
import { guardedCommand, guest, selectClove } from "./clove/transport.mjs";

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

function isolated(job, directory, input, clove) {
  const setup = "mkdir /tmp/home /tmp/task && cd /tmp/task && tar -xf -";
  if (job.exchange) {
    return JSON.parse(docker([...options, "-i", job.image, ...command, setup + " && exec python3 worker.py"], input));
  }
  let id;
  const attempt = clove && randomUUID().replaceAll("-", "");
  let prepared = false;
  const exec = (args, script, data) => {
    const bash = [...command.slice(-2), script];
    return docker([...(clove ? ["--context", clove.context] : []), "exec", ...args, id,
      "/usr/bin/env", ...command.slice(0, -2), ...(clove ? guardedCommand(bash) : bash)], data);
  };
  try {
    if (clove) guest(clove.profile, clove.directory, "register-attempt", attempt);
    id = clove ? guest(clove.profile, clove.directory, "start-auto", attempt, job.base, job.image, clove.version)
      : docker([...options, "-d", job.image, ...command, "exec sleep 3700"]).trim();
    if (!/^[0-9a-f]{64}$/.test(id)) throw new Error("Invalid worker");
    exec(["-i"], setup + " && exec python3 worker.py prepare", input);
    prepared = true;
    const result = invoke(job, directory, id, clove?.context);
    const changes = result.status === 0 && job.mode !== "review"
      ? JSON.parse(exec(["-w", "/tmp/task"], "exec python3 worker.py collect"))
      : { patch: "", report: "" };
    return { ...changes, ...result };
  } catch (error) {
    // Only a failed preparation can fall back. Never replay a provider or
    // discard its outcome if collection, review or cleanup fails afterwards.
    if (!clove || prepared) throw error;
    console.error("Clove preparation unavailable; starting a standard worker.");
  } finally {
    if (clove) {
      // The guest may have started a container even if its SSH response was
      // lost. Cleanup always uses the host's one-shot admission identity.
      try { guest(clove.profile, clove.directory, "stop-attempt", attempt); }
      catch (error) {
        console.error("Clove cleanup failed; reap the guest before reuse (workers expire after one hour).");
        if (prepared) throw error;
      }
    } else if (/^[0-9a-f]{64}$/.test(id || "")) docker(["rm", "-f", id]);
  }
}

function bundle(job, directory, incremental) {
  const path = join(directory, "repo.bundle");
  rmSync(path, { force: true });
  if (incremental && spawnSync("git", ["merge-base", "--is-ancestor", job.head, job.base], { stdio: "ignore" }).status === 0) return;
  execFileSync("git", ["bundle", "create", path, "HEAD",
    incremental ? `^${job.base}` : `refs/remotes/origin/${job.baseBranch}`], { stdio: "ignore" });
}

function archive(job, directory) {
  write(join(directory, "job.json"), JSON.stringify(job));
  return execFileSync("tar", ["-C", directory, "-cf", "-", "."],
    { env: { ...process.env, COPYFILE_DISABLE: "1" }, maxBuffer: limit });
}

function attempt(directory) {
  const [, , mode, provider, model, effort, prompt, output] = process.argv;
  const scope = json(join(process.env.RUNNER_TEMP, "agent-task.json"));
  const job = { ...scope, mode, provider, model, effort, prompt: text(prompt) };
  if (!/^sha256:[a-f0-9]{64}$/.test(job.image)) throw new Error("Pin a local AGENT_IMAGE by image ID.");
  if (!["codex", "claude"].includes(provider)) throw new Error("Unknown provider.");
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
  let clove;
  try { clove = selectClove(job); }
  catch { console.error("Clove configuration unavailable; using standard worker."); }
  let response;
  if (clove) {
    try { bundle(job, directory, true); }
    catch { clove = undefined; console.error("Clove delta unavailable; using standard worker."); }
    if (clove) {
      const candidate = { ...job, prepared: true };
      let input;
      try { input = archive(candidate, directory); }
      catch { console.error("Clove archive unavailable; using standard worker."); }
      if (input) response = isolated(candidate, directory, input, clove);
    }
  }
  if (!response) {
    bundle(job, directory, false);
    if (job.exchange) job.proposal = exchange(job, directory);
    response = isolated(job, directory, archive(job, directory));
  }
  const { status, log, review, patch, report } = response;
  if (![log, review, patch, report].every(value => typeof value === "string")
      || !Number.isInteger(status) || status < 0 || status > 255) throw new Error("Invalid worker response.");
  write(join(process.env.RUNNER_TEMP, "agent-changes.json"), JSON.stringify({ patch, report }));
  if (mode === "review") write(output, review);
  process.stdout.write(log);
  process.exitCode = workerExit(response);
}

const directory = mkdtempSync(join(tmpdir(), "ticket-worker-"));
try {
  attempt(directory);
} catch (error) {
  // The error can carry container output, so its detail stays in private scratch.
  let detail = "";
  try {
    detail = join(process.env.RUNNER_TEMP, "worker-error.txt");
    rmSync(detail, { force: true }); // mode applies only on create
    write(detail, `${error.stack || error}\n${error.stderr || ""}`);
  } catch { detail = ""; /* Keep the pause status. */ }
  console.error(error.message.startsWith("Supervised exchange") ? error.message
    : `The isolated worker is unavailable or returned invalid output. ${detail ? `See ${detail}, check` : "Check"} Docker and run bash .github/scripts/agent-setup.sh.`);
  process.exitCode = 77;
} finally {
  rmSync(directory, { recursive: true, force: true });
}
