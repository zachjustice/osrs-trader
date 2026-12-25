// Run with node --test .github/scripts/afk-epic.test.mjs. No Docker, provider
// account, GitHub access or remote deployment is used by this rehearsal.
// Select just the multi-ticket run with --test-name-pattern="mixed epic".
// The fixture creates and removes its own HOME, Git origin and driver. It
// interrupts the real shell after a push and starts it again with the same
// checkout. For container isolation checks run agent-publisher.test.mjs
// separately with AGENT_TEST_IMAGE as documented alongside those tests.
import assert from "node:assert/strict";
import { createHash } from "node:crypto";
import { execFileSync, spawnSync } from "node:child_process";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, realpathSync, rmSync, utimesSync, writeFileSync } from "node:fs";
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
  for (const name of ["go.mod", "go.sum", "web/package.json", "web/package-lock.json", "e2e/go.mod", "e2e/go.sum",
    "runelite-plugin/build.gradle", "runelite-plugin/settings.gradle", "runelite-plugin/gradlew",
    "runelite-plugin/gradle.lockfile", "runelite-plugin/gradle/verification-metadata.xml",
    "runelite-plugin/gradle/wrapper/gradle-wrapper.jar", "runelite-plugin/gradle/wrapper/gradle-wrapper.properties"]) {
    cpSync(new URL("../../" + name, import.meta.url), join(repo, name));
  }
  writeFileSync(join(repo, ".gitignore"), ".scratch/\n");
  mkdirSync(join(repo, "internal/rehearsal"), { recursive: true });
  writeFileSync(join(repo, "internal/rehearsal/shared.txt"), "original\n");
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
      build)
        test ! -e "$4/runelite-plugin/src" || exit 1
        test ! -e "$4/runelite-plugin/gradle.properties" || exit 1
        echo built >> "$HOME/builds"
        echo "sha256:${"a".repeat(64)}" > "$3" ;;
      run) [ ! -e "$HOME/no-isolation" ] ;;
      *) exit 1 ;;
    esac
  `);
  stub("git", `
case " $* " in
  *" remote get-url "*" origin ") echo git@github.com:zachjustice/quality-flipping-algorithm.git; exit 0 ;;
  *" push "*) echo "$*" >> "$EPIC_STATE.pushes" ;;
  *" fetch --quiet origin +refs/heads/main:refs/remotes/origin/main "*)
    if [ -e "$HOME/advance-on-fetch" ] && [ ! -e "$HOME/fetch-advanced" ]; then
      "$REAL_GIT" "$@" || exit $?
      base=$("$REAL_GIT" --git-dir "$EPIC_ORIGIN" rev-parse main)
      tree=$("$REAL_GIT" --git-dir "$EPIC_ORIGIN" rev-parse "$base^{tree}")
      next=$("$REAL_GIT" --git-dir "$EPIC_ORIGIN" -c user.name=Fixture -c user.email=fixture@example.invalid commit-tree "$tree" -p "$base" -m "Advance during fetch")
      "$REAL_GIT" --git-dir "$EPIC_ORIGIN" update-ref refs/heads/main "$next" "$base"
      touch "$HOME/fetch-advanced"
      exit 0
    fi ;;

  *" merge --ff-only --no-overwrite-ignore "*)
    for last; do :; done
    if [ -e "$HOME/interrupt-integration" ] && [ ! -e "$HOME/integration-interrupted" ] &&
       "$REAL_GIT" show -s --format=%s "$last" 2>/dev/null | grep -qx "Merge main into ticket"; then
      touch "$HOME/integration-interrupted"
      kill -TERM "$EPIC_DRIVER_PID"
      exit 1
    fi ;;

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
  function advance() {
    const base = git("--git-dir", origin, "rev-parse", "main");
    const tree = git("--git-dir", origin, "rev-parse", base + "^{tree}");
    const advanced = git("--git-dir", origin, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
      "commit-tree", tree, "-p", base, "-m", "Concurrent merge");
    git("--git-dir", origin, "update-ref", "refs/heads/main", advanced, base);
    return advanced;
  }
  function renameSharedOnMain() {
    const base = git("--git-dir", origin, "rev-parse", "main");
    const treeEnv = { ...env, GIT_INDEX_FILE: join(dir, "main-rename-index") };
    const treeGit = (...args) => execFileSync(env.REAL_GIT, ["--git-dir", origin, ...args],
      { env: treeEnv, encoding: "utf8" }).trim();
    treeGit("read-tree", base);
    const blob = treeGit("rev-parse", base + ":internal/rehearsal/shared.txt");
    execFileSync(env.REAL_GIT, ["--git-dir", origin, "update-index", "--index-info"], {
      env: treeEnv, input: "0 " + "0".repeat(40) + "\tinternal/rehearsal/shared.txt\n",
    });
    treeGit("update-index", "--add", "--cacheinfo", "100644", blob, ".github/sensitive.txt");
    const tree = treeGit("write-tree");
    const next = treeGit("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit-tree", tree, "-p", base, "-m", "Rename file on main");
    treeGit("update-ref", "refs/heads/main", next, base);
  }
  function indexHash(number) {
    const wt = join(dir, "worktrees", "osrs-ticket-" + number);
    const index = git("-C", wt, "rev-parse", "--path-format=absolute", "--git-path", "index");
    return createHash("sha256").update(readFileSync(index)).digest("hex");
  }
  return { state, run, advance, renameSharedOnMain, indexHash, repo,
    prepare: () => {
      execFileSync("bash", [join(scripts, "agent-setup.sh")], { cwd: repo, env });
      return read(join(dir, "builds")).trim().split("\n").length;
    },
    touchTracked: number => utimesSync(join(dir, "worktrees", "osrs-ticket-" + number, "internal/rehearsal/shared.txt"), 1700000000, 1700000000),
    advanceOnFetch: () => writeFileSync(join(dir, "advance-on-fetch"), ""),
    fetchAdvanced: () => existsSync(join(dir, "fetch-advanced")),
    edit: change => { const data = state(); change(data[0]); writeFileSync(file, JSON.stringify(data)); },
    authorization: number => read(join(repo, `.scratch/afk-logs/ticket-${number}/publication.json`)),
    removeAuthorization: number => rmSync(join(repo, `.scratch/afk-logs/ticket-${number}/publication.json`)),
    moveRemote: (number, sha) => git("--git-dir", origin, "update-ref", `refs/heads/ticket/${number}`, sha),
    trackingBase: () => git("rev-parse", "origin/main"),
    rewrite: sha => git("--git-dir", origin, "update-ref", "refs/heads/main", sha),
    interruptIntegration: () => writeFileSync(join(dir, "interrupt-integration"), ""),
    deny: key => writeFileSync(join(dir, "no-" + key), ""), pushes: () => read(file + ".pushes").trim().split("\n").filter(Boolean),
    main: () => git("--git-dir", origin, "rev-parse", "main") };
}

function assertMerged(t, diagnostics) {
  assert.ok(t.merged, diagnostics);
  assert.equal(t.work.filter(w => w.phase === "review").at(-1)?.head, t.merged);
  assert.equal(t.checks.at(-1)?.headSha, t.merged);
  assert.equal(t.checks.at(-1)?.conclusion, "success");
  assert.doesNotMatch(JSON.stringify([t.pr, t.comments, t.notice]), /Private diagnostic/);
}

test("worker image preparation follows trusted Gradle inputs and excludes local source and properties", context => {
  const { repo, prepare } = epic(context, []);
  const plugin = join(repo, "runelite-plugin");
  mkdirSync(join(plugin, "src"));
  writeFileSync(join(plugin, "gradle.properties"), "local=true");
  assert.equal(prepare(), 1);
  writeFileSync(join(plugin, "src/Fixture.java"), "class Fixture {}");
  assert.equal(prepare(), 1);
  let builds = 1;
  for (const input of ["build.gradle", "settings.gradle", "gradle.lockfile", "gradle/verification-metadata.xml",
    "gradlew", "gradle/wrapper/gradle-wrapper.jar", "gradle/wrapper/gradle-wrapper.properties"]) {
    writeFileSync(join(plugin, input), "changed");
    assert.equal(prepare(), ++builds, input);
  }
});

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

test("main advancing during implementation preserves authorized changes and ignores unrelated sensitive paths", context => {
  const f = epic(context, [{ number: 12, advanceDuring: "implement" }]);
  const result = f.run();
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.ok(t.advanced);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review"]);
  assert.equal(f.pushes().length, 1);
  assert.equal(f.main(), t.merged);
});

test("a review in progress is discarded when main advances, even if it advances again during conflict resolution", context => {
  const f = epic(context, [{ number: 13, advanceDuring: "review", conflict: true, advanceAgainDuring: "conflict" }]);
  const result = f.run();
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.ok(t.advanced && t.advancedAgain);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review", "conflict", "review"]);
  assert.equal(f.pushes().length, 2);
  assert.notEqual(t.created, t.merged);
});

test("requeue previews a held authorized PR without writing and resumes on an advanced base", context => {
  const f = epic(context, [{ number: 14 }]);
  const initial = f.run("--no-merge");
  assert.equal(initial.status, 0, initial.diagnostics);
  const advanced = f.advance();
  f.edit(t => { t.hold = true; });
  const before = f.state();
  const record = f.authorization(14);
  const tracking = f.trackingBase();
  f.touchTracked(14);
  const index = f.indexHash(14);
  const preview = f.run("--requeue", "14", "--dry-run");
  assert.equal(preview.status, 0, preview.diagnostics);
  assert.match(preview.output, /Would change/);
  // Reading CI is recorded by the fixture; the public ticket and PR
  // metadata must remain identical.
  const publicState = data => data.map(({ checks, ...ticket }) => ticket);
  assert.deepEqual(publicState(f.state()), publicState(before));
  assert.equal(f.authorization(14), record);
  assert.equal(f.trackingBase(), tracking);
  assert.equal(f.indexHash(14), index);
  const requeued = f.run("--requeue", "14");
  assert.equal(requeued.status, 0, requeued.diagnostics);
  const resumed = f.run();
  const [t] = f.state();
  assertMerged(t, resumed.diagnostics);
  assert.notEqual(t.created, t.merged);
  assert.notEqual(t.merged, advanced);
  assert.equal(f.pushes().length, 2);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review", "review"]);
});

test("a rewritten main remains held during requeue", context => {
  const f = epic(context, [{ number: 15 }]);
  const old = f.main();
  f.advance();
  const result = f.run("--no-merge");
  assert.equal(result.status, 0, result.diagnostics);
  f.rewrite(old);
  f.edit(t => { t.hold = true; });
  const preview = f.run("--requeue", "15", "--dry-run");
  assert.equal(preview.status, 1, preview.diagnostics);
  assert.ok(f.state()[0].hold);
  assert.equal(f.pushes().length, 1);
});

test("interruption during base integration resumes without duplicating a push or PR", context => {
  const f = epic(context, [{ number: 16, advanceDuring: "implement" }]);
  f.interruptIntegration();
  const stopped = f.run();
  assert.equal(stopped.signal, "SIGTERM", stopped.diagnostics);
  f.advance();
  const result = f.run();
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review"]);
  assert.equal(f.pushes().length, 1);
});

test("a requeue retains missing authorization and changed remote heads as holds", context => {
  const f = epic(context, [{ number: 17 }]);
  const initial = f.run("--no-merge");
  assert.equal(initial.status, 0, initial.diagnostics);
  const [t] = f.state();
  const advanced = f.advance();
  f.edit(ticket => { ticket.hold = true; ticket.blockedBy = [999]; });
  const blocked = f.run("--requeue", "17", "--dry-run");
  assert.equal(blocked.status, 1, blocked.diagnostics);
  assert.match(blocked.output, /open or unverifiable dependencies/);
  f.edit(ticket => { delete ticket.blockedBy; });
  f.moveRemote(17, advanced);
  const moved = f.run("--requeue", "17", "--dry-run");
  assert.equal(moved.status, 1, moved.diagnostics);
  assert.match(moved.output, /unexpected remote ticket head/);
  f.moveRemote(17, t.created);
  f.removeAuthorization(17);
  const missing = f.run("--requeue", "17", "--dry-run");
  assert.equal(missing.status, 1, missing.diagnostics);
  assert.match(missing.output, /existing work has no authorization/);
  assert.ok(f.state()[0].hold);
  assert.equal(f.pushes().length, 1);
});

test("requeue can resume an authorized commit before PR creation", context => {
  const f = epic(context, [{ number: 18, interrupt: true }]);
  assert.equal(f.run().signal, "SIGTERM");
  f.advance();
  f.edit(t => { t.hold = true; });
  const requeued = f.run("--requeue", "18");
  assert.equal(requeued.status, 0, requeued.diagnostics);
  const result = f.run();
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review"]);
  assert.notEqual(t.interrupted, t.created);
  assert.equal(f.pushes().length, 2);
});

test("main advancing at the merge-time evidence check requires a new reviewed and tested head", context => {
  const f = epic(context, [{ number: 19, advanceAtMergeCheck: true }]);
  const result = f.run();
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.ok(t.advanced);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review", "review"]);
  assert.notEqual(t.created, t.merged);
  assert.equal(f.pushes().length, 2);
});

test("another main advance during the accept fetch preserves the already authorized worker head", context => {
  const f = epic(context, [{ number: 20, advanceDuring: "implement" }]);
  f.advanceOnFetch();
  const result = f.run();
  assert.ok(f.fetchAdvanced());
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review"]);
  assert.equal(f.pushes().length, 1);
});

test("requeue detects a main-side rename that would apply ticket edits at a sensitive destination", context => {
  const f = epic(context, [{ number: 21, editShared: true }]);
  const initial = f.run("--no-merge");
  assert.equal(initial.status, 0, initial.diagnostics);
  f.renameSharedOnMain();
  f.edit(t => { t.hold = true; });
  const preview = f.run("--requeue", "21", "--dry-run");
  assert.equal(preview.status, 1, preview.diagnostics);
  assert.ok(f.state()[0].hold);
  assert.equal(f.pushes().length, 1);
});

test("strict required checks reject a merge when main advances after the final base check", context => {
  const f = epic(context, [{ number: 22, advanceAtMergeCall: true }]);
  const result = f.run();
  const [t] = f.state();
  assertMerged(t, result.diagnostics);
  assert.ok(t.advanced);
  assert.deepEqual(t.work.map(w => w.phase), ["implement", "review", "review"]);
  assert.equal(f.pushes().length, 2);
});

test("unattended merging requires strict main protection", context => {
  const f = epic(context, [{ number: 23, looseMain: true }]);
  const verified = f.run("--no-merge");
  assert.equal(verified.status, 0, verified.diagnostics);
  assert.ok(!f.state()[0].hold);
  const result = f.run();
  const [t] = f.state();
  assert.ok(t.hold && !t.merged, result.diagnostics);
  const preview = f.run("--requeue", "23", "--dry-run");
  assert.equal(preview.status, 1, preview.diagnostics);
  const noMerge = f.run("--requeue", "23", "--dry-run", "--no-merge");
  assert.equal(noMerge.status, 0, noMerge.diagnostics);
  assert.ok(f.state()[0].hold);
  assert.equal(f.pushes().length, 1);
});
