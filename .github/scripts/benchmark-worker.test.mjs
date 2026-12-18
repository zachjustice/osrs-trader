import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { delimiter, join } from "node:path";
import { fileURLToPath } from "node:url";
import test from "node:test";

// Exercise the synthetic provider's startup and exit without a Docker host.
// This tests the instrumentation, not the readiness measurements.
test("benchmark instruments both historical and current worker clients", () => {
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
    for (const historical of [false, true]) {
      if (historical) {
        writeFileSync(workerPath, readFileSync(workerPath, "utf8")
          .replace("import { invoke, workerExit }", "import { invoke }")
          .replace("workerExit(response)", "status"));
      }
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
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
