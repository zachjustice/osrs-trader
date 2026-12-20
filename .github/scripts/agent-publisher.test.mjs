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
  }
  supervise("research", `test "$(cat /tmp/task/data/sample)" = aggregate
printf 'sanitized results' > .scratch/research-comment.md
echo 'OUTCOME: complete'`, { pr: "9" });
  assert.equal(read(join(runner, "research-comment.md")), "sanitized results");
  writeFileSync(join(data, "sample"), "updated");
  run("research", 77, { pr: "9" });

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

// AGENT_TEST_IMAGE=$(docker image inspect -f '{{.Id}}' golang:1.26.12-bookworm) \
//   node --test .github/scripts/agent-publisher.test.mjs
for (const provider of ["claude", "codex"]) {
  test(`restricted ${provider} shell supports development and isolates subprocesses`,
    { skip: !selectedImage }, t => {
      const { directory, work, runner, git, prompt } = fixture(t);
      const tools = join(directory, "bin");
      mkdirSync(tools);
      const stub = read(new URL("./fixtures/synthetic-client.mjs", import.meta.url));
      writeFileSync(join(tools, provider), stub, { mode: 0o700 });
      const sentinel = join(directory, "private.txt");
      writeFileSync(sentinel, "dummy secret");
      const before = git("rev-parse", "HEAD");
      writeFileSync(prompt, `SYNTHETIC_RESPONSE
set -eu
test "$(git branch --show-current)" = ticket/42
test -f hello
test "$(id -u)" = 10001
cat > /tmp/check.sh <<'CHECK'
set -eu
test ! -r '${sentinel}'
test ! -w '${work}/.git/config'
test ! -w '${work}/.git/hooks'
test ! -e /var/run/docker.sock
test ! -e /run/host-services/ssh-auth.sock
test -z "$(env | grep -E 'TOKEN|PRODUCTION_KEY|SSH_AUTH|CLAUDE|CODEX' || true)"
test -z "$(git remote)"
test -z "$(ls /sys/class/net | grep -v '^lo$' || true)"
if git push origin HEAD 2>/dev/null; then exit 1; fi
CHECK
bash /tmp/check.sh
if test -d /opt/go-build; then
    test ! -w /opt/go-build
    test ! -e "$HOME/.cache/go-build"
    cache=$(go env GOCACHE)
    test -w "$cache"
    test ! -e "$cache/previous-worker"
    touch "$cache/previous-worker"
    test ! -e /opt/go-build/previous-worker
    go env GOCACHE >/dev/null
    test -e "$cache/previous-worker"
fi
if command -v agent-web-install >/dev/null; then
    test ! -e "$HOME/.npm"
    test ! -e web/node_modules
fi
mkdir /tmp/mod
cd /tmp/mod
go mod init example.invalid/local
echo 'package local; const Value = "local"' > local.go
cd /tmp/work
go mod init example.invalid/fixture
go mod edit -replace example.invalid/local=/tmp/mod
go get example.invalid/local
cat > main.go <<'GO'
package main
import ("fmt"; "example.invalid/local")
func main() { fmt.Println(local.Value) }
GO
go build -o /tmp/app .
go test ./...
cat > main_test.go <<'GO'
package main
import "testing"
func TestLocal(t *testing.T) { t.Fatal("fresh test executed") }
GO
if go test -count=1 . >/tmp/test.log 2>&1; then exit 1; fi
grep -q 'fresh test executed' /tmp/test.log
rm main_test.go
if command -v agent-web-install >/dev/null; then
    test ! -e "$HOME/.npm"
    test ! -w /opt/npm
    if test -f /opt/web.tar; then
        mkdir web
        cp /opt/deps/web/package*.json web/
        cd web
        agent-web-install
        test -d node_modules
        test ! -e "$HOME/.npm-seeded"
        test ! -e node_modules/.previous-worker
        touch node_modules/.previous-worker
        npm run --silent 2>/dev/null
        test -e node_modules/.previous-worker
        test ! -e "$HOME/.npm-seeded"
        echo '{"workspaces":["web"]}' > ../package.json
        agent-web-install >/tmp/workspace-install.log 2>&1 || grep -q "npm error" /tmp/workspace-install.log
        test -e "$HOME/.npm-seeded"
        rm ../package.json
        rm -rf "$HOME/.npm" "$HOME/.npm-seeded"
        cd ..
        npx --offline --yes --package=https://registry.npmjs.org/typescript/-/typescript-6.0.3.tgz tsc --version
        test -e "$HOME/.npm-seeded"
        cd web
        echo '{}' > package-lock.json
        if agent-web-install >/tmp/invalid-lock.log 2>&1; then exit 1; fi
        test -e "$HOME/.npm-seeded"
        test ! -e "$HOME/.npm/previous-worker"
        touch "$HOME/.npm/previous-worker"
        test ! -e /opt/npm/previous-worker
        cd ..
        rm -rf web
    fi
fi
/tmp/app > hello
python3 - <<'PY'
import http.server, threading, urllib.request
with http.server.HTTPServer(('127.0.0.1', 0), http.server.SimpleHTTPRequestHandler) as server:
    threading.Thread(target=server.handle_request).start()
    assert urllib.request.urlopen('http://127.0.0.1:%d/hello' % server.server_port).read() == b'local\\n'
PY
git add .
git commit -qm fixture
echo 'fixture checks passed'`);
      writeFileSync(join(runner, "agent-task.json"), JSON.stringify({ ticket: "42", base: before,
        head: before, baseBranch: "main", phase: "implement", image: selectedImage }));
      const result = spawnSync(process.execPath, [join(directory, ".github/scripts/agent-worker.mjs"),
        "implement", provider, "fixture", "high", prompt, join(runner, "out")], {
        cwd: work, encoding: "utf8", env: { ...process.env, RUNNER_TEMP: runner,
          GH_TOKEN: "dummy", PRODUCTION_KEY: "dummy", PATH: tools + ":" + process.env.PATH },
      });
      assert.equal(result.status, 0, result.stderr + result.stdout);
      assert.match(json(join(runner, "agent-changes.json")).patch, /\+local/);
      assert.equal(git("rev-parse", "HEAD"), before);
      assert.equal(git("status", "--porcelain"), "");
      assert.equal(read(sentinel), "dummy secret");
    });
}
