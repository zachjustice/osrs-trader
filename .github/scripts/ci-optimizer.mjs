import { execFileSync } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, renameSync, rmdirSync, writeFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { agentInputCandidates } from "./agent-inputs.mjs";
import { api, history, repo } from "./ci-timing.mjs";

const scripts = dirname(fileURLToPath(import.meta.url));
const root = resolve(scripts, "../..");
const scratch = join(root, ".scratch", "ci-optimize");
const trialParent = 771;
const repoURL = `https://api.github.com/repos/${repo}`;
const previewVersion = 2;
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

function issueBrief(issue) {
  const [brief] = agentInputCandidates(repo, issue);
  if (!brief || brief.kind !== "Issue specification") throw new Error(`Missing issue identity for #${issue}.`);
  return brief;
}

function childRequirements(body) {
  const lines = body.replace(/\r\n/g, "\n").split("\n");
  let fence;
  let start = -1;
  for (const [index, line] of lines.entries()) {
    const delimiter = line.match(/^ {0,3}(`{3,}|~{3,})(.*)$/);
    if (fence) {
      if (delimiter && delimiter[1].startsWith(fence) && !delimiter[2].trim()) fence = undefined;
      continue;
    }
    if (delimiter) {
      fence = delimiter[1];
      continue;
    }
    const heading = line.match(/^ {0,3}(#{1,2})(?:[\t ]+(.*)|$)/);
    if (!heading) continue;
    if (start !== -1) return lines.slice(start, index).join("\n");
    if (heading[1] === "##" && heading[2]?.replace(/[\t ]+#+[\t ]*$/, "").trim() === "Child issue requirements") {
      start = index + 1;
    }
  }
  return start === -1 ? "" : lines.slice(start).join("\n");
}

function readParent(parent) {
  const issue = api(`issues/${parent}`);
  if (issue.number !== parent || issue.state !== "open" || issue.pull_request) {
    throw new Error(`#${parent} must be an open issue.`);
  }
  const brief = issueBrief(parent);
  const requirements = childRequirements(brief.body);
  if (!text(requirements)) throw new Error(`Add a nonempty '## Child issue requirements' section to #${parent}.`);
  return { brief, requirements };
}

function listChildren(parent) {
  return api(`issues/${parent}/sub_issues?per_page=100`, "--paginate", "--slurp").flat()
    .filter((child) => child.repository_url === repoURL);
}

function childState(issue) {
  const { state } = api(`issues/${issue}`, "--jq", "{state}");
  if (state !== "open" && state !== "closed") throw new Error(`Invalid state for child #${issue}.`);
  return state;
}

function waiting(issues) {
  return `Waiting for open child issues ${issues.map((issue) => `#${issue}`).join(" ")}.`;
}

function githubLogin() {
  const login = execFileSync("gh", ["api", "user", "--jq", ".login"], { encoding: "utf8", timeout: 60_000 }).trim();
  if (!login) throw new Error("Could not determine the authenticated GitHub login.");
  return login;
}

function getSnapshot(parent, selections, { brief, requirements }, excluded = []) {
  const children = listChildren(parent).filter((child) => !excluded.includes(child.number))
    .map(({ number, id, state, labels, assignees }) => ({
      number, id, state: state === "open" ? childState(number) : state,
      labels: labels.map(({ name }) => name).sort(),
      assignees: assignees.map(({ login }) => login).sort(),
    }));
  const ready = children.filter(({ state, labels }) =>
    state === "open" && labels.includes("ready-for-agent") && !labels.includes("ready-for-human") && !labels.includes("research"));
  const login = ready.length ? githubLogin() : "";
  const frontier = ready.filter(({ assignees }) => !assignees.length || assignees.includes(login))
    .map(({ number, assignees }) => {
      const blockers = api(`issues/${number}`, "--jq", ".issue_dependencies_summary.blocked_by");
      if (!Number.isSafeInteger(blockers) || blockers < 0) throw new Error(`Invalid blocker count for #${number}.`);
      return { number, assignedToOperator: assignees.includes(login), blockers };
    });
  const briefs = [brief, ...children.map((child) => issueBrief(child.number))];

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
  const parentInput = readParent(parent);
  const pending = readPublication(parent);
  if (pending) throw new Error(pendingMessage(pending));
  const snapshot = getSnapshot(parent, selections, parentInput);
  const open = snapshot.children.filter((child) => child.state === "open");
  const dir = mkdtempSync(join(scratch, `${parent}.`));
  let actions, timings = [];
  if (open.length > 0) {
    const unblocked = snapshot.frontier.filter(({ blockers }) => blockers === 0);
    const next = unblocked.find(({ assignedToOperator }) => assignedToOperator) ?? unblocked[0];
    if (!next) throw new Error(waiting(open.map(({ number }) => number)));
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
      const marker = `<!-- ci-optimizer proposal ${randomUUID()} -->`;
      return [
        { type: "create-issue", proposal, title, body: `${body}\n\n## Requirements from parent #${parent}\n\n${snapshot.requirements.trimEnd()}\n\n${marker}\n` },
        { type: "link-child", proposal, parent },
        { type: "label-issue", proposal, label: "ready-for-agent" },
      ];
    });
    actions.push({ type: "comment", issue: parent, body: `${report}\n\nOptimizer assessment: **${action}**.\n` });
  }
  const preview = join(dir, "preview.json");
  // Each dispatch approval is single-use, including when an isolated worker pauses.
  const bytes = json({ version: previewVersion, id: randomUUID(), repo, parent, snapshot, timings, actions });
  writeFileSync(preview, bytes, { mode: 0o600 });
  console.log(`Preview: ${preview}\nApproval digest: ${digest(bytes)}`);
}

function gh(args, capture = false) {
  return execFileSync("gh", [...args, "--repo", repo], {
    encoding: "utf8", timeout: 60_000, stdio: ["ignore", capture ? "pipe" : "inherit", "inherit"],
  });
}

function readApprovedPreview(parent, path, approval) {
  if (!digestPattern.test(approval)) throw new Error("Supply the maintainer's approval digest.");
  const bytes = readFileSync(path);
  if (digest(bytes) !== approval) throw new Error("Preview changed. Review a fresh preview before applying.");
  const preview = JSON.parse(bytes);
  if (preview.version !== previewVersion) throw new Error("Preview format changed. Review a fresh preview before applying.");
  if (preview.repo !== repo || preview.parent !== parent || !preview.actions?.length) {
    throw new Error("Preview belongs to a different optimizer, repository or parent.");
  }
  return preview;
}

const appliedFile = (approval) => join(scratch, `applied-${approval}`);
const publicationFile = (parent) => join(scratch, `publication-${parent}.json`);

function readPublication(parent) {
  const file = publicationFile(parent);
  if (!existsSync(file)) return null;
  const progress = JSON.parse(readFileSync(file, "utf8"));
  return existsSync(appliedFile(progress.approval)) ? null : progress;
}

function savePublication(parent, progress) {
  const file = publicationFile(parent);
  const temp = `${file}.${process.pid}.tmp`;
  writeFileSync(temp, json(progress), { mode: 0o600 });
  renameSync(temp, file);
}

function pendingMessage({ pending, path, approval }) {
  const description = pending?.issue ? `#${pending.issue} at the ${pending.step} step`
    : pending ? `create step for "${pending.title}"` : "publication after enrollment";
  return `Pending ${description}. Rerun --apply "${path}" ${approval}.`;
}

function recoverCreation(parent, progress, actions) {
  const { pending } = progress;
  if (pending?.step !== "create") return;
  const action = actions.find((action) => action.type === "create-issue" && action.proposal === pending.proposal);
  const normalized = (body) => body.replace(/\r\n/g, "\n").trimEnd();
  // Look up the exact approved body, including its unique marker. Creating
  // again when GitHub may still be processing the first request is unsafe.
  const matches = api("issues?state=all&per_page=100", "--paginate", "--slurp").flat().filter((issue) =>
    !issue.pull_request && issue.repository_url === repoURL && issue.user?.login === pending.login
    && issue.title === action.title.trim() && normalized(issue.body ?? "") === normalized(action.body));
  const issue = matches[0]?.number;
  if (matches.length !== 1 || !Number.isSafeInteger(issue) || issue <= 0) {
    throw new Error("Could not uniquely confirm the issue from the earlier create request.");
  }
  progress.pending = { ...pending, issue, step: "link" };
  savePublication(parent, progress);
}

function linkedParent(issue) {
  try {
    return api(`issues/${issue}/parent`);
  } catch (error) {
    if (error.stderr?.includes("(HTTP 404)")) return null;
    throw error;
  }
}

function enrollmentIssue(issue) {
  const ticket = api(`issues/${issue}`);
  if (ticket.number !== issue || ticket.repository_url !== repoURL || ticket.state !== "open" || ticket.pull_request) {
    throw new Error(`#${issue} must be an open issue in ${repo}.`);
  }
  return ticket;
}

function dispatch(parent, issue, path, approval) {
  const { actions, snapshot } = readApprovedPreview(parent, path, approval);
  const trial = actions.find((action) => action.type === "run-trial" && action.issue === issue);
  if (!trial || !digestPattern.test(trial.issueDigest) || !existsSync(appliedFile(approval))) {
    throw new Error(`Trial #${issue} requires an applied optimizer preview.`);
  }
  const { brief } = readParent(parent);
  if (brief.digest !== snapshot.briefs[0].digest) throw new Error("Parent issue changed. Review a fresh preview before dispatching.");
  writeFileSync(join(scratch, `dispatched-${approval}-${issue}`), "", { flag: "wx", mode: 0o600 });
  console.log(JSON.stringify({ issueDigest: trial.issueDigest, base: snapshot.base }));
}

function runTrial(parent, issue, path, approval) {
  try {
    execFileSync(join(root, "ticket-afk.sh"), [String(parent), "--ci-trial", String(issue), resolve(path), approval], {
      cwd: root, stdio: "inherit",
    });
  } catch (error) {
    console.error(error.message);
    process.exitCode = 1;
  }

  // The driver can return before GitHub processes the closing reference.
  let state = childState(issue);
  for (let attempts = 0; state === "open" && attempts < 4 && !process.exitCode; attempts++) {
    execFileSync("sleep", ["1"]);
    state = childState(issue);
  }
  const open = listChildren(parent).filter((child) =>
    child.number !== issue && child.state === "open" && childState(child.number) === "open")
    .map((child) => child.number);
  if (state === "open") open.unshift(issue);
  if (open.length) console.log(waiting(open));
}

function lockApply(parent) {
  const dir = join(scratch, `apply-locks-${parent}`);
  mkdirSync(dir, { recursive: true, mode: 0o700 });
  // Register before checking for peers. Simultaneous callers can both stop,
  // but only one can start writing. Dead owners do not block a rerun.
  const lock = mkdtempSync(join(dir, `${process.pid}.`));
  try {
    for (const entry of readdirSync(dir)) {
      const pid = Number(entry.split(".")[0]);
      if (!Number.isSafeInteger(pid) || pid <= 0 || pid === process.pid) continue;
      try {
        process.kill(pid, 0);
      } catch (error) {
        if (error.code !== "ESRCH") throw error;
        try {
          rmdirSync(join(dir, entry));
        } catch (cleanupError) {
          if (cleanupError.code !== "ENOENT") throw cleanupError;
        }
        continue;
      }
      throw new Error(`Another optimizer apply is running for #${parent}.`);
    }
    return () => rmdirSync(lock);
  } catch (error) {
    rmdirSync(lock);
    throw error;
  }
}

function apply(parent, path, approval) {
  const { snapshot, actions } = readApprovedPreview(parent, path, approval);
  const unlock = lockApply(parent);
  let progress;
  try {
    if (existsSync(appliedFile(approval))) throw new Error("This optimizer preview has already been applied.");
    progress = readPublication(parent);
    if (progress && progress.approval !== approval) throw new Error("Finish the pending publication first.");

    const parentInput = readParent(parent);
    const selections = snapshot.discussion.map(({ issue, pr, digest }) => ({ issue, pr, digest }));
    if (progress) {
      if (parentInput.brief.digest !== snapshot.briefs[0].digest) {
        throw new Error("Parent issue changed. Review is required before continuing enrollment.");
      }
      recoverCreation(parent, progress, actions);
      if (progress.pending?.issue) console.log(`Resuming enrollment of #${progress.pending.issue}.`);
    }
    const excluded = progress ? Object.values(progress.enrolled) : [];
    if (progress?.pending?.issue) excluded.push(progress.pending.issue);
    if (json(getSnapshot(parent, selections, parentInput, excluded)) !== json(snapshot)) {
      throw new Error(progress ? "Planner inputs changed during enrollment. Maintainer review is required."
        : "Planner inputs changed. Review a fresh preview before applying.");
    }

    const dir = mkdtempSync(join(scratch, `apply-${parent}.`));
    const bodyFile = join(dir, "body.md");
    for (const action of actions) {
      switch (action.type) {
        case "create-issue": {
          progress ??= { path: resolve(path), approval, enrolled: {}, pending: null };
          if (progress.enrolled[action.proposal] || progress.pending?.proposal === action.proposal) break;
          writeFileSync(bodyFile, action.body, { mode: 0o600 });
          progress.pending = { step: "create", proposal: action.proposal, title: action.title, login: githubLogin() };
          savePublication(parent, progress);
          const url = gh(["issue", "create", `--title=${action.title}`, "--body-file", bodyFile], true).trim();
          const issue = Number(url.match(new RegExp(`^https://github\\.com/${repo}/issues/([1-9]\\d*)$`))?.[1]);
          if (!Number.isSafeInteger(issue)) throw new Error("Could not identify newly created issue.");
          progress.pending = { ...progress.pending, issue, step: "link" };
          savePublication(parent, progress);
          console.log(`Created ${url}`);
          break;
        }
        case "link-child": {
          if (progress.enrolled[action.proposal] || progress.pending.step === "label") break;
          const { issue } = progress.pending;
          const ticket = enrollmentIssue(issue);
          if (!Number.isSafeInteger(ticket.id) || ticket.id <= 0) throw new Error(`Could not identify #${issue} to link.`);
          const linked = linkedParent(issue);
          if (!linked) {
            api(`issues/${action.parent}/sub_issues`, "--method", "POST", "-F", `sub_issue_id=${ticket.id}`);
          } else if (linked.number !== action.parent || linked.repository_url !== repoURL) {
            throw new Error(`#${issue} already belongs to a different parent.`);
          }
          progress.pending.step = "label";
          savePublication(parent, progress);
          break;
        }
        case "label-issue": {
          if (progress.enrolled[action.proposal]) break;
          const { issue } = progress.pending;
          const ticket = enrollmentIssue(issue);
          const linked = linkedParent(issue);
          if (linked?.number !== parent || linked.repository_url !== repoURL) {
            throw new Error(`#${issue} no longer belongs to #${parent}.`);
          }
          if (!ticket.labels.some(({ name }) => name === action.label)) {
            gh(["issue", "edit", String(issue), "--add-label", action.label]);
          }
          progress.enrolled[action.proposal] = issue;
          progress.pending = null;
          savePublication(parent, progress);
          break;
        }
        case "comment":
          writeFileSync(bodyFile, action.body, { mode: 0o600 });
          writeFileSync(appliedFile(approval), "", { flag: "wx", mode: 0o600 });
          progress = null;
          gh(["issue", "comment", String(action.issue), "--body-file", bodyFile]);
          break;
        case "run-trial":
          writeFileSync(appliedFile(approval), "", { flag: "wx", mode: 0o600 });
          runTrial(parent, action.issue, path, approval);
          break;
        default:
          throw new Error(`Unknown optimizer action ${action.type}.`);
      }
    }
  } catch (error) {
    if (progress) throw new Error(`${pendingMessage(progress)} ${error.message}`);
    throw error;
  } finally {
    unlock();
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
