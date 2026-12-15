// The driver renders prompts from the same snapshot it checks. Optimizer
// batches and manual previews keep their separate digest approval path.
import { OWNER, edits, RENAMES, trustedRevision, pinIssue, ciFailures } from "./ticket-trust.mjs";
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const pin = process.env.TICKET_INPUT_PIN;
const AUTHOR = "author { login ... on Node { id } }";
const BODY = `body lastEditedAt ${AUTHOR}`;
// Bound nested review-thread queries below GitHub's node limit. Incomplete
// histories are ineligible even if the latest edit is by the owner.
const COMMENT = `id ${BODY} ${pin ? edits(20) : ""}`;
const HEADER = `id number title ${BODY} ${pin ? edits(100) + RENAMES : ""}`;
const ID = /^[A-Za-z0-9_:+/=-]+$/;
const SHA = /^[0-9a-f]{40}$/;
const DATE = /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ$/;

class MissingEvidence extends Error {}

function graphql(repository, query, fields) {
  const [owner, name] = repository.split("/");
  const args = ["api", "graphql", "--hostname", "github.com",
    "-f", `owner=${owner}`, "-f", `name=${name}`, "-f", `query=${query}`];
  for (const [key, value] of Object.entries(fields)) {
    if (value != null) args.push(key === "number" ? "-F" : "-f", `${key}=${value}`);
  }
  const raw = execFileSync("gh", args, { encoding: "utf8", stdio: ["ignore", "pipe", "pipe"],
    maxBuffer: 16 * 1024 * 1024 });
  const result = JSON.parse(raw);
  if (result.errors?.length || !result.data) throw new Error("GitHub returned incomplete input data");
  return result.data;
}

function nodes(page, fetchNext) {
  const entries = [];
  const seen = new Set();
  while (true) {
    if (!Array.isArray(page?.nodes) || typeof page.pageInfo?.hasNextPage !== "boolean") {
      throw new MissingEvidence("Incomplete GitHub discussion");
    }
    entries.push(...page.nodes);
    if (page.pageInfo.hasNextPage === false) return entries;
    if (!page.pageInfo.endCursor || seen.has(page.pageInfo.endCursor)) {
      throw new MissingEvidence("Missing or repeated discussion cursor");
    }
    seen.add(page.pageInfo.endCursor);
    page = fetchNext(page.pageInfo.endCursor);
  }
}

function fetchDiscussion(repository, type, number, discussion = true) {
  const connection = (field, fields, after = "") =>
    `${field}(first: 100${after}) { pageInfo { hasNextPage endCursor } nodes { ${fields} } }`;
  const comments = connection("comments", COMMENT);
  const reviews = connection("reviews", COMMENT);
  const threads = connection("reviewThreads", `id ${comments}`);
  const extra = type === "pullRequest"
    ? `headRefName headRefOid ${discussion ? `${reviews} ${threads}` : ""}` : "";
  const data = graphql(repository, `
    query AgentInputSnapshot($owner: String!, $name: String!, $number: Int!) {
      repository(owner: $owner, name: $name) {
        id ${pin ? OWNER : ""}
        ${type}(number: $number) { ${HEADER} ${discussion ? comments : ""} ${extra} }
      }
    }`, { number }).repository;
  const source = data?.[type];
  const repositoryId = data?.id;
  if (!isID(repositoryId) || !isID(source?.id) || source.number !== Number(number)) {
    throw new MissingEvidence("GitHub input source has missing or inconsistent identity");
  }

  function next(id, onType, field, fields, cursor) {
    const data = graphql(repository, `
      query AgentInputPage($owner: String!, $name: String!, $id: ID!, $cursor: String!) {
        repository(owner: $owner, name: $name) { id }
        node(id: $id) { id ... on ${onType} { ${connection(field, fields, ", after: $cursor")} } }
      }`, { id, cursor });
    if (data.repository?.id !== repositoryId || data.node?.id !== id) throw new MissingEvidence("GitHub discussion page has inconsistent identity");
    return data.node[field];
  }

  const pr = type === "pullRequest";
  const onType = pr ? "PullRequest" : "Issue";
  return {
    ...source,
    repositoryId, ownerId: data.owner?.id,
    comments: discussion ? nodes(source.comments, (cursor) => next(source.id, onType, "comments", COMMENT, cursor)) : [],
    reviews: pr && discussion ? nodes(source.reviews, (cursor) => next(source.id, onType, "reviews", COMMENT, cursor)) : [],
    threads: pr && discussion ? nodes(source.reviewThreads, (cursor) =>
      next(source.id, onType, "reviewThreads", `id ${comments}`, cursor)).filter((thread) => isID(thread?.id))
      .map((thread) => ({
        id: thread.id,
        comments: nodes(thread.comments, (cursor) =>
          next(thread.id, "PullRequestReviewThread", "comments", COMMENT, cursor)),
      })) : [],
  };
}

function isID(value) {
  return typeof value === "string" && ID.test(value);
}

function approvedDigests(file) {
  try {
    return new Set(readFileSync(file, "utf8").split(/\r?\n/).map((line) => line.trim()));
  } catch (error) {
    if (error.code === "ENOENT") return new Set();
    throw error;
  }
}

function collectInputs(scope, source, approvals, log, state) {
  const candidates = [];
  function register(kind, fields, eligible) {
    const content = { version: 1, ...scope, kind, ...fields };
    const digest = createHash("sha256").update(JSON.stringify(content)).digest("hex");
    const approved = pin ? eligible : approvals.has(digest);
    candidates.push({ digest, approved, ...content });
    return approved;
  }

  function approved(kind, entry, fields, threadId = null) {
    if (!isID(entry?.id) || !isID(entry.author?.id)
        || typeof entry.author.login !== "string" || !entry.author.login
        || (entry.lastEditedAt !== null && !(typeof entry.lastEditedAt === "string" && DATE.test(entry.lastEditedAt)))
        || Object.values(fields).some((value) => typeof value !== "string")) return false;
    // A private authenticated receipt also proves the exact text of a
    // driver-generated finding, even when the publisher is a service account.
    const receipt = threadId
      ? state?.threads.find((thread) => thread.id === threadId && kind === "Review finding")
      : kind === "PR comment" && (state?.review?.id === entry.id ? state.review
        : state?.threads.find((thread) => thread.id === `comment:${entry.id}`));
    const eligible = pin && (receipt?.body === entry.body ||
      trustedRevision(entry, source.ownerId, (process.env.TICKET_TRUSTED_USER_IDS ?? "").split(",")));
    return register(kind, { threadId, id: entry.id, authorId: entry.author.id,
      author: entry.author.login, lastEditedAt: entry.lastEditedAt, ...fields }, eligible);
  }

  const header = approved(scope.pr ? "PR description" : "Issue specification",
    source, { title: source.title, body: source.body });
  const comments = source.comments.filter((comment) => approved(
    scope.pr ? "PR comment" : "Issue comment", comment, { body: comment?.body }));
  const reviews = source.reviews.filter((review) => approved("PR review", review, { body: review?.body }));
  const threads = source.threads.map((thread) => ({
    id: thread.id,
    comments: thread.comments.map((comment, index) => approved(index ? "Review reply" : "Review finding",
      comment, { body: comment?.body }, thread.id) ? comment : null),
  }));
  const logApproved = !log?.body || register("CI log", {
    runId: log.runId, head: source.headRefOid, body: log.body,
  });
  return { header, comments, reviews, threads, candidates, logApproved };
}

function discussionText(heading, label, entries) {
  const text = entries.map((entry) => `### ${label} by @${entry.author.login}\n\n${entry.body}`);
  return text.length ? `## ${heading}\n\n${text.join("\n\n")}` : "";
}

function issueInput(source, inputs) {
  if (!inputs.header) return null;
  return {
    title: source.title,
    body: source.body,
    context: [
      `## Issue #${source.number}\n\n${source.title}\n\n${source.body}`,
      discussionText("Issue discussion", "Comment", inputs.comments),
    ].filter(Boolean).join("\n\n"),
  };
}

function reviewThreadsText(threads) {
  const sections = threads.flatMap((thread) => {
    const comments = thread.comments.flatMap((entry, index) => entry
      ? [`**${index ? "Reply" : "Comment"} by @${entry.author.login}**\n\n${entry.body}`] : []);
    return comments.length ? [`### Review thread ${thread.id}\n\n${comments.join("\n\n")}`] : [];
  });
  return sections.length ? `## PR review threads\n\n${sections.join("\n\n")}` : "";
}

function prInput(source, inputs, state, round) {
  const bodies = new Map(inputs.threads.map((thread) => [thread.id, thread.comments.map((entry) => entry?.body)]));
  for (const comment of inputs.comments) bodies.set(`comment:${comment.id}`, [comment.body]);
  const approvedFinding = (id, body) => typeof body === "string" && bodies.get(id)?.[0] === body;
  // A partially approved batch could leave the driver resolving findings the
  // agent never saw. Keep the whole round pending until each finding is approved.
  if (round?.fixes.some((fix) => !approvedFinding(fix.threadId, fix.body))) return null;

  const findings = state.threads.filter((thread) => thread.marker);
  if (round && pin) {
    for (const fix of round.fixes) {
      const thread = findings.find(thread => thread.id === fix.threadId);
      if (thread?.detail) fix.body = thread.detail;
    }
  }
  const previousSha = state.review?.sha;
  const canReviewDelta = (!process.env.TICKET_REVISION || state.review?.revision === process.env.TICKET_REVISION)
    && SHA.test(previousSha) && previousSha !== state.headSha
    && inputs.comments.some((comment) => comment.id === state.review.id && comment.body === state.review.body)
    && findings.every((thread) => approvedFinding(thread.id, thread.body));
  const history = canReviewDelta
    ? { previousSha, threads: findings.map((thread) => ({
      isResolved: thread.isResolved, marker: thread.marker, body: thread.detail ?? thread.body,
      comments: bodies.get(thread.id).map((body) => ({ body: body ?? "" })),
    })) }
    : null;

  return {
    history,
    ...(round ? { round } : {}),
    context: [
      inputs.header ? `## PR description\n\n${source.title}\n\n${source.body}` : "",
      discussionText("PR discussion", "Comment", inputs.comments),
      discussionText("PR reviews", "Review", inputs.reviews),
      reviewThreadsText(inputs.threads),
    ].filter(Boolean).join("\n\n"),
  };
}

// Optimizer previews reuse the same source identity and digest as ticket prompts.
export function agentInputCandidates(repository, issue, pr, { discussion = false } = {}) {
  const source = fetchDiscussion(repository, pr ? "pullRequest" : "issue", pr ?? issue, discussion);
  if (pr && source.headRefName !== `ticket/${issue}`) {
    throw new Error("GitHub PR input does not match the trial branch");
  }
  const inputs = collectInputs(inputScope(repository, issue, pr, source), source, new Set());
  return inputs.candidates.map(({ approved, ...candidate }) => candidate);
}

function inputScope(repository, issue, pr, source) {
  return { repository, repositoryId: source.repositoryId, issue: Number(issue),
    ...(pr ? { pr: Number(pr), prId: source.id } : {}) };
}

function main() {
  const [, , mode, repository, issue, approvalFile, previewFile, ...args] = process.argv;
  const [pr, head, stateFile, extraFile] = args;
  const expected = { preview: pr ? 1 : 0, issue: 0, pr: 3, fix: 4, ci: 4 };
  if (args.length !== expected[mode] || args.some((value) => !value) || !/^[\w.-]+\/[\w.-]+$/.test(repository)
      || !/^[1-9][0-9]*$/.test(issue) || !approvalFile || !previewFile
      || (pr && !/^[1-9][0-9]*$/.test(pr))
      || (!["preview", "issue"].includes(mode) && (!pr || !SHA.test(head) || !stateFile))) {
    throw new Error("Invalid agent input arguments");
  }
  const source = fetchDiscussion(repository, pr ? "pullRequest" : "issue", pr ?? issue);
  if (pr && (source.headRefName !== `ticket/${issue}` || (head && source.headRefOid !== head))) {
    throw new Error("GitHub PR input does not match the current ticket branch and head");
  }
  const scope = inputScope(repository, issue, pr, source);
  const state = stateFile ? JSON.parse(readFileSync(stateFile, "utf8")) : null;
  if (state && (state.headSha !== head || state.identity.id !== source.id ||
      state.identity.repository !== repository || state.identity.pr !== Number(pr))) {
    throw new Error("PR state changed since phase selection");
  }
  const runId = String(state?.ciRun?.id ?? "");
  if (mode === "ci" && !/^[1-9][0-9]*$/.test(runId)) throw new Error("Missing CI run identity");
  const log = mode === "ci" && !pin
    ? { runId, body: readFileSync(extraFile, "utf8") } : null;
  const trialDigest = mode === "issue" ? process.env.CI_TRIAL_ISSUE_DIGEST : "";
  const approvals = pin ? new Set() : approvedDigests(approvalFile);
  if (trialDigest) approvals.add(trialDigest);
  const inputs = collectInputs(scope, source, approvals, log, state);
  if (trialDigest && inputs.candidates[0]?.digest !== trialDigest) inputs.header = false;
  writeFileSync(previewFile, `${JSON.stringify(inputs.candidates, null, 2)}\n`, { mode: 0o600 });
  if (mode === "preview") return;
  const value = mode === "issue" ? issueInput(source, inputs)
    : prInput(source, inputs, state, mode === "fix" ? JSON.parse(readFileSync(extraFile, "utf8")) : null);
  if (pin && mode === "issue" && value) value.digest = pinIssue(pin, scope, source, inputs.comments);
  if (pin && (!value || (mode === "issue" && !value.digest))) {
    console.error(`Untrusted, incomplete or changed ticket inputs for #${issue}. Inspect ${previewFile}.`);
    process.exitCode = 78;
    return;
  }
  if (value === null || !inputs.logApproved) {
    console.error(`Approval required for ${repository} #${issue}. Inspect ${previewFile} and add approved digests to ${approvalFile}.`);
    process.exitCode = 77;
    return;
  }
  if (mode === "ci" && pin) value.ciFailure = ciFailures(state);
  else if (mode === "ci") value.ciLog = log?.body ?? "";
  process.stdout.write(`${JSON.stringify(value)}\n`);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  try {
    main();
  } catch (error) {
    // Do not echo API output, which can contain unapproved discussion.
    console.error("Could not verify agent inputs from GitHub or the local approval files.");
    process.exitCode = pin && error instanceof MissingEvidence ? 78 : 1;
  }
}
