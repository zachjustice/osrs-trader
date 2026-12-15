import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export const repo = "zachjustice/osrs-trader";
const workflow = "actions/workflows/pr-ci.yml";

export function api(path, ...args) {
  return JSON.parse(execFileSync("gh", [
    "api", "-H", "X-GitHub-Api-Version: 2026-03-10",
    `repos/${repo}/${path}`, ...args,
  ], { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], timeout: 60_000, maxBuffer: 16 * 1024 * 1024 }));
}

function seconds(start, end) {
  const value = (Date.parse(end) - Date.parse(start)) / 1000;
  if (!Number.isFinite(value) || value < 0) throw new Error("Invalid Actions timestamps");
  return value;
}

export function timing(run) {
  const jobs = api(`actions/runs/${run.id}/attempts/${run.run_attempt}/jobs?per_page=100`);
  if (jobs.total_count !== jobs.jobs.length) throw new Error("Too many jobs for timing sample");
  const started = jobs.jobs.filter(job => job.conclusion !== "skipped");
  if (started.some(job => job.conclusion !== "success")) throw new Error("Unsuccessful timing sample");
  const measurements = started.map(job => ({
    name: job.name,
    start: seconds(run.created_at, job.started_at),
    end: seconds(run.created_at, job.completed_at),
    steps: job.steps.filter(step => step.conclusion === "success").map(step => ({
      name: step.name, seconds: seconds(step.started_at, step.completed_at),
    })),
  }));
  return {
    id: run.id, url: run.html_url, sha: run.head_sha, created: run.created_at,
    jobs: measurements, wait: Math.max(0, ...measurements.map(job => job.end)),
  };
}

export function history(limit) {
  const list = api(`${workflow}/runs?event=pull_request&status=success&per_page=100`);
  const seen = new Set();
  const samples = [];
  for (const run of list.workflow_runs) {
    if (run.run_attempt !== 1 || seen.has(run.head_sha)) continue;
    const sample = timing(run);
    // Draft workflows report success with every job skipped.
    if (!sample.jobs.length) continue;
    seen.add(run.head_sha);
    samples.push(sample);
    if (samples.length === limit) break;
  }
  return samples;
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  console.log(JSON.stringify(history(Number(process.argv[2])), null, 2));
}
