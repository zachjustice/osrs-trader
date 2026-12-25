// Run only on trusted driver revisions. The synthetic client lives exclusively
// in a temporary copy. No provider credentials or publication steps are needed.
import { execFileSync, spawnSync } from "node:child_process";
import { copyFileSync, cpSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

function invoke(job, dir, id, context) {
  function shell(script) {
    const request = { id: 1, method: "tools/call", params: { name: "shell",
      arguments: { script: "set -euo pipefail\n" + script } } };
    const args = [fileURLToPath(new URL("./agent-shell.mjs", import.meta.url)), id, join(dir, "marker")];
    if (context) args.push(context);
    if (job.prepared) args.push("clove");
    const reply = execFileSync(process.execPath, args,
      { input: JSON.stringify(request) + "\n", encoding: "utf8" });
    const result = JSON.parse(reply).result;
    if (!result || result.isError) throw Error(result?.content[0].text || "shell failed");
    return result.content[0].text;
  }
  shell(`test "$PWD" = /tmp/work
    test "$(git rev-parse HEAD)" = ${job.head}
    test "$(git rev-parse refs/remotes/origin/main)" = ${job.base}
    cat AGENTS.md >/dev/null
    echo ok >.scratch/probe && rm .scratch/probe`);
  mark("ready");
  const log = job.prompt ? shell(job.prompt) : "";
  mark("checked");
  const stats = shell(`cat /tmp/task/times
    cat /sys/fs/cgroup/memory.{max,peak,events}
    grep -E 'MemTotal|MemAvailable|SwapTotal|SwapFree' /proc/meminfo
    cat /proc/pressure/memory
    df -k /tmp | tail -1`);
  return { status: 0, log: JSON.stringify({ times, log, stats, prepared: job.prepared === true }), review: "" };
}

function instrument(source, dir) {
  for (const name of ["agent-shell.mjs", "worker-runtime.mjs", "review-findings.schema.json"])
    copyFileSync(join(source, name), join(dir, name));
  if (existsSync(join(source, "clove"))) cpSync(join(source, "clove"), join(dir, "clove"), { recursive: true });
  function edit(name, replacements) {
    let s = readFileSync(join(source, name), "utf8");
    for (const [key, replacement] of replacements) {
      if (s.split(key).length !== 2) throw Error("Unexpected driver at " + key);
      s = s.replace(key, () => replacement);
    }
    writeFileSync(join(dir, name), s);
  }
  const start = '  if (!["codex", "claude"].includes(provider))';
  const worker = readFileSync(join(source, "agent-worker.mjs"), "utf8");
  const hasClove = worker.includes("function archive(job, directory)");
  const bundle = hasClove ? 'function archive(job, directory) {' : '  copyFileSync(new URL("./agent-worker.py"';
  const tar = hasClove ? '  return execFileSync("tar",' : '  const response = isolated(';
  const unpack = hasClove ? '    exec(["-i"], setup' : '  try {\n    docker(["exec"';
  const eager = worker.includes("cp -R /opt/npm /tmp/home/.npm");
  const cache = eager ? "cp -R /opt/npm /tmp/home/.npm" : "exec python3 worker.py prepare";
  const prepare = '    const result = invoke(';
  const currentClient = 'import { invoke, workerExit } from "./agent-client.mjs";';
  const client = worker.includes(currentClient)
    ? currentClient : 'import { invoke } from "./agent-client.mjs";';
  edit("agent-worker.mjs", [
    [client, `
      import { fileURLToPath } from "node:url";
      const times = {};
      let origin;
      function mark(key) { times[key] = +(performance.now() - origin).toFixed(3); }
      const workerExit = ({ status }) => status;
      ${invoke.toString()}`],
    [start, '  origin = performance.now();\n' + start],
    [bundle, hasClove ? bundle + '\n  mark("bundle");' : '  mark("bundle");\n' + bundle],
    [tar, hasClove ? '  const input = execFileSync("tar",' : '  mark("tar"); times.bytes = input.length;\n' + tar],
    ...(hasClove ? [['maxBuffer: limit });\n}', 'maxBuffer: limit });\n  mark("tar"); times.bytes = input.length;\n  return input;\n}']] : []),
    [unpack, '  mark("started");\n' + unpack],
    ["&& tar -xf -", "&& { echo $EPOCHREALTIME >times; tar -xf -; }"],
    [cache, eager ? 'echo $EPOCHREALTIME >>times; ' + cache + '; echo $EPOCHREALTIME >>times' : 'echo $EPOCHREALTIME >>times; echo $EPOCHREALTIME >>times; ' + cache],
    [prepare, '    mark("prepared");\n' + prepare],
    [hasClove ? '} catch (error) {\n  // The error can carry' : '} catch (error) {',
      hasClove ? '} catch (error) {\n  console.error(error.message);\n  // The error can carry' : '} catch (error) {\n  console.error(error.message);'],
  ]);
  const unbundle = hasClove ? '    if not prepared or (TASK / "repo.bundle").exists():' : '    git("bundle", "unbundle", str(TASK / "repo.bundle"))';
  const reset = '    git("reset", "--hard", job["head"])';
  edit("agent-worker.py", [
    [unbundle, '    import time\n    a = time.monotonic()\n' + unbundle],
    [reset, '    b = time.monotonic()\n' + reset + `
    c = time.monotonic()
    with (TASK / "times").open("a") as f:
        print((b-a)*1000, (c-b)*1000, file=f)`],
  ]);
}

const [repo, ...variants] = process.argv.slice(2);
if (variants.length < 1) throw Error("Usage: node benchmark-worker.mjs disposable-clone control.json [candidate.json ...]");
const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8" }).trim();
const base = git("rev-parse", "origin/main");
const head = git("rev-parse", "HEAD");
const specs = variants.map(path => JSON.parse(readFileSync(path)));
const rounds = Number(process.env.PAIRS ?? 10);
for (let pair = 0; pair <= rounds; pair++) {
  for (const spec of pair % 2 ? specs : [...specs].reverse()) {
    const dir = mkdtempSync(join(tmpdir(), "bench-"));
    try {
      instrument(resolve(spec.driver, ".github/scripts"), dir);
      for (const [name, script] of Object.entries(spec.tasks)) {
        const revision = name === "first" || name === "repeat" ? base : head;
        if (git("rev-parse", "HEAD") !== revision) {
          if (spec.readOnly) throw Error("HEAD changed during the worker check");
          git("checkout", "-q", "--detach", revision);
        }
        const job = { ticket: "793", phase: "review", head: revision, base, baseBranch: "main", image: spec.image };
        writeFileSync(join(dir, "agent-task.json"), JSON.stringify(job));
        writeFileSync(join(dir, "prompt"), script);
        const run = spawnSync(process.execPath, [join(dir, "agent-worker.mjs"), "review", "codex",
          "fixture", "", join(dir, "prompt"), join(dir, "out")], { cwd: repo, encoding: "utf8",
          env: { PATH: process.env.PATH, HOME: process.env.HOME, RUNNER_TEMP: dir, DOCKER_CONTEXT: spec.context,
            ...(spec.clove ? { AGENT_CLOVE_PROFILE: spec.clove.profile, AGENT_CLOVE_DIR: spec.clove.directory } : {}) } });
        const result = run.status === 0 ? JSON.parse(run.stdout) : { failure: run.stderr };
        console.log(JSON.stringify({ pair, variant: spec.name, name, ...job, ...result }));
        if (run.status !== 0) throw Error("Worker failed");
      }
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  }
}
