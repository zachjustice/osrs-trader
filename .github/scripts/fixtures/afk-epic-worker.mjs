// Synthetic worker protocol for afk-epic.test.mjs. The driver, publisher,
// review validation and private review record are all real.
import assert from "node:assert/strict";
import { readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";

const { RUNNER_TEMP: temp, EPIC_STATE: file } = process.env;
const [, , mode, engine, , , promptFile, output] = process.argv;
const prompt = readFileSync(promptFile, "utf8");
const { ticket, phase, head } = JSON.parse(readFileSync(join(temp, "agent-task.json")));
const state = JSON.parse(readFileSync(file));
const t = state.find(t => t.number === Number(ticket));
const firstReview = !t.work.some(w => w.phase === "review");
if (t.editDuringWork) t.body = "Revised specification";
t.work.push({ phase, head, engine });
writeFileSync(file, JSON.stringify(state));

let patch = "";
if (mode === "review") {
  const findings = t.reviewFix && firstReview ? [{
    summary: "Private diagnostic from synthetic review", file: null, line: null,
    disposition: "agent-fixable", fixModel: "gpt-5.6-terra", fixEffort: "medium",
  }] : [];
  writeFileSync(output, JSON.stringify({ ciAssessment: "Draft", findings, abortReason: null }));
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
