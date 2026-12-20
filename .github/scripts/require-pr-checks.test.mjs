import assert from "node:assert/strict";
import { test } from "node:test";
import { requirePRChecks } from "./require-pr-checks.mjs";

function needs({ go = false, web = false, runelite = false, scripts = false } = {}) {
  const result = selected => ({ result: selected ? "success" : "skipped" });
  return {
    changes: {
      result: "success",
      outputs: Object.fromEntries(Object.entries({ go, web, runelite, scripts })
        .map(([name, selected]) => [name, String(selected)])),
    },
    "go-tests": result(go),
    go: result(go),
    e2e: result(go),
    "web-tests": result(web),
    web: result(web),
    "runelite-plugin": result(runelite),
    "script-tests": result(scripts),
    scripts: result(scripts),
  };
}

test("docs-only, scripts-only and all-job PRs pass with their applicable jobs successful", () => {
  requirePRChecks(needs());
  requirePRChecks(needs({ scripts: true }));
  requirePRChecks(needs({ go: true, web: true, runelite: true, scripts: true }));
});

test("unsuccessful change detection cannot be mistaken for intentional skips", () => {
  for (const result of ["failure", "cancelled", "skipped", undefined]) {
    const state = needs();
    state.changes.result = result;
    assert.throws(() => requirePRChecks(state), /changes/);
  }
  const state = needs();
  delete state.changes.outputs.scripts;
  assert.throws(() => requirePRChecks(state), /scripts/);
});

test("every selected job must be successful, including the e2e matrix", () => {
  const selected = { go: true, web: true, runelite: true, scripts: true };
  for (const job of Object.keys(needs(selected)).filter(name => name !== "changes")) {
    const missing = needs(selected);
    delete missing[job];
    assert.throws(() => requirePRChecks(missing), new RegExp(job));
    for (const result of ["failure", "cancelled", "skipped"]) {
      const state = needs(selected);
      state[job].result = result;
      assert.throws(() => requirePRChecks(state), new RegExp(job));
    }
  }
});

test("an unselected job's failure or missing status cannot look like an intentional skip", () => {
  const state = needs();
  state.e2e.result = "failure";
  assert.throws(() => requirePRChecks(state), /e2e/);
  delete state.e2e;
  assert.throws(() => requirePRChecks(state), /e2e/);
});
