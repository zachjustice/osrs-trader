import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmdirSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { agentInputCandidates } from "./agent-inputs.mjs";
import { api, history, repo } from "./ci-timing.mjs";

const scripts = dirname(fileURLToPath(import.meta.url));
const root = resolve(scripts, "../..");
const scratch = join(root, ".scratch", "ci-optimize");
const trialParent = 771;
const number = /^[1-9]\d*$/;
const digestPattern = /^[a-f0-9]{64}$/;
const digest = (bytes) => createHash("sha256").update(bytes).digest("hex");
const json = (value) => JSON.stringify(value, null, 2) + "\n";
const text = (value) => typeof value === "string" && value.trim() !== "";

const usage = `Usage: ./ci-optimize.sh PARENT [--history N]
       ./ci-optimize.sh PARENT --plan [--history N] [--max-trials N] [--research FILE]
       ./ci-optimize.sh PARENT --apply PREVIEW DIGEST

--plan     Collect timings and save the exact inputs and proposed actions locally.
--apply    Apply only the reviewed preview with its approval digest. Merges to main deploy.
--research Include selected public research. Each line is ISSUE PR|- DIGEST
           using a digest from agent-inputs.mjs preview. Default: no discussion.
--history  Maximum number of recent timing samples (default 16, maximum 100).
--max-trials  Maximum new issues in one plan (default 3).`;

function readResearch(file) {
  if (!file) return [];
  return readFileSync(file, "utf8")
    .split(/\r?\n/).map((line) => line.trim()).filter(Boolean).map((line) => {
      const [issue, pr, digest, extra] = line.split(/\s+/);
      if (!number.test(issue) || !(pr === "-" || number.test(pr)) || !digestPattern.test(digest) || extra) {
        throw new Error("Research selections use ISSUE PR|- DIGEST.");
      }
      return { issue: Number(issue), pr: pr === "-" ? null : Number(pr), digest };
    });
}

function getSnapshot(parent, selections) {
  const issue = api(`issues/${parent}`);
  if (issue.number !== parent || issue.state !== "open" || issue.pull_request) {
    throw new Error(`#${parent} must be an open issue.`);
  }
  const children = api(`issues/${parent}/sub_issues?per_page=100`, "--paginate", "--slurp").flat()
    .filter((child) => child.repository_url === `https://api.github.com/repos/${repo}`)
    .map(({ number, id, state, labels, assignees }) => ({
      number, id, state, labels: labels.map(({ name }) => name).sort(),
      assignees: assignees.map(({ login }) => login).sort(),
    }));
  const ready = children.filter(({ state, labels }) =>
    state === "open" && labels.includes("ready-for-agent") && !labels.includes("ready-for-human") && !labels.includes("research"));
  const login = ready.length ? execFileSync("gh", ["api", "user", "--jq", ".login"], { encoding: "utf8" }).trim() : "";
  if (ready.length && !login) throw new Error("Could not determine the authenticated GitHub login.");
  const frontier = ready.filter(({ assignees }) => !assignees.length || assignees.includes(login))
    .map(({ number, assignees }) => {
      const blockers = api(`issues/${number}`, "--jq", ".issue_dependencies_summary.blocked_by");
      if (!Number.isSafeInteger(blockers) || blockers < 0) throw new Error(`Invalid blocker count for #${number}.`);
      return { number, assignedToOperator: assignees.includes(login), blockers };
    });
  const briefs = [parent, ...children.map((child) => child.number)].map((issue) => {
    const [brief] = agentInputCandidates(repo, issue);
    if (!brief || brief.kind !== "Issue specification") throw new Error(`Missing issue identity for #${issue}.`);
    return brief;
  });
  const requirements = briefs[0].body.replace(/\r/g, "")
    .match(/^## Child issue requirements[\t ]*\n([\s\S]*?)(?=^## |(?![\s\S]))/m)?.[1];
  if (!text(requirements)) throw new Error(`Add a nonempty '## Child issue requirements' section to #${parent}.`);

  const sources = new Map();
  const discussion = selections.map(({ issue, pr, digest }) => {
    if (!briefs.some((brief) => brief.issue === issue)) throw new Error(`Research #${issue} is outside this parent.`);
    const key = `${issue}/${pr}`;
    if (!sources.has(key)) sources.set(key, agentInputCandidates(repo, issue, pr, { discussion: true }));
    const entry = sources.get(key).find((candidate) => candidate.digest === digest);
    if (!entry) throw new Error(`Selected research for #${pr ?? issue} changed or is unavailable.`);
    return entry;
  });

  execFileSync("git", ["fetch", "origin", "main", "--quiet"], { cwd: root });
  const base = execFileSync("git", ["rev-parse", "origin/main"], { cwd: root, encoding: "utf8" }).trim();
  return { base, children, frontier, briefs, discussion, requirements };
}

function plan(parent, { maxTrials, limit, selections }) {
  const snapshot = getSnapshot(parent, selections);
  const open = snapshot.children.filter((child) => child.state === "open");
  const dir = mkdtempSync(join(scratch, `${parent}.`));
  let actions, timings = [];
  if (open.length > 0) {
    const unblocked = snapshot.frontier.filter(({ blockers }) => blockers === 0);
    const next = unblocked.find(({ assignedToOperator }) => assignedToOperator) ?? unblocked[0];
    if (!next) throw new Error(`Waiting for open child issues ${open.map(({ number }) => `#${number}`).join(" ")}.`);
    actions = [{
      type: "run-trial", issue: next.number, issueDigest: snapshot.briefs.find((brief) => brief.issue === next.number).digest,
      scope: "Claim this child and run the ticket driver, including draft PR, review, CI and conditional merge after timing review.",
    }];
  } else {
    timings = history(limit);
    const policy = readFileSync(join(scripts, "ci-optimization-plan.md"), "utf8");
    const output = join(dir, "plan.json");
    execFileSync("codex", ["-a", "never", "exec", "--ignore-user-config", "-s", "read-only", "-c", 'web_search="disabled"',
      "--output-schema", join(scripts, "ci-optimization-plan.schema.json"), "-o", output, "-"], {
      cwd: root, stdio: ["pipe", "inherit", "inherit"],
      input: `${policy}\n\nNew issue budget: ${maxTrials}. Inspect base ${snapshot.base}.\n\n${json({ snapshot, timings })}`,
    });
    const { action, report, tickets } = JSON.parse(readFileSync(output, "utf8"));
    if (!["try", "met", "inconclusive"].includes(action) || !text(report) || !Array.isArray(tickets)
      || (action === "try" ? tickets.length < 1 || tickets.length > maxTrials : tickets.length !== 0)
      || tickets.some((ticket) => !text(ticket?.title) || !text(ticket?.body))) {
      throw new Error("Invalid coordinator proposal.");
    }
    actions = tickets.flatMap(({ title, body }, index) => {
      const proposal = index + 1;
      return [
        { type: "create-issue", proposal, title, body: `${body}\n\n## Requirements from parent #${parent}\n\n${snapshot.requirements}` },
        { type: "link-child", proposal, parent },
        { type: "label-issue", proposal, label: "ready-for-agent" },
      ];
    });
    actions.push({ type: "comment", issue: parent, body: `${report}\n\nOptimizer assessment: **${action}**.\n` });
  }
  const preview = join(dir, "preview.json");
  const bytes = json({ version: 1, repo, parent, snapshot, timings, actions });
  writeFileSync(preview, bytes, { mode: 0o600 });
  console.log(`Preview: ${preview}\nApproval digest: ${digest(bytes)}`);
}

function gh(args, capture = false) {
  return execFileSync("gh", [...args, "--repo", repo], {
    encoding: "utf8", stdio: ["ignore", capture ? "pipe" : "inherit", "inherit"],
  });
}

function readApprovedPreview(parent, path, approval) {
  if (!digestPattern.test(approval)) throw new Error("Supply the maintainer's approval digest.");
  const bytes = readFileSync(path);
  if (digest(bytes) !== approval) throw new Error("Preview changed. Review a fresh preview before applying.");
  const preview = JSON.parse(bytes);
  if (preview.version !== 1 || preview.repo !== repo || preview.parent !== parent || !preview.actions?.length) {
    throw new Error("Preview belongs to a different optimizer, repository or parent.");
  }
  return preview;
}

function dispatch(parent, issue, path, approval) {
  const { actions, snapshot } = readApprovedPreview(parent, path, approval);
  const trial = actions.find((action) => action.type === "run-trial" && action.issue === issue);
  if (!trial || !digestPattern.test(trial.issueDigest) || !existsSync(join(scratch, `applied-${approval}`))) {
    throw new Error(`Trial #${issue} requires an applied optimizer preview.`);
  }
  writeFileSync(join(scratch, `dispatched-${approval}-${issue}`), "", { flag: "wx", mode: 0o600 });
  console.log(JSON.stringify({ issueDigest: trial.issueDigest, base: snapshot.base }));
}

function apply(parent, path, approval) {
  const { snapshot, actions } = readApprovedPreview(parent, path, approval);
  const lock = join(scratch, `${parent}.lock`);
  mkdirSync(lock);
  try {
    const selections = snapshot.discussion.map(({ issue, pr, digest }) => ({ issue, pr, digest }));
    if (json(getSnapshot(parent, selections)) !== json(snapshot)) {
      throw new Error("Planner inputs changed. Review a fresh preview before applying.");
    }
    // Consume before the first write. A partially applied batch must be inspected
    // before a new approval so a retry cannot create duplicate issues.
    writeFileSync(join(scratch, `applied-${approval}`), "", { flag: "wx", mode: 0o600 });
    const dir = mkdtempSync(join(scratch, `apply-${parent}.`));
    const proposals = new Map();
    const bodyFile = join(dir, "body.md");
    for (const action of actions) {
      switch (action.type) {
        case "create-issue": {
          writeFileSync(bodyFile, action.body, { mode: 0o600 });
          const url = gh(["issue", "create", `--title=${action.title}`, "--body-file", bodyFile], true).trim();
          console.log(`Created ${url}`);
          const ticket = url.match(new RegExp(`^https://github\\.com/${repo}/issues/([1-9]\\d*)$`))?.[1];
          if (!ticket) throw new Error("Could not identify newly created issue.");
          proposals.set(action.proposal, ticket);
          break;
        }
        case "link-child": {
          const id = api(`issues/${proposals.get(action.proposal)}`, "--jq", ".id");
          if (!Number.isSafeInteger(id) || id <= 0) throw new Error("Could not identify issue to link.");
          api(`issues/${action.parent}/sub_issues`, "--method", "POST", "-F", `sub_issue_id=${id}`);
          break;
        }
        case "label-issue":
          gh(["issue", "edit", proposals.get(action.proposal), "--add-label", action.label]);
          break;
        case "comment":
          writeFileSync(bodyFile, action.body, { mode: 0o600 });
          gh(["issue", "comment", String(action.issue), "--body-file", bodyFile]);
          break;
        case "run-trial":
          execFileSync(join(root, "ticket-afk.sh"), [String(parent), "--ci-trial", String(action.issue), resolve(path), approval], {
            cwd: root, stdio: "inherit",
          });
          break;
        default:
          throw new Error(`Unknown optimizer action ${action.type}.`);
      }
    }
  } finally {
    rmdirSync(lock);
  }
}

function main([parent, mode, ...args]) {
  if (parent === "--help") { console.log(usage); return; }
  if (parent === "--dispatch") {
    const [issue, path, approval] = args;
    if (Number(mode) !== trialParent || !number.test(issue) || args.length !== 3) throw new Error("Invalid optimizer dispatch.");
    dispatch(Number(mode), Number(issue), path, approval);
    return;
  }
  if (!number.test(parent) || !Number.isSafeInteger(Number(parent))) throw new Error(usage);
  const target = Number(parent);
  if (["--apply", "--plan"].includes(mode) && target !== trialParent) {
    throw new Error(`Optimizer plans and trials are scoped to #${trialParent}.`);
  }
  if (mode === "--apply") {
    if (args.length !== 2) throw new Error(`Approval required.\n${usage}`);
    mkdirSync(scratch, { recursive: true });
    apply(target, args[0], args[1]);
    return;
  }
  let options = mode === "--plan" ? args : mode === undefined ? [] : [mode, ...args];
  let limit = 16, maxTrials = 3, research;
  while (options.length) {
    const [option, value, ...remaining] = options;
    if (option === "--history" && number.test(value) && Number(value) <= 100) limit = Number(value);
    else if (mode === "--plan" && option === "--max-trials" && number.test(value) && Number(value) <= 9999) maxTrials = Number(value);
    else if (mode === "--plan" && option === "--research" && value) research = value;
    else throw new Error(usage);
    options = remaining;
  }
  if (mode === "--plan") {
    mkdirSync(scratch, { recursive: true });
    plan(target, { maxTrials, limit, selections: readResearch(research) });
  } else {
    console.log(json(history(limit)).trimEnd());
  }
}

try {
  main(process.argv.slice(2));
} catch (error) {
  console.error(error.message);
  process.exitCode = 1;
}
