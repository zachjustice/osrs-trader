import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { description, requireChecks, requireDescription, routinePaths, ticketPaths } from "./ticket-publication.mjs";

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
  const skipped = [...checks];
  assert.throws(() => requireChecks(["docs/model.md"], skipped));
  checks.push({ name: "PR checks", conclusion: "success" });
  requireChecks(["docs/model.md"], checks);
  assert.throws(() => requireChecks(["docs/model.md"], [...skipped, { name: "PR checks", conclusion: "skipped" }]));
  assert.throws(() => requireChecks(["internal/a.go"], checks));
  assert.throws(() => requireChecks(["docs/model.md"], checks.slice(1)));
  assert.throws(() => requireChecks(["docs/model.md"], [...checks, checks[0]]));
  checks[0].conclusion = "success";
  assert.throws(() => requireChecks(["internal/a.go"], checks));
  const success = name => ({ name, conclusion: "success" });
  const e2e = ["cli", "integrations", "journeys-phone", "journeys-phone-ab",
    "journeys-tablet", "journeys-tablet-ab", "journeys-desktop", "journeys-desktop-ab"]
    .map(suite => success(`e2e (${suite})`));
  const race = ["backtest", "journal", "tradelog/web", "long", "rest"].map(suite => success(`go-tests (${suite})`));
  const plain = success("go-tests (plain)");
  const web = ["frontend", "1/3", "2/3", "3/3"].map(suite => success(`web-tests (${suite})`));
  const scripts = ["release", "automation"].map(suite => success(`script-tests (${suite})`));

  requireChecks(["internal/a.go"], [...checks, ...e2e, ...race]);
  assert.throws(() => requireChecks(["internal/a.go"], [...checks, ...e2e, plain]));
  assert.throws(() => requireChecks(["web/src/main.ts"], [...checks, ...e2e, plain, ...web]));
  checks[1].conclusion = "success";
  requireChecks(["web/src/main.ts"], [...checks, ...e2e, plain, ...web]);
  assert.throws(() => requireChecks(["web/src/main.ts"], [...checks, ...e2e, ...web]));
  checks[3].conclusion = "success";
  const paths = ["cmd/flip/main.go", "web/src/main.ts", "e2e/tools/load/production/stage.sh"];
  const suites = [...e2e, ...race, ...web, ...scripts];
  requireChecks(paths, [...checks, ...suites]);
  for (const suite of suites) {
    const others = [...checks, ...suites.filter(item => item !== suite)];
    assert.throws(() => requireChecks(paths, others), suite.name);
    assert.throws(() => requireChecks(paths, [...others, suite, suite]), suite.name);
    for (const conclusion of ["skipped", "failure"]) {
      assert.throws(() => requireChecks(paths, [...others, { ...suite, conclusion }]), suite.name);
    }
  }
});

test("ticket paths use the common ancestor and retain both sides of a sensitive rename", t => {
  const dir = mkdtempSync(join(tmpdir(), "ticket-divergence-"));
  const cwd = process.cwd();
  t.after(() => {
    process.chdir(cwd);
    rmSync(dir, { recursive: true, force: true });
  });
  process.chdir(dir);
  const git = (...args) => execFileSync("git", ["-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", ...args],
    { encoding: "utf8" }).trim();
  git("init", "-q", "-b", "main");
  mkdirSync(".github");
  mkdirSync("internal");
  writeFileSync(".github/runner.txt", "original");
  git("add", ".");
  git("commit", "-qm", "base");
  git("checkout", "-qb", "ticket/1");
  writeFileSync("internal/change.go", "ticket");
  git("add", ".");
  git("commit", "-qm", "ticket");
  git("checkout", "-q", "main");
  writeFileSync(".github/runner.txt", "unrelated main edit");
  git("add", ".");
  git("commit", "-qm", "unrelated");
  assert.deepEqual(ticketPaths("main", "ticket/1"), ["internal/change.go"]);
  git("checkout", "-q", "ticket/1");
  git("mv", ".github/runner.txt", "internal/runner.txt");
  git("commit", "-qm", "sensitive rename");
  assert.throws(() => ticketPaths("main", "ticket/1"), /sensitive/);
});
