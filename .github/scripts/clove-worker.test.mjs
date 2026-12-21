import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { chmodSync, copyFileSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const cloveId = "a".repeat(64);
const standardId = "b".repeat(64);
const lab = "/var/tmp/flip-clove.fixture";

test("prepared and full bundle patches apply to the original ticket checkout", () => {
  execFileSync("python3", [fileURLToPath(new URL("./clove/worker-fixture.py", import.meta.url))], { stdio: "pipe" });
});

test("runner uses Clove only before provider work and falls back with a full bundle", t => {
  const dir = mkdtempSync(join(tmpdir(), "clove-worker-test-"));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const repo = join(dir, "repo");
  const bin = join(dir, "bin");
  mkdirSync(repo);
  mkdirSync(bin);
  const git = (...args) => execFileSync("git", args, { cwd: repo, encoding: "utf8",
    env: { ...process.env, GIT_CONFIG_GLOBAL: "/dev/null", GIT_CONFIG_NOSYSTEM: "1" } }).trim();
  git("init", "-q", "-b", "ticket/42");
  git("config", "user.name", "Fixture");
  git("config", "user.email", "fixture@example.invalid");
  git("commit", "--allow-empty", "-qm", "base");
  const base = git("rev-parse", "HEAD");
  git("update-ref", "refs/remotes/origin/main", base);
  git("commit", "--allow-empty", "-qm", "head");
  const head = git("rev-parse", "HEAD");
  copyFileSync(new URL("./fixtures/synthetic-client.mjs", import.meta.url), join(bin, "codex"));
  chmodSync(join(bin, "codex"), 0o700);
  const stub = `#!/usr/bin/env node
const fs = require('node:fs');
const cp = require('node:child_process');
const home = process.env.HOME;
const scenario = fs.readFileSync(home + '/scenario', 'utf8');
const log = value => fs.appendFileSync(home + '/trace', JSON.stringify(value) + '\\n');
let args = process.argv.slice(2);
if (process.argv[1].endsWith('colima')) {
  const action = ['register-attempt', 'start-auto', 'stop-attempt'].find(value => args.includes(value));
  const attempt = args[args.indexOf(action) + 1];
  log({ action, attempt });
  if (action === 'start-auto') {
    if (scenario === 'unavailable') process.exit(1);
    if (scenario === 'lost-response') { log({ action: 'allocated', attempt }); process.exit(1); }
    console.log('${cloveId}');
  }
  process.exit(0);
}
if (args[0] === '--context') args = args.slice(2);
if (args[0] === 'context') { console.log('colima-fixture'); process.exit(0); }
if (args[0] === 'run') { log({ action: 'standard-start' }); console.log('${standardId}'); process.exit(0); }
if (args[0] === 'rm') { log({ action: 'standard-stop' }); process.exit(0); }
if (args[0] !== 'exec') process.exit(1);
const candidate = args.includes('${cloveId}');
const guarded = args.some(arg => arg.includes('seccomp_rule_add_array'));
if (args.some(arg => arg.includes('worker.py prepare'))) {
  const archive = cp.execFileSync('tar', ['-tf', '-'], { input: fs.readFileSync(0), encoding: 'utf8' });
  log({ action: 'prepare', candidate, guarded, bundle: archive.includes('repo.bundle') });
  if (scenario === 'prepare-fails' && candidate) process.exit(1);
} else if (args.some(arg => arg.includes('worker.py collect'))) {
  log({ action: 'collect', candidate, guarded });
  if (scenario === 'collect-fails') process.exit(1);
  console.log(JSON.stringify({ patch: '', report: '' }));
} else {
  fs.readFileSync(0);
  log({ action: 'shell', candidate, guarded });
  console.log('fixture checks passed');
}
`;
  // The executables are standalone CommonJS scripts in a disposable directory.
  for (const name of ["docker", "colima"]) writeFileSync(join(bin, name), stub, { mode: 0o700 });
  const env = { ...process.env, HOME: dir, PATH: bin + delimiter + process.env.PATH, RUNNER_TEMP: dir,
    DOCKER_CONTEXT: "colima-fixture", AGENT_CLOVE_PROFILE: "fixture", AGENT_CLOVE_DIR: lab };
  delete env.DOCKER_HOST;
  const prompt = join(dir, "prompt");
  writeFileSync(prompt, "SYNTHETIC_RESPONSE\ntrue");
  function run(scenario, revision, expected, optIn = true) {
    git("reset", "--hard", revision);
    writeFileSync(join(dir, "scenario"), scenario);
    writeFileSync(join(dir, "trace"), "");
    writeFileSync(join(dir, "agent-task.json"), JSON.stringify({ ticket: "42", phase: "implement",
      head: revision, base, baseBranch: "main", image: "sha256:" + "0".repeat(64) }));
    const result = spawnSync(process.execPath, [fileURLToPath(new URL("./agent-worker.mjs", import.meta.url)),
      "implement", "codex", "fixture", "", prompt, join(dir, "out")], { cwd: repo, encoding: "utf8",
      env: { ...env, AGENT_CLOVE_PROFILE: optIn ? env.AGENT_CLOVE_PROFILE : "" } });
    assert.equal(result.status, expected, result.stderr);
    const trace = readFileSync(join(dir, "trace"), "utf8").trim().split("\n").map(JSON.parse);
    const tokens = trace.filter(entry => entry.attempt).map(entry => entry.attempt);
    if (optIn) {
      assert.ok(tokens.every(token => /^[0-9a-f]{32}$/.test(token)));
      assert.equal(new Set(tokens).size, 1, "cleanup uses the same attempt identity even without a container ID");
    }
    return trace.map(({ attempt, ...entry }) => entry);
  }
  const standard = [{ action: "standard-start" }, { action: "prepare", candidate: false, guarded: false, bundle: true },
    { action: "shell", candidate: false, guarded: false }, { action: "collect", candidate: false, guarded: false }, { action: "standard-stop" }];
  const candidate = bundle => [{ action: "register-attempt" }, { action: "start-auto" }, { action: "prepare", candidate: true, guarded: true, bundle },
    { action: "shell", candidate: true, guarded: true }, { action: "collect", candidate: true, guarded: true }, { action: "stop-attempt" }];
  assert.deepEqual(run("success", head, 0, false), standard);
  assert.deepEqual(run("success", base, 0), candidate(false));
  assert.deepEqual(run("success", head, 0), candidate(true));
  assert.deepEqual(run("unavailable", head, 0), [{ action: "register-attempt" }, { action: "start-auto" }, { action: "stop-attempt" }, ...standard]);
  assert.deepEqual(run("lost-response", head, 0), [{ action: "register-attempt" }, { action: "start-auto" },
    { action: "allocated" }, { action: "stop-attempt" }, ...standard]);
  assert.deepEqual(run("prepare-fails", head, 0), [...candidate(true).slice(0, 3), { action: "stop-attempt" }, ...standard]);
  assert.deepEqual(run("collect-fails", head, 77), candidate(true));
});
