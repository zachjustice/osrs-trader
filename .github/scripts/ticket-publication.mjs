// Only the trusted driver sees this file and the per-ticket authorization.
// A clean checkout, an existing PR or a matching branch name alone grants nothing.
import { execFileSync, spawnSync } from "node:child_process";
import { existsSync, mkdtempSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath, pathToFileURL } from "node:url";
import { e2eJobs, plainJobs, raceJobs, scriptJobs, webJobs } from "./pr-ci-jobs.mjs";

const scratch = fileURLToPath(new URL("../../.scratch", import.meta.url));
const execute = (cmd, ...args) => execFileSync(cmd, args, {
  encoding: "utf8", stdio: ["ignore", "pipe", "pipe"], maxBuffer: 64 * 1024 * 1024,
});
const git = (...args) => execute("git", ...args).trimEnd();
const read = path => readFileSync(path, "utf8");
export class Hold extends Error {}
export class BaseAdvanced extends Error {}
class ConflictRequired extends Error {}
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
    "PR checks": true,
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

function remoteHeads(repository, branch) {
  checkOrigin(repository);
  const refs = git("ls-remote", "--refs", "origin", "refs/heads/main", branch)
    .split("\n").map(line => line.split("\t"));
  const heads = new Map(refs.map(([sha, ref]) => [ref, sha]));
  const base = heads.get("refs/heads/main");
  requireEvidence(/^[a-f0-9]{40}$/.test(base ?? ""), "could not verify main");
  return { base, remote: heads.get(branch) ?? "" };
}

export function requireCurrentBase(repository, ticket, base, head) {
  const current = remoteHeads(repository, "refs/heads/ticket/" + ticket);
  requireEvidence(current.remote === head, "unexpected remote ticket head");
  if (current.base !== base) {
    throw new BaseAdvanced("main advanced; rechecking ticket");
  }
}

export function requireStrictMain(repository) {
  const rules = JSON.parse(execute("gh", "api", "repos/" + repository + "/rules/branches/main"));
  requireEvidence(rules.some(rule => rule.type === "required_status_checks" &&
    rule.parameters?.strict_required_status_checks_policy === true),
  "main must require branches to be up to date before merging");
}

function ancestor(base, head) {
  const result = spawnSync("git", ["merge-base", "--is-ancestor", base, head]);
  requireEvidence(result.status === 0 || result.status === 1, "could not verify base ancestry");
  return result.status === 0;
}

export function ticketPaths(base, head, tree = head) {
  const common = git("merge-base", "--all", base, head);
  requireEvidence(/^[a-f0-9]{40}$/.test(common), "could not verify ticket merge base");
  return routinePaths(common, tree);
}

function save(file, record) {
  writeFileSync(file + ".tmp", JSON.stringify(record), { mode: 0o600, flush: true });
  renameSync(file + ".tmp", file);
}

function mergedTree(base, head) {
  const merge = spawnSync("git", ["merge-tree", "--write-tree", head, base], { encoding: "utf8" });
  if (merge.status === 1) return null; // The isolated conflict phase resolves this.
  requireEvidence(merge.status === 0 && /^[a-f0-9]{40}\n?$/.test(merge.stdout), "could not merge main");
  const tree = merge.stdout.trim();
  routinePaths(base, tree);
  return tree;
}

function integrateBase(base, head) {
  if (ancestor(head, base)) return base;
  const tree = mergedTree(base, head);
  return tree && git("commit-tree", tree, "-p", head, "-p", base, "-m", "Merge main into ticket");
}

function finishIntegration(file, record, branch) {
  const head = git("rev-parse", "HEAD");
  requireEvidence(git("symbolic-ref", "HEAD") === branch && !git("status", "--porcelain") &&
    (head === record.head || head === record.pendingBaseIntegration), "ticket checkout changed");
  if (head !== record.head) {
    git("-c", "core.hooksPath=/dev/null", "merge", "--ff-only", "--no-overwrite-ignore", record.head);
  }
  delete record.pendingBaseIntegration;
  save(file, record);
}

function refreshTrackingBase(repository, ticket, base, remote) {
  if (git("rev-parse", "refs/remotes/origin/main") !== base) {
    git("fetch", "--quiet", "origin", "+refs/heads/main:refs/remotes/origin/main");
    requireCurrentBase(repository, ticket, base, remote);
    if (git("rev-parse", "refs/remotes/origin/main") !== base) {
      throw new BaseAdvanced("main advanced during fetch; rechecking ticket");
    }
  }
}

function requireRecord(record) {
  const sha = /^[a-f0-9]{40}$/;
  requireEvidence(record && /^[1-9][0-9]*$/.test(record.epic) &&
    /^[a-f0-9]{64}$/.test(record.revision) && sha.test(record.base) && sha.test(record.head) &&
    (record.published === "" || sha.test(record.published)) &&
    (record.pr === "" || (/^[1-9][0-9]*$/.test(record.pr) && typeof record.id === "string" && record.id)) &&
    (record.pendingBaseIntegration === undefined || sha.test(record.pendingBaseIntegration)),
  "invalid ticket authorization record");
}

function verifyHeads(record, { head, remote, pr, allowPending, requeue = false }) {
  const { repository, ticket } = record;
  requireEvidence(head === record.head || (allowPending && head === record.pendingBaseIntegration),
    "local ticket head changed");
  if (record.pendingBaseIntegration) {
    requireEvidence(ancestor(record.pendingBaseIntegration, record.head) && ancestor(record.base, record.head),
      "invalid interrupted base integration");
  }
  requireEvidence(remote === record.published || (remote === record.head && record.head !== record.base),
    "unexpected remote ticket head");
  if (record.head !== record.base) ticketPaths(record.base, record.head);
  if (pr) {
    const view = JSON.parse(execute("gh", "pr", "view", pr, "--repo", repository, "--json",
      "isDraft,isCrossRepository,labels,headRefOid,mergeable,id,number,state,headRefName,baseRefName,title,body"));
    requireEvidence(remote && view.number === Number(pr) && view.id && view.state === "OPEN" &&
      view.isCrossRepository === false && view.headRefName === "ticket/" + ticket &&
      view.baseRefName === "main" && view.headRefOid === remote &&
      (requeue || !view.labels.some(label => label.name === "ready-for-human")) &&
      (!record.pr || (record.pr === pr && record.id === view.id)), "PR identity, head or eligibility changed");
    requireDescription(ticket, view);
    record.pr = pr;
    record.id = view.id;
  } else requireEvidence(!record.pr, "previous PR disappeared");
  record.published = remote;
}

// Fetch otherwise unavailable objects into a disposable Git directory. A
// requeue preview can verify ancestry without touching the driver's refs,
// object store, checkout or publication record.
function inspectBase(base, inspect) {
  const temp = mkdtempSync(join(tmpdir(), "ticket-base-"));
  const objects = git("rev-parse", "--path-format=absolute", "--git-path", "objects");
  const alternate = process.env.GIT_ALTERNATE_OBJECT_DIRECTORIES;
  const objectDirectory = process.env.GIT_OBJECT_DIRECTORY;
  try {
    git("init", "--bare", "--quiet", temp);
    const alternates = objects + (alternate ? ":" + alternate : "");
    if (spawnSync("git", ["cat-file", "-e", base + "^{commit}"]).status !== 0) {
      const url = git("config", "--get", "remote.origin.url");
      execFileSync("git", ["--git-dir", temp, "fetch", "--quiet", "--no-tags", "--no-write-fetch-head", url, base], {
        env: { ...process.env, GIT_OBJECT_DIRECTORY: join(temp, "objects"), GIT_ALTERNATE_OBJECT_DIRECTORIES: alternates },
        stdio: ["ignore", "pipe", "pipe"],
      });
    }
    process.env.GIT_OBJECT_DIRECTORY = join(temp, "objects");
    process.env.GIT_ALTERNATE_OBJECT_DIRECTORIES = alternates;
    inspect();
  } finally {
    if (alternate === undefined) delete process.env.GIT_ALTERNATE_OBJECT_DIRECTORIES;
    else process.env.GIT_ALTERNATE_OBJECT_DIRECTORIES = alternate;
    if (objectDirectory === undefined) delete process.env.GIT_OBJECT_DIRECTORY;
    else process.env.GIT_OBJECT_DIRECTORY = objectDirectory;
    rmSync(temp, { recursive: true, force: true });
  }
}

function inspectAuthorization() {
  const [, , , repository, ticket, pr, checkout, noMerge] = process.argv;
  requireEvidence(repository === "zachjustice/quality-flipping-algorithm" && /^[1-9][0-9]*$/.test(ticket), "invalid ticket identity");
  const branch = "refs/heads/ticket/" + ticket;
  const { base, remote } = remoteHeads(repository, branch);
  let head = remote;
  if (checkout === "worktree") {
    requireEvidence(git("symbolic-ref", "HEAD") === branch && !git("--no-optional-locks", "status", "--porcelain"), "ticket checkout changed");
    head = git("rev-parse", "HEAD");
  } else if (spawnSync("git", ["show-ref", "--verify", "--quiet", branch]).status === 0) {
    head = git("rev-parse", branch);
  }
  const file = join(process.env.RUNNER_TEMP, "publication.json");
  inspectBase(base, () => {
    if (!existsSync(file)) {
      requireEvidence(!pr && !remote && (!head || ancestor(head, base)), "existing work has no authorization for this ticket");
      return;
    }
    const record = JSON.parse(read(file));
    requireRecord(record);
    const pin = join(scratch, "agent-input-previews", "ticket-" + ticket, "revision");
    requireEvidence(record.repository === repository && record.ticket === ticket &&
      [pin, pin + ".requeued"].some(path => existsSync(path) && read(path) === record.revision),
    "ticket revision or authorization changed");
    requireEvidence(ancestor(record.base, base), "main was rewritten since authorization");
    verifyHeads(record, { head, remote, pr, allowPending: true, requeue: true });
    if (record.head !== record.base) ticketPaths(base, record.head);
    if (record.base !== base && !ancestor(record.head, base)) mergedTree(base, record.head);
    if (record.base !== base || record.pendingBaseIntegration) {
      console.log("main advanced; the next run will revalidate the ticket before publication");
    }
  });
  requireCurrentBase(repository, ticket, base, remote);
  if (noMerge !== "1") requireStrictMain(repository);
}

function guard() {
  const [, , action, repository, ticket, pr, phase] = process.argv;
  const revision = process.env.TICKET_REVISION;
  const epic = process.env.TICKET_EPIC;
  requireEvidence(repository === "zachjustice/quality-flipping-algorithm" && /^[1-9][0-9]*$/.test(ticket) &&
    /^[1-9][0-9]*$/.test(epic) && /^[a-f0-9]{64}$/.test(revision) &&
    read(join(scratch, "agent-input-previews", "ticket-" + ticket, "revision")) === revision,
  "ticket revision changed");
  const branch = "refs/heads/ticket/" + ticket;
  const head = git("rev-parse", "HEAD");
  requireEvidence(git("symbolic-ref", "HEAD") === branch && !git("status", "--porcelain"), "ticket checkout changed");
  const { base, remote } = remoteHeads(repository, branch);

  const file = join(process.env.RUNNER_TEMP, "publication.json");
  const scope = { repository, epic, ticket, revision };
  const release = join(scratch, "agent-input-previews", "ticket-" + ticket, "revision.requeued");
  let record;
  if (!existsSync(file)) {
    refreshTrackingBase(repository, ticket, base, remote);
    requireEvidence(action === "check" && phase === "implement" && !pr && !remote && ancestor(head, base),
      "existing work has no authorization for this ticket");
    record = { ...scope, base: head, head, published: "", pr: "" };
  } else {
    record = JSON.parse(read(file));
    requireRecord(record);
    // A maintainer requeue permits a new selection, never a new branch or PR.
    if (action === "check" && existsSync(release) && read(release) === record.revision) {
      record.revision = revision;
    }
    requireEvidence(Object.entries(scope).every(([key, value]) => record[key] === value),
      "ticket, epic or revision changed since authorization");
  }
  if (action === "accept") {
    // Charge fix attempts and classify the implementation before authorizing
    // its exact imported commit. An interruption earlier cannot publish it.
    const task = JSON.parse(read(join(process.env.RUNNER_TEMP, "agent-task.json")));
    const parents = phase === "conflict" ? record.head + " " + record.base : record.head;
    requireEvidence(!record.pendingBaseIntegration && task.head === record.head && task.base === record.base && task.ticket === ticket &&
      task.revision === revision && task.phase === phase && task.repository === repository &&
      task.pr === pr && task.baseBranch === "main" &&
      head === read(join(process.env.RUNNER_TEMP, "approved-head")) &&
      (head === record.head || git("show", "-s", "--format=%P", head) === parents),
    "worker result does not match the authorized task");
    record.head = head;
  }
  verifyHeads(record, { head, remote, pr, allowPending: action === "check" });

  // Persist the accepted worker head before recovery. The clean merge is
  // journaled before changing the checkout so an interruption can finish it.
  save(file, record);
  rmSync(release, { force: true });
  refreshTrackingBase(repository, ticket, base, remote);
  requireEvidence(ancestor(record.base, base), "main was rewritten since authorization");
  if (record.pendingBaseIntegration) {
    finishIntegration(file, record, branch);
    throw new BaseAdvanced("completed interrupted base integration; rechecking ticket");
  }
  if (record.base !== base) {
    if (record.head !== record.base) ticketPaths(base, record.head);
    if (action === "check") {
      const integrated = integrateBase(base, record.head);
      if (integrated && integrated !== record.head) {
        record.pendingBaseIntegration = record.head;
        record.head = integrated;
      }
      record.base = base;
      save(file, record);
      if (record.pendingBaseIntegration) finishIntegration(file, record, branch);
    }
    throw new BaseAdvanced("main advanced; rechecking ticket");
  }
  requireCurrentBase(repository, ticket, base, remote);
  if (action === "check" && pr && remote === head && phase !== "conflict" && !ancestor(base, head)) {
    throw new ConflictRequired("ticket conflicts with the verified main");
  }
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
    else if (process.argv[2] === "inspect") inspectAuthorization();
    else guard();
  } catch (error) {
    console.error(error instanceof Hold || error instanceof BaseAdvanced || error instanceof ConflictRequired ? error.message : "could not verify ticket publication");
    process.exitCode = error instanceof BaseAdvanced ? 80 : error instanceof ConflictRequired ? 81 : 78;
  }
}
