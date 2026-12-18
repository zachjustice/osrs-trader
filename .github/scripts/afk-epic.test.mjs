// Run with node --test .github/scripts/afk-epic.test.mjs. No Docker, provider
// account, GitHub access or remote deployment is used by this rehearsal.
// Select just the multi-ticket run with --test-name-pattern="mixed epic".
// The fixture creates and removes its own HOME, Git origin and driver. It
// interrupts the real shell after a push and starts it again with the same
// checkout. For container isolation checks run agent-publisher.test.mjs
// separately with AGENT_TEST_IMAGE as documented alongside those tests.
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
  for (const name of ["go.mod", "go.sum", "web/package.json", "web/package-lock.json", "e2e/go.mod", "e2e/go.sum"]) {
    cpSync(new URL("../../" + name, import.meta.url), join(repo, name));
  }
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
  // Exercise the real setup path including the cold image build, cache and
  // runtime probe. Only the disposable executables can see this synthetic HOME.
  stub("claude", `
    [ ! -e "$HOME/no-claude" ] || exit 1
    case "$*" in "auth status") exit 0 ;; --help) echo --restricted ;; *) exit 1 ;; esac
  `);
  stub("codex", `
    [ ! -e "$HOME/no-codex" ] || exit 1
    case "$*" in "login status") exit 0 ;; "exec --help") echo --ignore-user-config ;; *) exit 1 ;; esac
  `);
  stub("docker", `
    case "$1" in
      info) [ -e "$HOME/no-memory" ] && echo linux 2 2054451712 || echo linux 2 4094451712 ;;
      image) [ "$2" = inspect ] ;;
      build) echo "sha256:${"a".repeat(64)}" > "$3" ;;
      run) [ ! -e "$HOME/no-isolation" ] ;;
      *) exit 1 ;;
    esac
  `);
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
  return { state, run, deny: key => writeFileSync(join(dir, "no-" + key), ""), pushes: () => read(file + ".pushes").trim().split("\n").filter(Boolean),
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

test("a mixed epic retains holds across interruption and merges independent work", context => {
  const f = epic(context, [
    { number: 5, editDuringWork: true },
    { number: 6, sensitive: true },
    { number: 7, blockedBy: [6] },
    { number: 8, ciFailure: true, interrupt: true },
    { number: 9 },
  ]);
  const stopped = f.run();
  assert.equal(stopped.signal, "SIGTERM", stopped.diagnostics);
  const result = f.run();
  assert.equal(result.status, 0, result.diagnostics);
  const [edited, sensitive, blocked, repaired, independent] = f.state();
  for (const held of [edited, sensitive]) {
    assert.ok(held.hold && held.notice && !held.created, result.diagnostics);
    assert.equal(held.work.length, 1);
  }
  assert.ok(!blocked.claimed && !blocked.pr && !blocked.work.length);
  assertMerged(repaired, result.diagnostics);
  assertMerged(independent, result.diagnostics);
  assert.equal(repaired.interrupted, repaired.created);
  assert.notEqual(repaired.created, repaired.merged);
  assert.deepEqual(repaired.work.filter(w => w.phase === "review").map(w => w.head),
    [repaired.created, repaired.merged]);
  assert.equal(independent.work[0].head, repaired.merged);
  assert.deepEqual(independent.work.map(w => w.engine), ["claude", "codex"]);
  assert.equal(f.main(), independent.merged);
  assert.equal(f.pushes().length, 3);
  const summary = result.output.split("last recorded outcomes").at(-1);
  assert.match(summary, /#5 held .*changed ticket inputs/);
  assert.match(summary, /#6 held .*sensitive/);
  assert.match(summary, /#7 blocked by open prerequisites/);
  assert.match(summary, /#8 merged PR #1008/);
  assert.match(summary, /#9 merged PR #1009/);
  const again = f.run();
  assert.equal(again.status, 0, again.diagnostics);
  assert.deepEqual(f.state(), [edited, sensitive, blocked, repaired, independent]);
  assert.equal(f.pushes().length, 3);
});

test("no-merge leaves a verified PR open and its base unchanged", context => {
  const f = epic(context, [{ number: 10 }]);
  const base = f.main();
  const result = f.run("--no-merge");
  const [t] = f.state();
  assert.equal(result.status, 0, result.diagnostics);
  assert.ok(!t.merged && !t.pr.isDraft && t.checks.at(-1).headSha === t.created);
  assert.equal(f.main(), base);
  assert.match(result.output, /#10 ready .*merge disabled by --no-merge/);
});

test("startup catches permissions, provider sign-in and unusable isolation or a small engine before claim", context => {
  const f = epic(context, [{ number: 11 }]);
  const check = f.run("--check");
  assert.equal(check.status, 0, check.diagnostics);
  for (const [key, reason] of [["isolation", /isolation check failed/], ["codex", /codex login/],
    ["claude", /claude auth login/], ["memory", /1959 MiB memory/], ["push", /write access/]]) {
    f.deny(key);
    const result = f.run();
    assert.equal(result.status, 1, result.diagnostics);
    assert.match(result.output, reason);
  }
  assert.ok(!f.state()[0].claimed && !f.pushes().length);
});
