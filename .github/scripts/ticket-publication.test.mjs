import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { description, requireChecks, requireDescription, routinePaths } from "./ticket-publication.mjs";

test("actual candidate paths include sensitive sources of renames and deletions", t => {
  const dir = mkdtempSync(join(tmpdir(), "ticket-tree-"));
  const cwd = process.cwd();
  t.after(() => {
    process.chdir(cwd);
    rmSync(dir, { recursive: true, force: true });
  });
  process.chdir(dir);
  const git = (...args) => execFileSync("git", args, { encoding: "utf8" }).trim();
  git("init", "-q");
  mkdirSync(".github/workflows", { recursive: true });
  mkdirSync("internal");
  writeFileSync(".github/workflows/ci.yml", "workflow");
  writeFileSync("ticket-afk.sh", "runner");
  git("add", ".");
  const base = git("write-tree");
  git("mv", ".github/workflows/ci.yml", "internal/moved.go");
  assert.throws(() => routinePaths(base, git("write-tree")), /sensitive/);
  git("read-tree", base);
  git("rm", "--cached", "-q", "ticket-afk.sh");
  assert.throws(() => routinePaths(base, git("write-tree")), /sensitive/);
  git("read-tree", base);
  git("add", "internal/moved.go");
  assert.deepEqual(routinePaths(base, git("write-tree")), ["internal/moved.go"]);
  writeFileSync("internal/AGENTS.md", "instructions");
  git("add", "internal");
  assert.throws(() => routinePaths(base, git("write-tree")), /sensitive/);
});

test("published descriptions cannot carry extra instructions or close other tickets", () => {
  const pr = description(12);
  requireDescription(12, pr);
  assert.throws(() => requireDescription(12, { ...pr, body: pr.body + "\nCloses #13" }));
  assert.throws(() => requireDescription(13, pr));
});

test("missing, duplicated and skipped applicable checks cannot authorize a merge", () => {
  const checks = ["go", "web", "runelite-plugin", "scripts"]
    .map(name => ({ name, conclusion: "skipped" }));
  requireChecks(["docs/model.md"], checks);
  assert.throws(() => requireChecks(["internal/a.go"], checks));
  assert.throws(() => requireChecks(["docs/model.md"], checks.slice(1)));
  assert.throws(() => requireChecks(["docs/model.md"], [...checks, checks[0]]));
  checks[0].conclusion = "success";
  assert.throws(() => requireChecks(["internal/a.go"], checks));
  for (const suite of ["cli", "journeys-phone", "journeys-tablet", "journeys-desktop"]) {
    checks.push({ name: `e2e (${suite})`, conclusion: "success" });
  }
  requireChecks(["internal/a.go"], checks);
  assert.throws(() => requireChecks(["web/src/main.ts"], checks));
  checks[1].conclusion = "success";
  requireChecks(["web/src/main.ts"], checks);
});
