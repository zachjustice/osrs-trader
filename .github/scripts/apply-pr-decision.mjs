// Executes a decision object returned by pr-automation.mjs's decideReview.
// This script is the "thin wrapper" below the decision boundary: it contains
// no branching on labels, draft status, CI, forks, or the attempt cap -
// every one of those calls was already made inside decideReview. It only
// translates { action, addLabels, removeLabels, setDraft, summary } into gh
// calls.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const SUMMARY_MARKER = "<!-- pr-automation: summary -->";

function gh(args) {
  execFileSync("gh", args, { stdio: "inherit" });
}

function ghJson(args) {
  return JSON.parse(execFileSync("gh", args, { encoding: "utf8", maxBuffer: 16 * 1024 * 1024 }));
}

function ghGraphql(args) {
  return ghJson(["api", "graphql", ...args]);
}

// `gh pr edit --add-label`/`--remove-label` first fetches the PR through a
// GraphQL query wide enough to diff every editable field (assignees,
// projects, milestone, and team reviewRequests), and resolving a team
// reviewer's login/name/slug needs `read:org`/`read:discussion` even when
// this PR has no team reviewers. A fine-grained PAT cannot be granted those
// org-level scopes, so `gh pr edit` 400s there even though the actual mutation
// is just "add a label". The REST issues/labels endpoints only touch the label
// list itself and avoid the wider query.
function ghAddLabels(prNumber, labels) {
  gh([
    "api",
    `repos/{owner}/{repo}/issues/${prNumber}/labels`,
    ...labels.flatMap((label) => ["-f", `labels[]=${label}`]),
  ]);
}

// REST only removes one label per call; decideReview's labelDelta only ever
// puts a label here when it already read that label as present on the PR,
// so there's no not-currently-applied case to tolerate.
function ghRemoveLabel(prNumber, label) {
  gh(["api", "-X", "DELETE", `repos/{owner}/{repo}/issues/${prNumber}/labels/${encodeURIComponent(label)}`]);
}

function upsertSummaryComment(prNumber, summary) {
  const body = `${summary}\n\n${SUMMARY_MARKER}`;
  const pr = ghJson(["pr", "view", String(prNumber), "--json", "comments"]);
  const existing = pr.comments.find((comment) => comment.body.includes(SUMMARY_MARKER));

  if (existing) {
    ghGraphql([
      "-f",
      "query=mutation($id: ID!, $body: String!) { updateIssueComment(input: { id: $id, body: $body }) { clientMutationId } }",
      "-f",
      `id=${existing.id}`,
      "-f",
      `body=${body}`,
    ]);
  } else {
    gh(["pr", "comment", String(prNumber), "--body", body]);
  }
}

// Label and draft-status mutations only - no merge, no summary comment.
// Shared by applyDecision below and by finish-fix.mjs, which must never merge
// and posts its own per-finding replies rather than the one-per-pass summary
// comment.
export function applyLabelsAndDraft(prNumber, decision) {
  for (const label of decision.removeLabels) {
    ghRemoveLabel(prNumber, label);
  }
  if (decision.addLabels.length) {
    ghAddLabels(prNumber, decision.addLabels);
  }

  // Only ever back to draft: finish-fix.mjs runs this right after a fix push,
  // before any re-review, and marking ready would start CI on that head.
  if (decision.setDraft === true) {
    gh(["pr", "ready", String(prNumber), "--undo"]);
  }
}

// Full decideReview execution: labels/draft, then the merge-or-comment branch,
// then the single upserted summary comment.
export function applyDecision(prNumber, decision, { mergeEnabled, head }) {
  applyLabelsAndDraft(prNumber, decision);

  if (decision.action === "merge") {
    if (mergeEnabled && head) {
      // The REST merge is immediate and rejects a changed head or an unmet
      // requirement. It cannot enable auto-merge or enqueue a later revision.
      gh(["api", "--method", "PUT", `repos/{owner}/{repo}/pulls/${prNumber}/merge`,
        "-f", `sha=${head}`, "-f", "merge_method=squash"]);
    } else if (mergeEnabled) {
      gh(["pr", "merge", String(prNumber), "--squash", "--delete-branch"]);
    } else {
      gh([
        "pr",
        "comment",
        String(prNumber),
        "--body",
        "Would merge here (merge authority disabled during rollout).",
      ]);
    }
  }

  upsertSummaryComment(prNumber, decision.summary);
}

function main() {
  const [, , prNumber, mode, head] = process.argv;
  if (!prNumber) {
    throw new Error("usage: node apply-pr-decision.mjs <pr-number> [labels-only | merge-trial <head>] < decision.json");
  }
  const decision = JSON.parse(readFileSync(0, "utf8"));

  // labels-only (the review phase's bookkeeping) must never merge or post the
  // summary comment.
  if (mode === "labels-only") {
    applyLabelsAndDraft(prNumber, decision);
    return;
  }

  if (mode === "merge-trial" && !/^[a-f0-9]{40}$/.test(head ?? "")) {
    throw new Error("Trial merge requires the reviewed head SHA.");
  }
  const mergeEnabled = process.env.PR_AUTOMATION_MERGE_ENABLED === "true";
  applyDecision(prNumber, decision, { mergeEnabled, head: mode === "merge-trial" ? head : undefined });
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
