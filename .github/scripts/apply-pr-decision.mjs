// Apply bookkeeping separately from merging. A merge always derives a new
// decision from authenticated state and fresh GitHub observations.
import { requireChecks, requireDescription, routinePaths } from "./ticket-publication.mjs";
import { gatherState } from "./gh-pr-state.mjs";
import { derivePhase, PHASES } from "./derive-phase.mjs";
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

function gh(args) {
  execFileSync("gh", args, { stdio: "inherit" });
}

// `gh pr edit --add-label`/`--remove-label` first fetches the PR through a
// GraphQL query wide enough to diff every editable field (assignees,
// projects, milestone, and team reviewRequests), and resolving a team
// reviewer's login/name/slug needs `read:org`/`read:discussion` even when
// this PR has no team reviewers. A fine-grained PAT cannot be granted those
// org-level scopes, so `gh pr edit` 400s there even though the actual mutation
// is just "add a label". The REST issues/labels endpoints only touch the label
// list itself and avoid the wider query.
function ghAddLabels(prNumber, labels, repository) {
  gh([
    "api",
    `repos/${repository}/issues/${prNumber}/labels`,
    ...labels.flatMap((label) => ["-f", `labels[]=${label}`]),
  ]);
}

// REST only removes one label per call; decideReview's labelDelta only ever
// puts a label here when it already read that label as present on the PR,
// so there's no not-currently-applied case to tolerate.
function ghRemoveLabel(prNumber, label, repository) {
  gh(["api", "-X", "DELETE", `repos/${repository}/issues/${prNumber}/labels/${encodeURIComponent(label)}`]);
}

export function applyLabelsAndDraft(prNumber, decision, repository) {
  for (const label of decision.removeLabels) {
    ghRemoveLabel(prNumber, label, repository);
  }
  if (decision.addLabels.length) {
    ghAddLabels(prNumber, decision.addLabels, repository);
  }

  // Only ever back to draft: finish-fix.mjs runs this right after a fix push,
  // before any re-review, and marking ready would start CI on that head.
  if (decision.setDraft === true) {
    gh(["pr", "ready", String(prNumber), "--repo", repository, "--undo"]);
  }
}

export function mergeReviewed({ repository, pr, branch, base, headSha, immediate = false }, gather = gatherState, run = gh) {
  const [owner, repo] = repository.split("/");
  const state = gather(pr, { owner, repo });
  const phase = derivePhase({
    hasBranch: true, hasWorktree: true, hasCommits: true, headSha,
    pr: { state: "OPEN", headRefOid: state.headSha, number: pr }, state,
  });
  if (!/^[0-9a-f]{40}$/.test(headSha) || phase.phase !== PHASES.MERGE ||
      state.identity.repository !== repository || state.identity.branch !== branch ||
      state.identity.base !== base || state.mergeable !== "MERGEABLE") {
    throw new Error("Current review and checks do not authorize this merge");
  }
  if (process.env.TICKET_REVISION) {
    const record = JSON.parse(readFileSync(resolve(process.env.RUNNER_TEMP, "publication.json")));
    if (record.revision !== process.env.TICKET_REVISION || record.head !== headSha ||
        record.published !== headSha || record.id !== state.identity.id || record.pr !== String(pr) ||
        state.review?.revision !== record.revision || state.review?.base !== record.base) {
      throw new Error("Review authorization changed");
    }
    requireDescription(record.ticket, state);
    requireChecks(routinePaths(record.base, headSha), state.checks);
  }
  if (immediate) {
    // A trial's timing verdict applies to this commit and authorizes only an immediate merge.
    run(["api", "--method", "PUT", `repos/${repository}/pulls/${pr}/merge`,
      "-f", `sha=${headSha}`, "-f", "merge_method=squash"]);
    return;
  }
  run(["pr", "merge", String(pr), "--repo", repository, "--squash", "--delete-branch",
    "--match-head-commit", headSha]);
}

function main() {
  const [, , prNumber, mode, repository, branch, base, headSha] = process.argv;
  if (!prNumber || !repository) throw new Error("Expected PR and repository");
  if (mode === "labels-only") {
    applyLabelsAndDraft(prNumber, JSON.parse(readFileSync(0, "utf8")), repository);
  } else if (mode === "merge" || mode === "merge-trial") {
    mergeReviewed({ pr: Number(prNumber), repository, branch, base, headSha, immediate: mode === "merge-trial" });
  } else throw new Error("Expected labels-only, merge or merge-trial");
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
