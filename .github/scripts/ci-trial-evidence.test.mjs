import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdirSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";

const head = "a".repeat(40);
const base = "b".repeat(40);
const repo = "zachjustice/osrs-trader";
const url = (id) => `https://github.com/${repo}/actions/runs/${id}`;

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), "ci-trial-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, "bin"));
  const report = join(root, "worker.json");
  const response = join(root, "runs.json");
  const runs = {};
  function cohort(name, id, before, after) {
    return {
      name, pairs: before.map((wait, index) => {
        const left = id + index * 2;
        const right = left + 1;
        runs[left] = { sha: base, wait, name };
        runs[right] = { sha: head, wait: after[index], name };
        return { before: url(left), after: url(right) };
      }),
    };
  }
  const evidence = { head, methods: "Paired runs of the same checks on hosted runners.", gaps: [],
    cohorts: [cohort("go", 100, [120, 140, 160], [90, 110, 130])] };
  mkdirSync(response);
  writeFileSync(join(root, "bin", "gh"), `#!/usr/bin/env bash
for arg in "$@"; do
  if [[ "$arg" =~ /actions/runs/([0-9]+) ]]; then
    file="${JSON.stringify(response)}/\${BASH_REMATCH[1]}"
    [[ "$arg" != */jobs?* ]] || file="$file-jobs"
    exec cat "$file"
  fi
done
exit 1
`, { mode: 0o755 });
  return {
    evidence, runs, cohort,
    verify() {
      writeFileSync(report, JSON.stringify(evidence));
      for (const [id, { sha, wait, name, event = "pull_request" }] of Object.entries(runs)) {
        const created = new Date(0).toISOString();
        const jobs = [
          { name: "changes", conclusion: "success", started_at: created,
            completed_at: new Date(1000).toISOString(), steps: [] },
        ];
        if (name === "changes") {
          jobs[0].completed_at = new Date(wait * 1000).toISOString();
        } else {
          jobs.push({ name, conclusion: "success", started_at: created,
            completed_at: new Date(wait * 1000).toISOString(), steps: [] });
        }
        writeFileSync(join(response, id), JSON.stringify({
          id: Number(id), html_url: url(id), path: ".github/workflows/pr-ci.yml",
          head_sha: sha, run_attempt: 1, event, status: "completed", conclusion: "success", created_at: created,
        }));
        writeFileSync(join(response, `${id}-jobs`), JSON.stringify({ total_count: jobs.length, jobs }));
      }
      return spawnSync(process.execPath, [".github/scripts/ci-trial-evidence.mjs", report, head, base], {
        encoding: "utf8", env: { ...process.env, PATH: `${root}/bin:${process.env.PATH}` },
      });
    },
  };
}

test("a verified trial reports median paired savings and links for the reviewed head", (t) => {
  const { verify, evidence, cohort } = fixture(t);
  evidence.cohorts.push(cohort("changes", 200, [80, 100, 110], [80, 100, 110]));
  const result = verify();
  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /Median time saved.*30/);
  assert.match(result.stdout, /Required savings.*10/);
  assert.match(result.stdout, /actions\/runs\/105/);
});

for (const [name, change, reason] of [
  ["too few pairs", ({ evidence }) => evidence.cohorts[0].pairs.pop(), /at least three/],
  ["reused runs", ({ evidence }) => { evidence.cohorts[0].pairs[2] = evidence.cohorts[0].pairs[0]; }, /reused/],
  ["a stale after run", ({ runs }) => { runs[101].sha = base; }, /reviewed head/],
  ["different jobs", ({ runs }) => { runs[101].name = "web"; }, /check set/i],
  ["mixed triggers", ({ runs }) => { runs[101].event = "workflow_dispatch"; }, /mixes workflow triggers/],
  ["a reported gap", ({ evidence }) => { evidence.gaps.push("Missing runner comparison"); }, /Missing runner comparison/],
  ["below 10 seconds", ({ runs }) => { runs[101].wait = 115; runs[103].wait = 135; }, /below.*10/],
  ["below 5 percent", ({ runs }) => {
    [100, 102, 104].forEach(id => { runs[id].wait = 1000; runs[id + 1].wait = 980; });
  }, /below.*50/],
  ["a slowdown in another check set", ({ evidence, cohort }) => {
    evidence.cohorts.push(cohort("web", 200, [80, 100, 110], [91, 101, 111]));
  }, /web.*slowed/],
]) {
  test(`trial evidence rejects ${name}`, (t) => {
    const input = fixture(t);
    change(input);
    const result = input.verify();
    assert.notEqual(result.status, 0);
    assert.match(result.stderr, reason);
  });
}
