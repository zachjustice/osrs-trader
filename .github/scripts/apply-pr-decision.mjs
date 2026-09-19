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
// this PR has no team reviewers. PR_AUTOMATION_TOKEN is a fine-grained PAT
// (see docs/agents/pr-workflow.md), which cannot be granted those org-level
// scopes, so `gh pr edit` 400s here even though the actual mutation is just
// "add a label". The REST issues/labels endpoints only touch the label list
// itself and avoid the wider query.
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
// Shared by pr-reviewer.yml (via applyDecision below) and pr-fixer.yml
// directly, since the fixer must never merge and posts its own per-finding
// replies rather than the reviewer's one-per-pass summary comment.
export function applyLabelsAndDraft(prNumber, decision) {
  for (const label of decision.removeLabels) {
    ghRemoveLabel(prNumber, label);
  }
  if (decision.addLabels.length) {
    ghAddLabels(prNumber, decision.addLabels);
  }

  if (decision.setDraft === true) {
    gh(["pr", "ready", String(prNumber), "--undo"]);
  } else if (decision.setDraft === false) {
    gh(["pr", "ready", String(prNumber)]);
  }
}

// Full decideReview execution for pr-reviewer.yml: labels/draft, then the
// merge-or-comment branch, then the single upserted summary comment.
export function applyDecision(prNumber, decision, { mergeEnabled }) {
  applyLabelsAndDraft(prNumber, decision);

  if (decision.action === "merge") {
    if (mergeEnabled) {
      gh(["pr", "merge", String(prNumber), "--squash", "--delete-branch"]);
    } else {
      gh([
        "pr",
        "comment",
        String(prNumber),
        "--body",
        "Would merge here (merge authority disabled during rollout - see docs/agents/pr-workflow.md).",
      ]);
    }
  }

  upsertSummaryComment(prNumber, decision.summary);
}

function main() {
  const [, , prNumber, mode] = process.argv;
  if (!prNumber) {
    throw new Error("usage: node apply-pr-decision.mjs <pr-number> [labels-only] < decision.json");
  }
  const decision = JSON.parse(readFileSync(0, "utf8"));

  // pr-fixer.yml's sync-labels job (no fixable finding selected, or a
  // resolved-thread finish-up) uses labels-only: it must never merge or post
  // the reviewer's summary comment.
  if (mode === "labels-only") {
    applyLabelsAndDraft(prNumber, decision);
    return;
  }

  const mergeEnabled = process.env.PR_AUTOMATION_MERGE_ENABLED === "true";
  applyDecision(prNumber, decision, { mergeEnabled });
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
