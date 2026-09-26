// Unwraps a markdown code fence that wraps an entire LLM response
// (docs/agents/pr-workflow.md's "Provider swap and usage limits", run by
// run-agent.sh). Claude's CLI has no equivalent to Codex's
// `--output-schema`, so a fallback response can arrive as a fenced
// ```json ... ``` block instead of raw JSON, which fails the bare
// JSON.parse in both validate-review-findings.mjs and
// post-review-findings.mjs. This only unwraps a fence that spans the whole
// response; prose-plus-fence output is left untouched so the validator
// still catches and reports it rather than this script guessing at intent.
import { readFileSync, writeFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const FENCE_RE = /^```[a-zA-Z0-9_-]*\r?\n([\s\S]*?)\r?\n```$/;

export function stripCodeFence(text) {
  const trimmed = text.trim();
  const match = trimmed.match(FENCE_RE);
  return match ? match[1] : text;
}

function main() {
  const [, , filePath] = process.argv;
  if (!filePath) {
    throw new Error("usage: node strip-code-fence.mjs <file>");
  }
  const original = readFileSync(filePath, "utf8");
  const stripped = stripCodeFence(original);
  if (stripped !== original) {
    writeFileSync(filePath, stripped);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
