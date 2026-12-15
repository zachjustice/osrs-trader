import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { cpSync, mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

function fixture(t, ready = false) {
  const root = mkdtempSync(join(tmpdir(), "ci-optimizer-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  cpSync("ci-optimize.sh", join(root, "ci-optimize.sh"));
  cpSync(".github/scripts", join(root, ".github/scripts"), { recursive: true });
  mkdirSync(join(root, "bin"));
  const revision = join(root, "revision");
  const calls = join(root, "calls");
  const discussion = join(root, "discussion");
  const prompt = join(root, "prompt");
  const body = "## Child issue requirements\n\nRun three paired trials.\n";
  writeFileSync(revision, body);
  writeFileSync(discussion, "Unselected public discussion");
  writeFileSync(calls, "");
  writeFileSync(join(root, "bin", "gh"), `#!/usr/bin/env node
const fs = require("node:fs");
const args = process.argv.slice(2);
const [command, action] = args;
const endpoint = args.find(arg => arg.startsWith("repos/")) || "";
if (action === "graphql") {
  const number = Number(args.find(arg => arg.startsWith("number=")).split("=")[1]);
  const source = {
    number, title: number === 771 ? "Speed up CI" : "Try caching",
    body: number === 771 ? fs.readFileSync(${JSON.stringify(revision)}, "utf8") : "Trial brief",
    id: "I_" + number, author: { id: "U_1", login: "operator" }, lastEditedAt: null,
    comments: { nodes: [{ id: "IC_1", body: fs.readFileSync(${JSON.stringify(discussion)}, "utf8"),
      author: { id: "U_2", login: "visitor" }, lastEditedAt: null }], pageInfo: { hasNextPage: false } },
  };
  console.log(JSON.stringify({ data: { repository: { id: "R_1", issue: source } } }));
} else if (args.some(arg => arg.includes("/sub_issues?"))) {
  console.log(JSON.stringify(${JSON.stringify(ready ? [[{
    number: 42, id: 420, state: "open", repository_url: "https://api.github.com/repos/zachjustice/osrs-trader",
    labels: [{ name: "ready-for-agent" }], assignees: [],
  }, {
    number: 43, id: 430, state: "open", repository_url: "https://api.github.com/repos/zachjustice/osrs-trader",
    labels: [{ name: "ready-for-agent" }], assignees: [],
  }]] : [[]])}));
} else if (args.some(arg => arg.includes("/actions/workflows/"))) {
  console.log('{"workflow_runs":[]}');
} else if (action === "user") {
  console.log("operator");
} else if (args.includes(".issue_dependencies_summary.blocked_by")) {
  console.log("0");
} else if (command === "api" && endpoint.endsWith("/issues/771")) {
  console.log('{"number":771,"state":"open"}');
} else {
  fs.appendFileSync(${JSON.stringify(calls)}, args.join(" ") + "\\n");
  if (command === "issue" && action === "create") console.log("https://github.com/zachjustice/osrs-trader/issues/42");
  if (endpoint.endsWith("/issues/42")) console.log("420");
  if (args.includes("POST")) console.log("{}");
}
`, { mode: 0o755 });
  writeFileSync(join(root, "bin", "git"), '#!/usr/bin/env bash\n[[ "$1" != rev-parse ]] || printf "%040d\\n" 1\n', { mode: 0o755 });
  writeFileSync(join(root, "bin", "codex"), `#!/usr/bin/env bash
cat > ${JSON.stringify(prompt)}
while [[ "$1" != -o ]]; do shift; done
printf '%s\\n' '{"action":"try","report":"Queue wait dominates.","tickets":[{"title":"Cache build","body":"Measure a cache trial."}]}' > "$2"
`, { mode: 0o755 });
  writeFileSync(join(root, "ticket-afk.sh"), `#!/usr/bin/env bash
printf 'ticket-afk %s\\n' "$*" >> ${JSON.stringify(calls)}
`, { mode: 0o755 });
  const options = { cwd: root, encoding: "utf8", env: { ...process.env, PATH: `${root}/bin:${process.env.PATH}` } };
  function run(...args) {
    return spawnSync("bash", ["ci-optimize.sh", "771", ...args], options);
  }
  function selectResearch() {
    const candidates = join(root, "candidates.json");
    const result = spawnSync(process.execPath, [
      ".github/scripts/agent-inputs.mjs", "preview", "zachjustice/osrs-trader", "771", join(root, "approvals"), candidates,
    ], options);
    assert.equal(result.status, 0, result.stderr);
    const { digest } = JSON.parse(readFileSync(candidates, "utf8")).find((entry) => entry.id === "IC_1");
    const selections = join(root, "selections");
    writeFileSync(selections, `771 - ${digest}\n`);
    return selections;
  }
  function plan(...args) {
    const result = run("--plan", ...args);
    assert.equal(result.status, 0, result.stderr);
    return {
      file: result.stdout.match(/^Preview: (.+)$/m)?.[1],
      digest: result.stdout.match(/^Approval digest: ([a-f0-9]{64})$/m)?.[1],
    };
  }
  return { run, plan, body, revision, calls, prompt, discussion, selectResearch };
}

test("publishing requires the exact reviewed preview and current issue input", (t) => {
  const { run, plan, revision, calls, prompt, body } = fixture(t);
  assert.notEqual(run("--apply").status, 0);
  const { file, digest } = plan();
  const preview = readFileSync(file, "utf8");
  assert.match(preview, /Run three paired trials/);
  assert.match(preview, /Cache build/);
  assert.doesNotMatch(preview, /Unselected public discussion/);
  assert.doesNotMatch(readFileSync(prompt, "utf8"), /Unselected public discussion/);
  assert.equal(readFileSync(calls, "utf8"), "");
  writeFileSync(file, preview.replace("Cache build", "Publish something else"));
  assert.notEqual(run("--apply", file, digest).status, 0);
  writeFileSync(file, preview);
  writeFileSync(revision, body.replace("three", "four"));
  assert.notEqual(run("--apply", file, digest).status, 0);
  assert.equal(readFileSync(calls, "utf8"), "");
  writeFileSync(revision, body);
  const approved = run("--apply", file, digest);
  assert.equal(approved.status, 0, approved.stderr);
  assert.match(readFileSync(calls, "utf8"), /issue create.*Cache build/);
  assert.match(readFileSync(calls, "utf8"), /issue comment 771/);
  assert.notEqual(run("--apply", file, digest).status, 0);
  assert.equal(readFileSync(calls, "utf8").match(/issue create/g).length, 1);
});

test("ready children are dispatched only in an approved queue batch", (t) => {
  const { run, plan, calls } = fixture(t, true);
  assert.notEqual(run("--apply").status, 0);
  const { file, digest } = plan();
  const preview = readFileSync(file, "utf8");
  assert.match(preview, /Trial brief/);
  assert.deepEqual(JSON.parse(preview).actions.map(({ issue }) => issue), [42]);
  assert.notEqual(run("--apply", file, "0".repeat(64)).status, 0);
  assert.equal(readFileSync(calls, "utf8"), "");
  const approved = run("--apply", file, digest);
  assert.equal(approved.status, 0, approved.stderr);
  assert.match(readFileSync(calls, "utf8"), /ticket-afk 771 --ci-trial 42 /);
});

test("selected research appears in the preview and editing it invalidates approval", (t) => {
  const { run, plan, calls, prompt, discussion, selectResearch } = fixture(t);
  const { file, digest } = plan("--research", selectResearch());
  assert.match(readFileSync(file, "utf8"), /Unselected public discussion/);
  assert.match(readFileSync(prompt, "utf8"), /Unselected public discussion/);
  writeFileSync(discussion, "Edited public discussion");
  const result = run("--apply", file, digest);
  assert.notEqual(result.status, 0);
  assert.match(result.stderr, /Selected research.*changed/);
  assert.equal(readFileSync(calls, "utf8"), "");
});
