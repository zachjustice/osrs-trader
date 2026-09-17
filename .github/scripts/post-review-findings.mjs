// Posts each finding from a schema-validated review-findings.schema.json
// payload as its own PR comment, ending in exactly one invisible
// pr-automation marker (docs/agents/pr-workflow.md). The marker is rendered
// here from the schema-validated fixModel/fixEffort fields rather than
// trusted verbatim from Codex output, so a malformed marker never reaches a
// posted comment. pr-automation.mjs still re-validates model/effort at fix
// time, since a comment is editable after the fact by anyone with write
// access.
import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

function gh(args) {
  execFileSync("gh", args, { stdio: "inherit" });
}

function renderMarker(finding) {
  if (finding.disposition === "agent-fixable") {
    return `<!-- pr-automation: agent-fixable model=${finding.fixModel} effort=${finding.fixEffort} -->`;
  }
  return "<!-- pr-automation: needs-human -->";
}

function postFinding(prNumber, commitSha, finding) {
  const body = `${finding.summary}\n\n${renderMarker(finding)}`;

  if (finding.file && finding.line) {
    gh([
      "api",
      `repos/{owner}/{repo}/pulls/${prNumber}/comments`,
      "-f",
      `body=${body}`,
      "-f",
      `commit_id=${commitSha}`,
      "-f",
      `path=${finding.file}`,
      "-F",
      `line=${finding.line}`,
      "-f",
      "side=RIGHT",
    ]);
  } else {
    gh(["pr", "comment", String(prNumber), "--body", body]);
  }
}

function main() {
  const [, , prNumber, commitSha, findingsPath] = process.argv;
  if (!prNumber || !commitSha || !findingsPath) {
    throw new Error(
      "usage: node post-review-findings.mjs <pr-number> <head-sha> <findings.json>",
    );
  }
  const payload = JSON.parse(readFileSync(findingsPath, "utf8"));
  for (const finding of payload.findings) {
    postFinding(prNumber, commitSha, finding);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
