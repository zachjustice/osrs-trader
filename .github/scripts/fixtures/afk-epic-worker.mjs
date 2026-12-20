// Synthetic worker protocol for afk-epic.test.mjs. The driver, publisher,
// review validation and private review record are all real.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const { RUNNER_TEMP: temp, EPIC_STATE: file } = process.env;
const [, , mode, engine, , , promptFile, output] = process.argv;
const prompt = readFileSync(promptFile, "utf8");
const { ticket, phase, head, base: taskBase } = JSON.parse(readFileSync(join(temp, "agent-task.json")));
const state = JSON.parse(readFileSync(file));
const t = state.find(t => t.number === Number(ticket));
const firstReview = !t.work.some(w => w.phase === "review");
if (t.editDuringWork) t.body = "Revised specification";
t.work.push({ phase, head, engine });
if ((t.advanceDuring === phase && !t.advanced) || (t.advanceAgainDuring === phase && !t.advancedAgain)) {
  const env = { ...process.env, GIT_INDEX_FILE: join(temp, "main-index"),
    GIT_AUTHOR_NAME: "Fixture", GIT_AUTHOR_EMAIL: "fixture@example.invalid",
    GIT_COMMITTER_NAME: "Fixture", GIT_COMMITTER_EMAIL: "fixture@example.invalid" };
  const git = (...args) => execFileSync("git", ["--git-dir", process.env.EPIC_ORIGIN, ...args],
    { env, encoding: "utf8" }).trim();
  const base = git("rev-parse", "main");
  git("read-tree", base);
  const blob = git("hash-object", "-w", "--", file);
  git("update-index", "--add", "--cacheinfo", "100644", blob, ".github/unrelated.txt");
  if (t.conflict && !t.advanced) {
    git("update-index", "--add", "--cacheinfo", "100644", blob, `internal/rehearsal/${ticket}-implement.txt`);
  }
  const tree = git("write-tree");
  const advanced = git("commit-tree", tree, "-p", base, "-m", "Unrelated merge");
  if (!t.advanced) t.advanced = advanced;
  else t.advancedAgain = advanced;
  git("update-ref", "refs/heads/main", advanced, base);
}
writeFileSync(file, JSON.stringify(state));

let patch = "";
if (mode === "review") {
  const findings = t.reviewFix && firstReview ? [{
    summary: "Private diagnostic from synthetic review", file: null, line: null,
    disposition: "agent-fixable", fixModel: "gpt-5.6-terra", fixEffort: "medium",
  }] : [];
  writeFileSync(output, JSON.stringify({ ciAssessment: "Draft", findings, abortReason: null }));
} else if (phase === "conflict") {
  // Keep the ticket's version of the conflicting file and absorb the
  // unrelated main change, exactly as an isolated resolution would.
  patch = execFileSync("git", ["diff", "--binary", head, taskBase, "--", ".github/unrelated.txt"], { encoding: "utf8" });
  console.log("OUTCOME: complete");
} else if (t.editShared) {
  patch = `diff --git a/internal/rehearsal/shared.txt b/internal/rehearsal/shared.txt
--- a/internal/rehearsal/shared.txt
+++ b/internal/rehearsal/shared.txt
@@ -1 +1 @@
-original
+ticket
`;
  console.log("OUTCOME: complete");
} else {
  const path = t.sensitive ? ".github/workflows/new.yml" : `internal/rehearsal/${ticket}-${phase}.txt`;
  patch = `diff --git a/${path} b/${path}
new file mode 100644
--- /dev/null
+++ b/${path}
@@ -0,0 +1 @@
+${phase}
`;
  if (phase === "fix") {
    const threadId = prompt.match(/thread id: `([^`]+)`/)?.[1];
    assert.ok(threadId);
    console.log("OUTCOMES: " + JSON.stringify([{ threadId, outcome: "fixed", note: "Private diagnostic" }]));
  } else {
    if (phase === "ci-fix") {
      assert.ok(prompt.includes(head) && prompt.includes('"runId":' + t.run) && prompt.includes('"job":"go"'));
    }
    console.log("Private diagnostic\nOUTCOME: complete");
  }
}
writeFileSync(join(temp, "agent-changes.json"), JSON.stringify({ patch, report: "Private diagnostic" }));
