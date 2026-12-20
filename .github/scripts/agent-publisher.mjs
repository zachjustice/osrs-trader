// This process stays in the operator's checkout. An isolated worker can return
// text and a patch. It never writes to the host worktree, refs or approvals.
import { execFileSync, spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, lstatSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { description, routinePaths, ticketPaths } from "./ticket-publication.mjs";

const revision = process.env.TICKET_REVISION;
const scripts = fileURLToPath(new URL(".", import.meta.url));
const scratch = resolve(scripts, "../../.scratch");
const read = path => readFileSync(path, "utf8");
const write = (file, value) => writeFileSync(file, value, { mode: 0o600 });
const hash = value => createHash("sha256").update(JSON.stringify(value)).digest("hex");
const git = (args, options = {}) => execFileSync("git", ["-c", "core.hooksPath=/dev/null", ...args],
  { encoding: "utf8", stdio: ["pipe", "pipe", "pipe"], maxBuffer: 67108864, ...options }).trim();

// Only the operator can stage data, only for research, and each file becomes
// part of the task identity. The worker verifies the copy again before use.
function researchInputs(path) {
  if (!existsSync(path)) return [];
  if (!lstatSync(path).isDirectory()) throw new Error("Invalid research directory.");
  return readdirSync(path).sort().map(name => {
    const file = join(path, name);
    if (!/^[a-zA-Z0-9][a-zA-Z0-9_.-]*$/.test(name) || !lstatSync(file).isFile()) {
      throw new Error("Invalid research input.");
    }
    return { name, sha256: createHash("sha256").update(readFileSync(file)).digest("hex") };
  });
}

function checkBranch(ticket) {
  if (git(["branch", "--show-current"]) !== `ticket/${ticket}` || git(["status", "--porcelain"])) {
    throw new Error("Expected a clean ticket branch.");
  }
  return git(["rev-parse", "HEAD"]);
}

function gate(directory, task, result) {
  const digest = hash({ task, result });
  const file = join(directory, `${task.phase}-${hash(task)}.json`);
  write(file, JSON.stringify({ digest, task, result }, null, 2) + "\n");
  const approvals = join(scratch, "approved-agent-outputs");
  if (!existsSync(approvals) || !read(approvals).split(/\r?\n/).includes(digest)) {
    console.error(`Publication paused. Inspect ${file} and add its approved digest to ${approvals}.`);
    process.exitCode = 77;
    return false;
  }
  return true;
}

// Build the candidate tree without checking out untrusted paths. Git validates
// traversal and index preimages. Reject links, submodules and driver paths.
function importChange(task, patch) {
  if (checkBranch(task.ticket) !== task.head) throw new Error("Task head changed.");
  if (!patch && task.phase !== "conflict") return task.head;
  if (["review", "research"].includes(task.phase)) throw new Error("Read-only phase returned a patch.");
  const temp = mkdtempSync(join(tmpdir(), "agent-index-"));
  const env = { ...process.env, GIT_INDEX_FILE: join(temp, "index") };
  try {
    git(["read-tree", task.head], { env });
    if (patch) git(["apply", "--cached", "--whitespace=nowarn", "-"], { env, input: patch });
    const tree = git(["write-tree"], { env });
    for (const entry of git(["ls-tree", "-rz", tree]).split("\0").filter(Boolean)) {
      const path = entry.slice(entry.indexOf("\t") + 1);
      if (!/^100(644|755) blob /.test(entry) || /(^|\/)\.(git|scratch)(\/|$)/i.test(path)) {
        throw new Error("Disallowed tree entry.");
      }
    }
    if (task.revision) {
      if (task.phase === "conflict") {
        routinePaths(task.base, tree);
      } else {
        routinePaths(task.head, tree);
        ticketPaths(task.base, task.head, tree);
      }
    }
    const parents = ["-p", task.head];
    if (task.phase === "conflict") parents.push("-p", task.base);
    const commit = git(["commit-tree", tree, ...parents, "-m", `Apply reviewed ${task.phase} changes for #${task.ticket}`]);
    if (checkBranch(task.ticket) !== task.head) throw new Error("Ticket changed during import.");
    git(["merge", "--ff-only", "--no-overwrite-ignore", commit]);
    return commit;
  } finally {
    rmSync(temp, { recursive: true, force: true });
  }
}

function publish() {
  const [, , phase, repository, ticket, pr, baseBranch, ...runner] = process.argv;
  if (!/^[1-9][0-9]*$/.test(ticket) || !/^(|[1-9][0-9]*)$/.test(pr)
      || !/^[\w.-]+\/[\w.-]+$/.test(repository)) throw new Error("Invalid task.");
  const directory = join(scratch, "agent-output-previews", `ticket-${ticket}`);
  mkdirSync(directory, { recursive: true, mode: 0o700 });
  const task = { repository, ticket, pr, phase, head: checkBranch(ticket),
    baseBranch, base: git(["rev-parse", `refs/remotes/origin/${baseBranch}`]) };

  if (revision) {
    if (phase === "research" || process.env.AGENT_EXCHANGE === "1" ||
        baseBranch !== "main" || !/^[0-9a-f]{64}$/.test(revision)) throw new Error("Invalid unattended task");
    task.revision = revision;
    const record = JSON.parse(read(join(process.env.RUNNER_TEMP, "publication.json")));
    if (record.head !== task.head || record.revision !== revision) throw new Error("Task authorization changed.");
    task.base = record.base;
  }

  // Also gate a resumed push and the final rendered PR text. A pre-existing
  // local commit or report does not prove prior publication approval.
  if (phase === "push" || phase === "open-pr") {
    const result = phase === "open-pr" ? { title: runner[0], body: read(runner[1]) } : {};
    if (revision && phase === "open-pr") {
      const expected = description(ticket);
      if (result.title !== expected.title || result.body !== expected.body) throw new Error("Unexpected PR content");
    }
    if (revision || gate(directory, task, result)) console.log(task.head);
    return;
  }
  const [mode, model, effort, prompt, output, engine] = runner;
  if (!["implement", "research", "review", "fix", "ci-fix", "conflict"].includes(phase)
      || !/^sha256:[0-9a-f]{64}$/.test(process.env.AGENT_IMAGE)) {
    throw new Error("Expected an agent phase and a pinned local AGENT_IMAGE.");
  }
  Object.assign(task, { mode, model, effort, engine, promptHash: hash(read(prompt)),
    image: process.env.AGENT_IMAGE, exchange: process.env.AGENT_EXCHANGE === "1",
    safe: process.env.RUN_AGENT_SAFE === "1" });
  const data = join(scratch, "agent-data", `ticket-${ticket}`);
  if (phase === "research") task.data = researchInputs(data);
  const temp = process.env.RUNNER_TEMP;
  const pending = join(directory, `${phase}-${hash(task)}.json`);
  let result;
  if (!revision && existsSync(pending)) {
    const prior = JSON.parse(read(pending));
    if (hash(prior.task) !== hash(task)) throw new Error("Wrong task.");
    result = prior.result;
  } else {
    write(join(temp, "agent-task.json"), JSON.stringify(task));
    const draft = join(temp, "worker-response");
    const attempt = spawnSync(join(scripts, "run-agent.sh"), [mode, model, effort, prompt, draft, engine], {
      stdio: ["ignore", "inherit", "inherit"],
      env: { ...process.env, AGENT_DATA_DIR: data, AGENT_EXCHANGE_DIR: join(directory, "exchange") },
    });
    if (attempt.status !== 0) {
      process.exitCode = attempt.status ?? 77;
      return;
    }
    result = { ...JSON.parse(read(join(temp, "agent-changes.json"))),
      output: read(draft), provider: read(join(temp, "agent-provider.txt")) };
  }
  if (!revision && !gate(directory, task, result)) return;
  if (checkBranch(ticket) !== task.head || (!revision && git(["rev-parse", `origin/${baseBranch}`]) !== task.base)) {
    throw new Error("Task changed while the worker ran.");
  }
  write(output, result.output);
  write(join(temp, "agent-provider.txt"), result.provider);
  if (!revision && phase === "implement") write(join(temp, "pr-body.md"), result.report);
  if (phase === "research") write(join(temp, "research-comment.md"), result.report);
  const approvedHead = importChange(task, result.patch);
  if (checkBranch(ticket) !== approvedHead) throw new Error("Imported head changed.");
  write(join(temp, "approved-head"), approvedHead);
  // Timing review can pause for approval after the research task has completed.
  if (!revision) rmSync(pending);
}

try {
  publish();
} catch {
  if (revision) {
    console.error("Sensitive, ambiguous or unverifiable worker change. Inspect the private ticket log.");
    process.exitCode = 78;
  } else {
    console.error("Could not verify or import agent output. Check the pinned image, task, approval and clean branch.");
    process.exitCode = 77;
  }
}
