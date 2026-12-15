import assert from "node:assert/strict";
import { execFileSync, spawnSync } from "node:child_process";
import { appendFileSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

const read = file => readFileSync(file, "utf8");
const json = file => JSON.parse(read(file));
const selectedImage = process.env.AGENT_TEST_IMAGE;
function fixture(t) {
  const directory = mkdtempSync(join(tmpdir(), "ticket-publisher-"));
  t.after(() => rmSync(directory, { recursive: true, force: true }));
  const scripts = join(directory, ".github/scripts");
  cpSync(new URL(".", import.meta.url), scripts, { recursive: true });
  const scratch = join(directory, ".scratch");
  const work = join(directory, "work");
  const runner = join(scratch, "runner");
  mkdirSync(runner, { recursive: true });
  mkdirSync(work);
  const git = (...args) => execFileSync("git", args, { cwd: work, encoding: "utf8" }).trim();
  git("init", "-q", "-b", "ticket/42");
  git("config", "user.email", "fixture@example.invalid");
  git("config", "user.name", "Fixture");
  writeFileSync(join(work, "hello"), "before\n");
  writeFileSync(join(work, ".gitignore"), ".scratch/\n");
  git("add", ".");
  git("commit", "-qm", "initial");
  git("update-ref", "refs/remotes/origin/main", "HEAD");
  git("remote", "add", "origin", join(directory, "disposable.git"));
  const prompt = join(runner, "prompt");
  writeFileSync(prompt, "Work on the fixture.");
  const previews = join(scratch, "agent-output-previews/ticket-42");
  const preview = phase => join(previews, readdirSync(previews).find(name => name.startsWith(phase + "-")));
  const approve = file => appendFileSync(join(scratch, "approved-agent-outputs"), json(file).digest + "\n");
  function run(phase, expected, options = {}) {
    const mode = phase === "review" ? "review" : phase === "research" || phase === "implement" ? "implement" : "fix";
    const args = phase === "open-pr" ? ["title", prompt] : [mode, "opus", "high", prompt, join(runner, "out"), "claude"];
    if (options.purpose) args.push(options.purpose);
    const result = spawnSync(process.execPath, [join(scripts, "agent-publisher.mjs"), phase, "test/repo", "42",
      options.pr ?? "", "main", ...args], {
      cwd: work, encoding: "utf8", env: { ...process.env, AGENT_IMAGE: selectedImage ?? "sha256:" + "1".repeat(64),
        RUNNER_TEMP: runner, AGENT_EXCHANGE: "1", GH_TOKEN: "fixture-only", ...options.env },
    });
    assert.equal(result.status, expected, phase + "\n" + result.stderr + result.stdout);
    return result;
  }
  return { directory, runner, work, git, run, approve, preview, previews, prompt };
}

test("the rendered PR and branch approval bind the exact head, body and ticket", t => {
  const { git, work, run, approve, preview, prompt } = fixture(t);
  run("open-pr", 77);
  approve(preview("open-pr"));
  assert.equal(run("open-pr", 0).stdout.trim(), git("rev-parse", "HEAD"));
  writeFileSync(prompt, "edited");
  run("open-pr", 77);
  writeFileSync(prompt, "Work on the fixture.");
  git("commit", "--allow-empty", "-qm", "head moved");
  run("open-pr", 77);
  git("switch", "-q", "-c", "ticket/43");
  run("push", 77);
  assert.equal(read(join(work, "hello")), "before\n");
});

test("an unavailable worker stops without a host provider or approval candidate", t => {
  const { directory, run, previews } = fixture(t);
  const tools = join(directory, "bin");
  mkdirSync(tools);
  const marker = join(directory, "ran");
  for (const name of ["claude", "codex", "docker"]) {
    writeFileSync(join(tools, name), name === "docker" ? "#!/bin/sh\nexit 1" : `#!/bin/sh\ntouch "${marker}"`,
      { mode: 0o700 });
  }
  run("fix", 77, { env: { AGENT_EXCHANGE: "0", PATH: tools + ":" + process.env.PATH } });
  assert.equal(existsSync(marker), false);
  assert.deepEqual(readdirSync(previews), []);
});

test("Docker isolates both providers and imports only an approved patch", { skip: !selectedImage }, t => {
  const { directory, runner, work, run, approve, preview, previews, git } = fixture(t);
  const privateFile = join(directory, "private.txt");
  writeFileSync(privateFile, "disposable unrelated data");
  const exchange = join(previews, "exchange");
  function proposal(engine, script) {
    const id = readdirSync(exchange).find(name => json(join(exchange, name, "job.json")).provider === engine);
    writeFileSync(join(exchange, id, "proposal.sh"), script);
  }
  const check = `
test "$(id -u)" = 10001
test -z "$(printenv GH_TOKEN || true)"
test ! -r "${privateFile}"
test ! -e /var/run/docker.sock
test -z "$(git remote)"
test ! -e /tmp/first
test -f hello
test -z "$(ls /sys/class/net | grep -v '^lo$' || true)"
`;
  run("implement", 77);
  proposal("claude", check + `touch /tmp/first
echo "You've hit your usage limit."
exit 1`);
  run("implement", 77);
  proposal("codex", check + `
printf 'after\\n' > hello
git commit -qam 'fixture change'
echo 'fixture body' > .scratch/pr-body.md
echo 'OUTCOME: complete'`);
  const response = run("implement", 77);
  assert.match(response.stderr, /Publication paused/);
  assert.equal(read(join(work, "hello")), "before\n");
  assert.equal(existsSync(join(runner, "pr-body.md")), false);
  const file = preview("implement");
  const original = read(file);
  approve(file);
  writeFileSync(file, original.replace("fixture body", "changed body"));
  run("implement", 77);
  assert.equal(read(join(work, "hello")), "before\n");
  writeFileSync(file, original);
  run("implement", 0);
  assert.equal(read(join(work, "hello")), "after\n");
  assert.equal(read(join(runner, "pr-body.md")), "fixture body\n");
  assert.equal(read(join(runner, "approved-head")), git("rev-parse", "HEAD"));
  assert.equal(git("status", "--porcelain"), "");
  assert.equal(existsSync(join(directory, "disposable.git")), false);
});

test("supervised Docker exchange covers research, reviews, fixes and merge resolution", { skip: !selectedImage }, t => {
  const { directory, runner, work, run, approve, preview, previews, git } = fixture(t);
  const data = join(directory, ".scratch/agent-data/ticket-42");
  mkdirSync(data, { recursive: true });
  writeFileSync(join(data, "sample"), "aggregate");
  const exchange = join(previews, "exchange");
  function supervise(phase, script, options = { pr: "9" }) {
    run(phase, 77, options);
    const id = readdirSync(exchange).find(name => json(join(exchange, name, "job.json")).phase === phase);
    const check = phase === "research" ? "" : "test ! -d /tmp/task/data\n";
    writeFileSync(join(exchange, id, "proposal.sh"), check + script);
    const response = run(phase, 77, options);
    assert.match(response.stderr, /Publication paused/);
    const file = preview(phase);
    approve(file);
    run(phase, 0, options);
    return join(exchange, id, "proposal.sh");
  }
  const timingTask = { pr: "9", purpose: "ci-trial" };
  const proposal = supervise("research", `test "$(cat /tmp/task/data/sample)" = aggregate
printf 'sanitized results' > .scratch/research-comment.md
echo 'OUTCOME: complete'`, timingTask);
  rmSync(proposal);
  rmSync(join(runner, "research-comment.md"));
  run("research", 0, timingTask);
  assert.equal(read(join(runner, "research-comment.md")), "sanitized results");
  writeFileSync(join(data, "sample"), "updated");
  run("research", 77, timingTask);

  supervise("review", `echo 'overwritten' > hello
echo '{"ciAssessment":"Draft","findings":[]}' > /tmp/review.json`);
  assert.deepEqual(json(join(runner, "out")).findings, []);
  assert.equal(read(join(work, "hello")), "before\n");

  for (const phase of ["fix", "ci-fix"]) {
    supervise(phase, `echo ${phase} > hello
git commit -qam 'change'`);
    assert.equal(read(join(work, "hello")), phase + "\n");
  }

  git("switch", "-qc", "main", "origin/main");
  writeFileSync(join(work, "hello"), "base changed\n");
  git("commit", "-qam", "base change");
  git("update-ref", "refs/remotes/origin/main", "HEAD");
  git("switch", "-q", "ticket/42");
  supervise("conflict", `test -n "$(git ls-files -u)"
echo 'resolved' > hello
git add hello
git commit -q --no-edit`);
  assert.equal(read(join(work, "hello")), "resolved\n");
  assert.equal(git("rev-parse", "HEAD^2"), git("rev-parse", "origin/main"));
});
