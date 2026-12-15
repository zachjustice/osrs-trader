import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { cpSync, mkdtempSync, mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

const repoURL = "https://api.github.com/repos/zachjustice/osrs-trader";
const child = (number, overrides = {}) => ({
  number, id: number * 10, state: "open", repository_url: repoURL,
  labels: [{ name: "ready-for-agent" }], assignees: [], ...overrides,
});

function fixture(t, ready = false) {
  const root = mkdtempSync(join(tmpdir(), "ci-optimizer-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  cpSync("ci-optimize.sh", join(root, "ci-optimize.sh"));
  cpSync(".github/scripts", join(root, ".github/scripts"), { recursive: true });
  mkdirSync(join(root, "bin"));
  const revision = join(root, "revision");
  const calls = join(root, "calls");
  const reads = join(root, "reads");
  const issues = join(root, "issues.json");
  const published = join(root, "published.json");
  writeFileSync(published, "null");
  const discussion = join(root, "discussion");
  const prompt = join(root, "prompt");
  const body = "## Child issue requirements\n\nRun three paired trials.\n";
  writeFileSync(revision, body);
  writeFileSync(discussion, "Unselected public discussion");
  writeFileSync(calls, "");
  writeFileSync(reads, "");
  function setIssues(value) {
    writeFileSync(issues, JSON.stringify(value));
  }
  setIssues({ listed: ready ? [child(42), child(43)] : [] });
  writeFileSync(join(root, "bin", "gh"), `#!/usr/bin/env node
const fs = require("node:fs");
const args = process.argv.slice(2);
const [command, action] = args;
const endpoint = args.find(arg => arg.startsWith("repos/")) || "";
const { listed = [], live = {}, runs = [], jobs = {}, fail, parent = { number: 771, state: "open" } } = JSON.parse(fs.readFileSync(${JSON.stringify(issues)}, "utf8"));
const published = ${JSON.stringify(published)};
let created = JSON.parse(fs.readFileSync(published, "utf8"));
function write(value) {
  fs.appendFileSync(${JSON.stringify(calls)}, value + "\\n");
}
function save() {
  fs.writeFileSync(published, JSON.stringify(created));
}
function failAt(step) {
  if (fail !== step) return;
  console.error("simulated " + step + " failure");
  process.exit(1);
}
function read(value) {
  fs.appendFileSync(${JSON.stringify(reads)}, value + "\\n");
}
if (action === "graphql") {
  const number = Number(args.find(arg => arg.startsWith("number=")).split("=")[1]);
  read("brief " + number);
  const source = {
    number, title: number === 771 ? "Speed up CI" : "Try caching",
    body: number === 771 ? fs.readFileSync(${JSON.stringify(revision)}, "utf8") : "Trial brief",
    id: "I_" + number, author: { id: "U_1", login: "operator" }, lastEditedAt: null,
    comments: { nodes: [{ id: "IC_1", body: fs.readFileSync(${JSON.stringify(discussion)}, "utf8"),
      author: { id: "U_2", login: "visitor" }, lastEditedAt: null }], pageInfo: { hasNextPage: false } },
  };
  console.log(JSON.stringify({ data: { repository: { id: "R_1", issue: source } } }));
} else if (args.some(arg => arg.includes("/sub_issues?"))) {
  read("children");
  console.log(JSON.stringify([created?.parent ? [...listed, created] : listed]));
} else if (args.some(arg => arg.includes("/actions/workflows/"))) {
  console.log(JSON.stringify({ workflow_runs: runs }));
} else if (endpoint.includes("/actions/runs/")) {
  const sample = jobs[endpoint.split("/")[5]];
  console.log(JSON.stringify({ total_count: sample.length, jobs: sample }));
} else if (action === "user") {
  console.log("operator");
} else if (args.includes(".issue_dependencies_summary.blocked_by")) {
  read("blockers " + endpoint);
  console.log("0");
} else if (command === "api" && endpoint.endsWith("/issues/771")) {
  console.log(JSON.stringify(parent));
} else if (args.includes("{state}")) {
  const number = Number(endpoint.split("/").at(-1));
  read("state " + number);
  const reads = fs.readFileSync(${JSON.stringify(reads)}, "utf8").split("\\n")
    .filter(line => line === "state " + number && line !== "").length;
  const states = live[number];
  const state = Array.isArray(states) ? states[Math.min(reads - 1, states.length - 1)] : states ?? "open";
  console.log(JSON.stringify({ state }));
} else if (command === "issue" && action === "create") {
  write(args.join(" "));
  if (created) throw Error("duplicate issue creation");
  created = {
    number: 42, id: 420, state: "open", repository_url: ${JSON.stringify(repoURL)}, labels: [], assignees: [],
    title: args.find(arg => arg.startsWith("--title=")).slice(8),
    body: fs.readFileSync(args[args.indexOf("--body-file") + 1], "utf8"),
    user: { login: "operator" },
  };
  save();
  if (fail === "create-kill") process.kill(process.ppid, "SIGKILL");
  failAt("create-response");
  console.log("https://github.com/zachjustice/osrs-trader/issues/42");
} else if (endpoint.includes("/issues?") && args.includes("--slurp")) {
  console.log(JSON.stringify([created ? [created] : []]));
} else if (endpoint.endsWith("/issues/42/parent")) {
  if (!created?.parent) {
    console.log('{"status":"404"}');
    console.error("gh: No parent issue found (HTTP 404)");
    process.exit(1);
  }
  console.log(JSON.stringify({ number: created.parent, repository_url: ${JSON.stringify(repoURL)} }));
} else if (args.includes("POST") && endpoint.endsWith("/issues/771/sub_issues")) {
  write(args.join(" "));
  failAt("link");
  if (created.parent) throw Error("duplicate link");
  created.parent = 771;
  save();
  failAt("link-response");
  console.log("{}");
} else if (command === "issue" && action === "edit") {
  write(args.join(" "));
  failAt("label");
  if (!created.parent || created.labels.length) throw Error("unexpected label write");
  created.labels.push({ name: "ready-for-agent" });
  save();
  failAt("label-response");
} else if (endpoint.endsWith("/issues/42")) {
  console.log(JSON.stringify(args.includes(".id") ? created.id : created));
} else {
  write(args.join(" "));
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
  return { run, plan, body, revision, calls, reads, prompt, discussion, published, selectResearch, setIssues };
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
  assert.notEqual(run("--apply", file, digest).status, 0);
  const fresh = plan();
  assert.notEqual(fresh.digest, digest);
  const resumed = run("--apply", fresh.file, fresh.digest);
  assert.equal(resumed.status, 0, resumed.stderr);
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

test("rejects invalid parents before reading or dispatching children", (t) => {
  const { run, plan, revision, calls, reads, setIssues } = fixture(t, true);
  const approved = plan();
  const invalid = [
    [{ number: 771, state: "closed" }, "## Child issue requirements\nMeasure CI."],
    [{ number: 771, state: "open", pull_request: {} }, "## Child issue requirements\nMeasure CI."],
    [{ number: 771, state: "open" }, "## Background\nMeasure CI."],
    [{ number: 771, state: "open" }, "\`\`\`md\n## Child issue requirements\nMeasure CI.\n\`\`\`"],
    [{ number: 771, state: "open" }, "## Child issue requirements\n  ## Background\nMeasure CI."],
    [{ number: 771, state: "open" }, "## Child issue requirements\n \n# Background\nMeasure CI."],
  ];
  for (const [parent, body] of invalid) {
    setIssues({ listed: [child(42)], parent });
    writeFileSync(revision, body);
    writeFileSync(reads, "");
    for (const args of [["--plan"], ["--apply", approved.file, approved.digest]]) {
      const result = run(...args);
      assert.notEqual(result.status, 0);
      assert.match(result.stderr, /open issue|nonempty/);
    }
    assert.doesNotMatch(readFileSync(reads, "utf8"), /children|blockers|brief 42/);
  }
  assert.equal(readFileSync(calls, "utf8"), "");
});

test("foreign sub-issues contribute no readiness, history, or trial budget", (t) => {
  const { plan, reads, prompt, setIssues } = fixture(t);
  setIssues({ listed: [
    child(42, { repository_url: "https://api.github.com/repos/someone/else" }),
    child(43, { state: "closed", repository_url: "https://api.github.com/repos/someone/else" }),
  ] });
  const preview = JSON.parse(readFileSync(plan().file, "utf8"));
  assert.deepEqual(preview.snapshot.children, []);
  assert.equal(preview.actions[0].type, "create-issue");
  assert.doesNotMatch(readFileSync(reads, "utf8"), /issues\/(42|43)|brief (42|43)/);
  assert.doesNotMatch(readFileSync(prompt, "utf8"), /Trial brief/);
});

test("a stale child listing does not prevent assessment after merge closure", (t) => {
  const { run, plan, reads, setIssues } = fixture(t, true);
  setIssues({ listed: [child(42)] });
  const { file, digest } = plan();
  writeFileSync(reads, "");
  setIssues({ listed: [child(42)], live: { 42: ["open", "open", "closed"] } });
  const trial = run("--apply", file, digest);
  assert.equal(trial.status, 0, trial.stderr);
  assert.doesNotMatch(trial.stdout + trial.stderr, /Waiting.*#42/);
  assert.match(readFileSync(reads, "utf8"), /state 42[\s\S]+state 42[\s\S]+state 42/);
  const { snapshot, actions } = JSON.parse(readFileSync(plan().file, "utf8"));
  assert.equal(snapshot.children[0].state, "closed");
  assert.equal(actions[0].type, "create-issue");
});

test("a genuinely open trial prints its issue number after bounded polling", (t) => {
  const { run, plan, reads, setIssues } = fixture(t);
  setIssues({ listed: [child(42), child(43, { repository_url: "https://api.github.com/repos/someone/else" })] });
  const { file, digest } = plan();
  const trial = run("--apply", file, digest);
  assert.equal(trial.status, 0, trial.stderr);
  assert.match(trial.stdout + trial.stderr, /Waiting for open child issues #42\./);
  assert.doesNotMatch(readFileSync(reads, "utf8"), /state 43/);
});

test("an all-skipped draft leaves the older timing for the same commit eligible", (t) => {
  const { run, setIssues } = fixture(t);
  const created_at = "2026-10-03T12:00:00Z";
  const runs = [203, 202, 201].map(id => ({
    id, run_attempt: 1, head_sha: "same", created_at, html_url: `https://github.com/zachjustice/osrs-trader/actions/runs/${id}`,
  }));
  const succeeded = { name: "build", conclusion: "success", started_at: created_at, completed_at: "2026-10-03T12:01:00Z", steps: [] };
  setIssues({ runs, jobs: { 203: [{ conclusion: "skipped" }], 202: [succeeded], 201: [succeeded] } });
  const result = run("--history", "2");
  assert.equal(result.status, 0, result.stderr);
  assert.deepEqual(JSON.parse(result.stdout).map(({ id, wait }) => ({ id, wait })), [{ id: 202, wait: 60 }]);
});

for (const failure of ["create-kill", "create-response", "link", "link-response", "label", "label-response"]) {
  test(`a rerun completes enrollment after ${failure} fails`, (t) => {
    const { run, plan, calls, published, setIssues } = fixture(t);
    const { file, digest } = plan();
    setIssues({ fail: failure });
    const interrupted = run("--apply", file, digest);
    assert.notEqual(interrupted.status, 0);
    const step = failure.split("-")[0];
    if (failure === "create-kill") {
      assert.equal(interrupted.signal, "SIGKILL");
    } else {
      assert.match(interrupted.stderr, step === "create" ? /create.*Cache build/i : new RegExp(`#42.*${step}`, "i"));
    }

    if (failure === "label") {
      const next = run("--plan");
      assert.notEqual(next.status, 0);
      assert.match(next.stderr, /#42.*label/i);
    }
    setIssues({});
    const resumed = run("--apply", file, digest);
    assert.equal(resumed.status, 0, resumed.stderr);
    const issue = JSON.parse(readFileSync(published, "utf8"));
    assert.equal(issue.parent, 771);
    assert.deepEqual(issue.labels, [{ name: "ready-for-agent" }]);
    assert.notEqual(run("--apply", file, digest).status, 0);
    const writes = readFileSync(calls, "utf8");
    assert.equal(writes.match(/issue create/g)?.length, 1);
    assert.equal(writes.match(/sub_issues --method POST/g)?.length, failure === "link" ? 2 : 1);
    assert.equal(writes.match(/issue edit/g)?.length, failure === "label" ? 2 : 1);
    assert.equal(writes.match(/issue comment/g)?.length, 1);
  });
}
