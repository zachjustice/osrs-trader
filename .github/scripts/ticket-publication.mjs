// Only the trusted driver sees this file and the per-ticket authorization.
// A clean checkout, an existing PR or a matching branch name alone grants nothing.
import { execFileSync } from "node:child_process";
import { existsSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { e2eJobs, plainJobs, raceJobs, scriptJobs, webJobs } from "./pr-ci-jobs.mjs";

const scratch = fileURLToPath(new URL("../../.scratch", import.meta.url));
const execute = (cmd, ...args) => execFileSync(cmd, args, {
  encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 64 * 1024 * 1024,
});
const git = (...args) => execute("git", ...args).trimEnd();
const read = path => readFileSync(path, "utf8");
class Hold extends Error {}
function requireEvidence(condition, reason) {
  if (!condition) throw new Hold(reason);
}

export function description(ticket) {
  return {
    title: `Implement ticket #${ticket}`,
    body: `## Summary\n\nCloses #${ticket}.\n\n## Verification\n\nThe driver requires independent review and passing PR CI before merge.`,
  };
}

export function requireDescription(ticket, pr) {
  const expected = description(ticket);
  requireEvidence(pr.title === expected.title && pr.body?.replaceAll("\r\n", "\n") === expected.body,
    "PR title or body changed");
}

// Check both sides of moves as separate paths. Treat unfamiliar paths,
// executable control files and policy instructions as requiring supervision.
export function routinePaths(base, tree) {
  const names = execute("git", "diff", "--no-renames", "--no-ext-diff", "--name-only", "-z", base, tree, "--")
    .split("\0").filter(Boolean);
  requireEvidence(names.length > 0, "empty change");
  for (const name of names) {
    requireEvidence(/^(?:(?:cmd|internal|e2e|web|runelite-plugin|docs|tuning)\/[a-zA-Z0-9_./-]+|README\.md)$/.test(name) &&
      !/(^|\/)(\.|agents\.md$|claude\.md$|codeowners$|deploy|ticket-afk|ci-optimize|approval|credentials|secrets?\.)/i.test(name) &&
      !/^(docs\/agents\/|e2e\/tools\/load\/production\/)/.test(name),
    "sensitive or unfamiliar change requires maintainer review");
  }
  return names;
}

export function requireChecks(names, checks) {
  const changed = pattern => names.some(path => pattern.test(path));
  const required = {
    go: changed(/^(cmd|internal|web|runelite-plugin|e2e)\//),
    web: changed(/^web\//),
    "runelite-plugin": changed(/^runelite-plugin\//),
    scripts: changed(/^e2e\/tools\/load\/production\//),
  };
  if (required.go) {
    const goJobs = changed(/^(cmd|internal)\//) ? raceJobs : plainJobs;
    for (const name of [...goJobs, ...e2eJobs]) required[name] = true;
  }
  if (required.web) {
    for (const name of webJobs) required[name] = true;
  }
  if (required.scripts) {
    for (const name of scriptJobs) required[name] = true;
  }
  for (const [name, applicable] of Object.entries(required)) {
    const matching = checks.filter(check => check.name === name);
    requireEvidence(matching.length === 1 && (matching[0].conclusion === "success" ||
      (!applicable && matching[0].conclusion === "skipped")),
    "missing or unsuccessful required PR CI job");
  }
}

function checkOrigin(repository) {
  const urls = [`git@github.com:${repository}`, `https://github.com/${repository}`, `ssh://git@github.com/${repository}`];
  for (const flags of [[], ["--push"]]) {
    const url = git("remote", "get-url", ...flags, "--all", "origin");
    requireEvidence(urls.includes(url.replace(/\.git$/, "")), "unexpected origin repository");
  }
}

function remoteHeads(repository, branch, base) {
  checkOrigin(repository);
  const refs = git("ls-remote", "--refs", "origin", "refs/heads/main", branch)
    .split("\n").map(line => line.split("\t"));
  const heads = new Map(refs.map(([sha, ref]) => [ref, sha]));
  requireEvidence(heads.get("refs/heads/main") === base, "base changed during ticket run");
  return heads.get(branch) ?? "";
}

function guard() {
  const [, , action, repository, ticket, pr, phase] = process.argv;
  const revision = process.env.TICKET_REVISION;
  const epic = process.env.TICKET_EPIC;
  requireEvidence(repository === "zachjustice/osrs-trader" && /^[1-9][0-9]*$/.test(ticket) &&
    /^[1-9][0-9]*$/.test(epic) && /^[a-f0-9]{64}$/.test(revision) &&
    read(join(scratch, "agent-input-previews", "ticket-" + ticket, "revision")) === revision,
  "ticket revision changed");
  const branch = "refs/heads/ticket/" + ticket;
  const base = git("rev-parse", "refs/remotes/origin/main");
  let head = git("rev-parse", "HEAD");
  requireEvidence(git("symbolic-ref", "HEAD") === branch && !git("status", "--porcelain"), "ticket checkout changed");
  const remote = remoteHeads(repository, branch, base);
  const file = join(process.env.RUNNER_TEMP, "publication.json");
  const scope = { repository, epic, ticket, revision, base };
  const release = join(scratch, "agent-input-previews", "ticket-" + ticket, "revision.requeued");
  let record;
  if (!existsSync(file)) {
    requireEvidence(action === "check" && phase === "implement" && !pr && !remote && head === base,
      "existing work has no authorization for this ticket");
    record = { ...scope, head, published: "", pr: "" };
  } else {
    record = JSON.parse(read(file));
    // A maintainer requeue permits a new selection, never a new branch
    // or PR. An unpublished untouched checkout can fast-forward to main.
    if (action === "check" && existsSync(release) && read(release) === record.revision) {
      record.revision = revision;
      if (!remote && !record.published && !pr && !record.pr && head === record.head &&
          head === record.base && head !== base && phase === "implement") {
        git("-c", "core.hooksPath=/dev/null", "merge", "--ff-only", "--no-overwrite-ignore", base);
        head = record.head = record.base = git("rev-parse", "HEAD");
      }
    }
    requireEvidence(Object.entries(scope).every(([key, value]) => record[key] === value),
      "ticket, epic, revision or base changed since authorization");
  }

  if (action === "accept") {
    // Charge fix attempts and classify the implementation before authorizing
    // its exact imported commit. An interruption earlier cannot publish it.
    const task = JSON.parse(read(join(process.env.RUNNER_TEMP, "agent-task.json")));
    requireEvidence(task.head === record.head && task.base === base && task.ticket === ticket &&
      task.revision === revision && task.phase === phase && task.repository === repository &&
      task.pr === pr && task.baseBranch === "main" &&
      head === read(join(process.env.RUNNER_TEMP, "approved-head")) &&
      (head === record.head || git("show", "-s", "--format=%P", head) === record.head),
    "worker result does not match the authorized task");
    record.head = head;
  }
  requireEvidence(head === record.head, "local ticket head changed");
  requireEvidence(remote === record.published || (remote === head && head !== base),
    "unexpected remote ticket head");
  if (head !== base) routinePaths(base, head);
  if (pr) {
    const view = JSON.parse(execute("gh", "pr", "view", pr, "--repo", repository, "--json",
      "isDraft,isCrossRepository,labels,headRefOid,mergeable,id,number,state,headRefName,baseRefName,title,body"));
    requireEvidence(remote && view.number === Number(pr) && view.id && view.state === "OPEN" &&
      view.isCrossRepository === false && view.headRefName === "ticket/" + ticket &&
      view.baseRefName === "main" && view.headRefOid === remote &&
      !view.labels.some(label => label.name === "ready-for-human") &&
      (!record.pr || (record.pr === pr && record.id === view.id)), "PR identity, head or eligibility changed");
    requireDescription(ticket, view);
    record.pr = pr;
    record.id = view.id;
  } else requireEvidence(!record.pr, "previous PR disappeared");
  record.published = remote;
  writeFileSync(file + ".tmp", JSON.stringify(record), { mode: 0o600, flush: true });
  renameSync(file + ".tmp", file);
  rmSync(release, { force: true });
  if (action === "push" && remote !== head) {
    requireEvidence(head !== base, "missing change");
    if (remote) git("merge-base", "--is-ancestor", remote, head);
    git("push", "--force-with-lease=" + branch + ":" + remote, "origin", head + ":" + branch);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    if (process.argv[2] === "render") process.stdout.write(description(process.argv[3]).body);
    else if (process.argv[2] === "origin") checkOrigin(process.argv[3]);
    else guard();
  } catch (error) {
    console.error(error instanceof Hold ? error.message : "could not verify ticket publication");
    process.exitCode = 78;
  }
}
