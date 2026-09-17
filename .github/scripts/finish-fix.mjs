// Finishes one pr-fixer.yml run: replies to the finding, resolves its
// thread, bumps the attempt counter, then either re-dispatches the fixer
// (more agent-fixable findings remain) or updates labels/draft and stops.
// The fixer never merges and never touches ready-for-human on its own
// initiative (story 21) - decideReview computes the label/draft outcome the
// same way it would for pr-reviewer, and a failed fix only ever adds
// ready-for-human on top of that, never removes it.
import { execFileSync } from "node:child_process";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

import { applyLabelsAndDraft } from "./apply-pr-decision.mjs";
import { gatherState } from "./gh-pr-state.mjs";
import { LABEL_READY_FOR_HUMAN, decideReview, selectNextFix } from "./pr-automation.mjs";

function gh(args) {
  execFileSync("gh", args, { stdio: "inherit" });
}

function resolveThread(threadId) {
  execFileSync(
    "gh",
    [
      "api",
      "graphql",
      "-f",
      "query=mutation($id: ID!) { resolveReviewThread(input: { threadId: $id }) { thread { id } } }",
      "-f",
      `id=${threadId}`,
    ],
    { stdio: "inherit" },
  );
}

function main() {
  const [, , prNumber, ownerRepo, threadId, model, effort, outcome, ...noteParts] = process.argv;
  if (!prNumber || !ownerRepo || !threadId || !model || !effort || !outcome) {
    throw new Error(
      "usage: node finish-fix.mjs <pr-number> <owner>/<repo> <thread-id> <model> <effort> <fixed|failed> [note...]",
    );
  }
  const note = noteParts.join(" ");
  const [owner, repo] = ownerRepo.split("/");

  const replyBody =
    outcome === "fixed"
      ? `Fixed using \`${model}\` at \`${effort}\` effort.${note ? ` ${note}` : ""}`
      : `Attempted using \`${model}\` at \`${effort}\` effort, but the fix did not land: ${note}. Routed to a human.`;
  gh(["pr", "comment", String(prNumber), "--body", replyBody]);
  resolveThread(threadId);

  const priorAttempts = gatherState(prNumber, { owner, repo }).attempts;
  const attempts = priorAttempts + 1;
  gh(["pr", "comment", String(prNumber), "--body", `<!-- pr-automation: fixer-attempts:${attempts} -->`]);

  const state = gatherState(prNumber, { owner, repo });
  state.attempts = attempts;

  const decision = decideReview(state);
  if (outcome === "failed") {
    if (!decision.addLabels.includes(LABEL_READY_FOR_HUMAN)) {
      decision.addLabels.push(LABEL_READY_FOR_HUMAN);
    }
    if (decision.action === "merge") {
      decision.action = "label";
      decision.setDraft = state.isDraft ? null : true;
    }
  }
  applyLabelsAndDraft(prNumber, decision);

  if (outcome === "fixed" && selectNextFix(state)) {
    gh(["workflow", "run", "pr-fixer.yml", "-f", `pr=${prNumber}`]);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
