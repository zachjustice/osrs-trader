import { readFileSync } from "node:fs";
import { api, repo, timing } from "./ci-timing.mjs";

const sha = /^[a-f0-9]{40}$/;
const nonempty = (value) => typeof value === "string" && value.trim().length > 0;
const runURL = new RegExp(`^https://github\\.com/${repo}/actions/runs/([1-9]\\d*)$`);
const markdown = (value) => value.replaceAll("<!--", "&lt;!--");

function median(values) {
  const ordered = [...values].sort((a, b) => a - b);
  return (ordered[Math.floor((ordered.length - 1) / 2)] + ordered[Math.floor(ordered.length / 2)]) / 2;
}

function readRun(url, revision, side, seen) {
  const id = url?.match?.(runURL)?.[1];
  if (!id) throw new Error("Use full PR CI run links from this repository.");
  if (seen.has(id)) throw new Error(`Run ${id} is reused. Each pair needs independent runs.`);
  seen.add(id);
  let run, sample;
  try {
    run = api(`actions/runs/${id}`);
    if (String(run.id) !== id || run.html_url !== url || run.status !== "completed" || run.conclusion !== "success"
      || run.run_attempt !== 1 || run.path?.split("@")[0] !== ".github/workflows/pr-ci.yml"
      || !["pull_request", "workflow_dispatch"].includes(run.event)) {
      throw new Error("Run must be a completed, successful, first-attempt PR CI run.");
    }
    sample = timing(run);
  } catch {
    throw new Error(`Run ${id} could not be verified as a successful first-attempt PR CI run with complete job timings.`);
  }
  if (run.head_sha !== revision) throw new Error(`Run ${id} does not match the ${side}.`);
  if (!sample.jobs.some(({ name }) => name === "changes")) {
    throw new Error(`Run ${id} did not exercise a PR check set.`);
  }
  const jobs = [...sample.jobs].sort((left, right) => left.name.localeCompare(right.name));
  return { ...sample, jobs, checkSet: JSON.stringify(jobs.map(({ name }) => name)), event: run.event };
}

function measure(evidence, head, base) {
  const { methods, gaps, cohorts } = evidence ?? {};
  if (!sha.test(head) || !sha.test(base) || head === base || evidence?.head !== head) {
    throw new Error("Timing evidence must name the reviewed head and its baseline revision.");
  }
  if (!nonempty(methods) || !Array.isArray(gaps) || !gaps.every(nonempty) || !Array.isArray(cohorts)) {
    throw new Error("The trial needs documented methods, timing pairs and any gaps.");
  }
  if (gaps.length) throw new Error(`Inconclusive timing evidence: ${markdown(gaps.join("; "))}`);
  if (!cohorts.length) throw new Error("Provide at least three comparable before-and-after pairs.");
  const seen = new Set();
  const checkSets = new Set();
  return cohorts.map(({ name, pairs }, index) => {
    if (!nonempty(name) || !Array.isArray(pairs) || pairs.length < 3) {
      throw new Error("Each tested check set needs at least three comparable before-and-after pairs.");
    }
    let checkSet, event;
    const measurements = pairs.map(({ before, after }) => {
      const left = readRun(before, base, "baseline revision", seen);
      const right = readRun(after, head, "reviewed head", seen);
      checkSet ??= left.checkSet;
      event ??= left.event;
      if (left.event !== event || right.event !== event) {
        throw new Error(`Check set ${markdown(name)} mixes workflow triggers.`);
      }
      if (left.checkSet !== checkSet || right.checkSet !== checkSet) {
        throw new Error(`Check set ${markdown(name)} has incomparable jobs in runs ${left.id} and ${right.id}.`);
      }
      return { left, right, saved: left.wait - right.wait };
    });
    if (checkSets.has(checkSet)) throw new Error(`Check set ${markdown(name)} was split across cohorts.`);
    checkSets.add(checkSet);
    const saved = median(measurements.map((pair) => pair.saved));
    const required = index === 0 ? Math.max(10, median(measurements.map(({ left }) => left.wait)) * 0.05) : 0;
    if (saved < required) {
      throw new Error(index === 0
        ? `${markdown(name)} saved ${saved} s at the median, below the required ${required} s.`
        : `${markdown(name)} slowed by ${-saved} s at the median.`);
    }
    return { name, measurements, saved, required };
  });
}

function workerReport(evidence, head) {
  const lines = [`## CI timing trial at \`${head}\``, ""];
  if (!evidence) return [...lines, "Gap: The worker supplied no timing evidence."].join("\n");
  lines.push(`Method: ${markdown(nonempty(evidence.methods) ? evidence.methods : "Unspecified.")}`, "");
  if (Array.isArray(evidence.cohorts)) {
    for (const cohort of evidence.cohorts) {
      if (!nonempty(cohort?.name) || !Array.isArray(cohort.pairs)) continue;
      lines.push(`### ${markdown(cohort.name)}`, "");
      for (const pair of cohort.pairs) {
        if (pair?.before?.match?.(runURL) && pair?.after?.match?.(runURL)) lines.push(`- ${pair.before} → ${pair.after}`);
      }
      lines.push("");
    }
  }
  for (const gap of Array.isArray(evidence.gaps) ? evidence.gaps.filter(nonempty) : []) {
    lines.push(`- Gap: ${markdown(gap)}`);
  }
  return lines.join("\n");
}

const [, , path, head, base, mode] = process.argv;
try {
  let evidence = null;
  try {
    evidence = JSON.parse(readFileSync(path, "utf8"));
  } catch {
    if (mode !== "worker-report") throw new Error("Missing or invalid timing evidence. Supply three comparable pairs for this head.");
  }
  if (mode === "worker-report") {
    console.log(workerReport(evidence, head));
  } else {
    const measurements = measure(evidence, head, base);
    console.log(`${workerReport(evidence, head)}\n\nBaseline revision: \`${base}\`\n`);
    for (const { name, measurements: pairs, saved, required } of measurements) {
      console.log(`### Measured results for ${markdown(name)}\n`);
      console.log(`Trigger: ${pairs[0].left.event}. Job times are relative to run creation.\n`);
      for (const { left, right } of pairs) {
        console.log(`- [Before](${left.url}) ${left.wait} s → [after](${right.url}) ${right.wait} s`);
        for (const [side, run] of [["Before", left], ["After", right]]) {
          const windows = run.jobs.map(({ start, end }) => `${start}–${end} s`).join(", ");
          console.log(`  - ${side}: ${new Date(run.created).toISOString()}, job windows ${windows}`);
        }
      }
      console.log(`\nMedian time saved: ${saved} s. Required savings: ${required} s.\n`);
    }
  }
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
