import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

// Exercise the synthetic provider's startup and exit without a Docker host.
// This tests the instrumentation, not the readiness measurements.
test("benchmark instruments historical and current clients with eager or deferred npm setup", () => {
  const dir = mkdtempSync(join(tmpdir(), "benchmark-test-"));
  try {
    const repo = join(dir, "repo");
    const driver = join(dir, "driver");
    const scripts = join(driver, ".github/scripts");
    const bin = join(dir, "bin");
    mkdirSync(repo);
    mkdirSync(bin);
    mkdirSync(scripts, { recursive: true });
    for (const name of ["agent-worker.mjs", "agent-worker.py", "agent-shell.mjs", "worker-runtime.mjs", "review-findings.schema.json"]) {
      cpSync(fileURLToPath(new URL(name, import.meta.url)), join(scripts, name));
    }
    cpSync(fileURLToPath(new URL("clove", import.meta.url)), join(scripts, "clove"), { recursive: true });
    const git = (...args) => execFileSync("git", args, { cwd: repo, stdio: "ignore" });
    git("init", "-q");
    git("-c", "user.name=fixture", "-c", "user.email=fixture@example.invalid", "-c", "commit.gpgsign=false", "commit", "--allow-empty", "-qm", "fixture");
    git("update-ref", "refs/remotes/origin/main", "HEAD");
    writeFileSync(join(bin, "docker"), `#!/bin/sh
case "$1" in
  run) printf '%064d\\n' 0 ;;
  exec) cat >/dev/null ;;
  rm) ;;
  *) exit 1 ;;
esac
`, { mode: 0o700 });
    const config = join(dir, "config.json");
    writeFileSync(config, JSON.stringify({ name: "fixture", driver, image: `sha256:${"0".repeat(64)}`,
      tasks: { first: "" }, context: "unused" }));
    const workerPath = join(scripts, "agent-worker.mjs");
    const worker = readFileSync(workerPath, "utf8");
    for (const historical of [false, true]) {
      for (const eager of [false, true]) {
        let fixture = worker;
        if (historical) {
          fixture = fixture.replace("import { invoke, workerExit }", "import { invoke }")
            .replace("workerExit(response)", "status");
        }
        if (eager) {
          fixture = fixture.replace("exec python3 worker.py prepare",
            "if test -d /opt/npm; then cp -R /opt/npm /tmp/home/.npm; fi; exec python3 worker.py prepare");
        }
        writeFileSync(workerPath, fixture);
        const stdout = execFileSync(process.execPath, [fileURLToPath(new URL("./benchmark-worker.mjs", import.meta.url)), repo, config], {
          encoding: "utf8", env: { ...process.env, PAIRS: "0", PATH: bin + delimiter + process.env.PATH },
        });
        const row = JSON.parse(stdout);
        assert.equal(row.pair, 0);
        assert.equal(row.variant, "fixture");
        assert.ok(row.times.checked >= row.times.ready);
        assert.ok(row.times.ready >= row.times.prepared);
        assert.ok(row.times.prepared >= row.times.bundle);
      }
    }
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
