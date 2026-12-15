// Run with node --test .github/scripts/afk-epic.test.mjs. No Docker, provider
// account, GitHub access or remote deployment is used by this rehearsal.
import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

const read = path => existsSync(path) ? readFileSync(path, "utf8") : "";
function epic(t, tickets) {
  const dir = realpathSync(mkdtempSync(join(tmpdir(), "afk-epic-")));
  t.after(() => rmSync(dir, { recursive: true, force: true }));
  const repo = join(dir, "driver");
  const origin = join(dir, "origin.git");
  const file = join(dir, "state.json");
  const tools = join(dir, "bin");
  mkdirSync(tools);
  mkdirSync(repo);
  const scripts = join(repo, ".github/scripts");
  for (const path of ["ticket-afk.sh", ".github/scripts", ".github/prompts", ".github/pull_request_template.md"]) {
    cpSync(new URL("../../" + path, import.meta.url), join(repo, path), { recursive: true });
  }
  cpSync(join(scripts, "fixtures/afk-epic-worker.mjs"), join(scripts, "agent-worker.mjs"));
  writeFileSync(join(scripts, "agent-setup.sh"), `echo sha256:${"a".repeat(64)}\n`);
  writeFileSync(join(repo, ".gitignore"), ".scratch/\n");
  writeFileSync(file, JSON.stringify(tickets.map(ticket => ({ work: [], comments: [], checks: [], ...ticket }))));
  const env = {
    HOME: dir, GIT_CONFIG_NOSYSTEM: "1", GIT_ALLOW_PROTOCOL: "file", PATH: tools + ":" + process.env.PATH,
    EPIC_ORIGIN: origin, EPIC_STATE: file, EPIC_SCRIPTS: scripts,
    REAL_GIT: execFileSync("which", ["git"], { encoding: "utf8" }).trim(),
    CI_POLL_INTERVAL: "1", CI_WAIT_LIMIT: "4", PHASE_CAP: "16",
  };
  const git = (...args) => execFileSync(env.REAL_GIT, args, { cwd: repo, env, encoding: "utf8" }).trim();
  git("init", "-q", "--bare", origin);
  git("init", "-q", "-b", "main");
  git("config", "user.email", "fixture@example.invalid");
  git("config", "user.name", "Fixture");
  git("add", ".");
  git("commit", "-qm", "base");
  git("remote", "add", "origin", origin);
  git("push", "-qu", "origin", "main");
  const stub = (name, body) => writeFileSync(join(tools, name), "#!/bin/sh\n" + body, { mode: 0o700 });
  stub("gh", 'exec node "$EPIC_SCRIPTS/fixtures/afk-epic.mjs" "$@"\n');
  stub("git", `
case " $* " in
  *" remote get-url "*" origin ") echo git@github.com:zachjustice/osrs-trader.git; exit 0 ;;
  *" push "*) echo "$*" >> "$EPIC_STATE.pushes" ;;
esac
exec "$REAL_GIT" "$@"
`);
  const state = () => JSON.parse(read(file));
  function run(...args) {
    const result = spawnSync("bash", ["-c", 'export EPIC_DRIVER_PID=$$; exec "$@"', "driver",
      "./ticket-afk.sh", "99", "--worktree-dir", join(dir, "worktrees"), ...args],
    { env, cwd: repo, encoding: "utf8", timeout: 600000 });
    const logs = tickets.map(({ number }) => read(join(repo, `.scratch/afk-logs/ticket-${number}.log`)));
    const output = result.stdout + result.stderr;
    const diagnostics = [output, ...logs, read(file + ".errors")].join("\n");
    assert.equal(read(file + ".errors"), "", diagnostics);
    return { ...result, output, diagnostics };
  }
  return { state, run, pushes: () => read(file + ".pushes").trim().split("\n").filter(Boolean),
    main: () => git("--git-dir", origin, "rev-parse", "main") };
}

function assertMerged(t, diagnostics) {
  assert.ok(t.merged, diagnostics);
  assert.equal(t.work.filter(w => w.phase === "review").at(-1)?.head, t.merged);
  assert.equal(t.checks.at(-1)?.headSha, t.merged);
  assert.equal(t.checks.at(-1)?.conclusion, "success");
  assert.doesNotMatch(JSON.stringify([t.pr, t.comments, t.notice]), /Private diagnostic/);
}

test("the unattended driver reviews repairs and merges only the verified commit", context => {
  const f = epic(context, [{ number: 1, reviewFix: true, ciFailure: true }]);
  const result = f.run();
  assert.equal(result.status, 0, result.diagnostics);
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.equal(t.merged, f.main());
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review", "fix", "review", "ci-fix", "review"]);
  assert.equal(new Set(t.work.filter(w => w.phase === "review").map(w => w.head)).size, 3);
  assert.equal(f.pushes().length, 3);
});

test("sensitive changes and unexpected PR heads prevent merge", context => {
  const f = epic(context, [{ number: 2, sensitive: true }, { number: 3, moveHead: true }]);
  const base = f.main();
  const result = f.run();
  const [sensitive, moved] = f.state();
  assert.ok(sensitive.hold && moved.hold && moved.created, result.diagnostics);
  assert.equal(sensitive.created, undefined);
  assert.ok(!f.pushes().some(line => line.includes("ticket/2")));
  assert.ok(!sensitive.merged && !moved.merged);
  assert.equal(f.main(), base);
});

test("interruption after push resumes with an unrelated PR open and no duplicate publication", context => {
  const f = epic(context, [{ number: 4, interrupt: true }]);
  const interrupted = f.run();
  assert.equal(interrupted.signal, "SIGTERM", interrupted.diagnostics);
  const resumed = f.run();
  const [t] = f.state();
  assertMerged(t, resumed.diagnostics);
  assert.equal(t.interrupted, t.merged);
  assert.equal(f.pushes().length, 1);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review"]);
});
