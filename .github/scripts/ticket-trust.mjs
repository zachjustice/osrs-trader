// The operator's driver sets this option. Worker environments and repository
// files never supply identities. Logins are display text and can change.
import { createHash } from "node:crypto";
import { readFileSync, writeFileSync } from "node:fs";
import { e2eJobs, plainJobs, raceJobs, scriptJobs, webJobs } from "./pr-ci-jobs.mjs";

const USER = "... on User { id }";
export const OWNER = `owner { ${USER} }`;
export const edits = (limit) => `
  editor { ${USER} }
  userContentEdits(first: ${limit}) {
    totalCount nodes { id editedAt deletedAt editor { ${USER} } }
  }`;
export const RENAMES = `
  timelineItems(first: 100, itemTypes: [RENAMED_TITLE_EVENT]) {
    filteredCount nodes { ... on RenamedTitleEvent { id actor { ${USER} } currentTitle previousTitle } }
  }`;

function complete(page, count) {
  return Array.isArray(page?.nodes) && page.nodes.length === page[count]
    && page.nodes.every((node) => typeof node?.id === "string" && node.id.length)
    && new Set(page.nodes.map((node) => node.id)).size === page.nodes.length;
}

export function trustedRevision(entry, owner, extraIds) {
  const trusted = (actor) => Boolean(owner && actor?.id && (actor.id === owner || extraIds.includes(actor.id)));
  if (!trusted(entry.author) || !complete(entry.userContentEdits, "totalCount")) return false;
  const edits = entry.userContentEdits.nodes;
  if (edits.some((edit) => edit.deletedAt !== null || !trusted(edit.editor)
      || !Number.isFinite(Date.parse(edit.editedAt)))) return false;
  if (edits.length === 0) {
    if (entry.lastEditedAt !== null || entry.editor !== null) return false;
  } else if (!trusted(entry.editor) || edits[0].editedAt !== entry.lastEditedAt
      || edits[0].editor.id !== entry.editor.id) return false;

  // GitHub records title changes separately from body edits.
  if ("title" in entry) {
    if (!entry.title?.trim() || !entry.body?.trim() || !complete(entry.timelineItems, "filteredCount")) return false;
    let title = entry.title;
    for (const rename of [...entry.timelineItems.nodes].reverse()) {
      if (!trusted(rename.actor) || rename.currentTitle !== title || typeof rename.previousTitle !== "string") return false;
      title = rename.previousTitle;
    }
  }
  return true;
}

// Include the selected discussion, omit mutable display names. An interrupted
// run must not silently adopt new instructions on an existing branch.
export function pinIssue(file, scope, source, comments) {
  const revision = [source, ...comments].map((entry) => ({
    id: entry.id, author: entry.author.id, title: entry.title, body: entry.body,
    edits: entry.userContentEdits.nodes, renames: entry.timelineItems?.nodes,
  }));
  const digest = createHash("sha256").update(JSON.stringify([scope, source.ownerId, revision])).digest("hex");
  try {
    writeFileSync(file, digest, { mode: 0o600, flag: "wx", flush: true });
  } catch (error) {
    if (error.code !== "EEXIST") throw error;
    if (readFileSync(file, "utf8") !== digest) return null;
  }
  return digest;
}

// gh-pr-state selected the workflow by path, PR, event and head, then checked
// the returned run ID and SHA. Project only known job names into the prompt.
export function ciFailures(state) {
  const jobs = new Set(["changes", "go", "web", "scripts", "runelite-plugin",
    "PR CI", "PR checks", ...e2eJobs, ...plainJobs, ...raceJobs, ...webJobs, ...scriptJobs]);
  const failed = state.checks.filter(({ conclusion }) =>
    ["failure", "cancelled", "timed_out", "action_required", "startup_failure"].includes(conclusion))
    .map(({ name, conclusion }) => ({ job: jobs.has(name) ? name : "other", conclusion }));
  if (!failed.length || state.ciRun.status !== "completed" || state.ciRun.draft !== false) {
    throw new Error("Missing completed CI failure");
  }
  return { runId: state.ciRun.id, head: state.headSha, failed };
}
