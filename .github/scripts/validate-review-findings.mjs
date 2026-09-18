// Structural check for a Claude fallback review payload
// (docs/agents/pr-workflow.md's Codex/Claude fallback section, run by
// run-agent.sh). Codex's own `--output-schema` enforces
// review-findings.schema.json on the primary path; this only needs to catch
// a garbled or prose Claude response before post-review-findings.mjs posts
// it as PR comments. It reads the schema's own required-field lists rather
// than duplicating them, so it tracks review-findings.schema.json without a
// matching edit here - but it is not a general JSON Schema validator, only
// this schema's specific shape (a top-level object plus one `finding`
// definition with a conditional requirement).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

export function validate(schema, payload) {
  if (payload === null || typeof payload !== "object" || Array.isArray(payload)) {
    return "payload is not a JSON object";
  }
  for (const key of schema.required) {
    if (!(key in payload)) return `missing required top-level field "${key}"`;
  }
  if (!Array.isArray(payload.findings)) return `"findings" is not an array`;

  const findingSchema = schema.definitions.finding;
  const dispositionEnum = findingSchema.properties.disposition.enum;
  const conditionalRequired = findingSchema.allOf?.[0]?.then?.required ?? [];

  for (const [index, finding] of payload.findings.entries()) {
    if (finding === null || typeof finding !== "object" || Array.isArray(finding)) {
      return `findings[${index}] is not an object`;
    }
    for (const key of findingSchema.required) {
      if (!(key in finding)) return `findings[${index}] missing required field "${key}"`;
    }
    if (!dispositionEnum.includes(finding.disposition)) {
      return `findings[${index}].disposition "${finding.disposition}" is not one of ${dispositionEnum.join(", ")}`;
    }
    if (finding.disposition === "agent-fixable") {
      for (const key of conditionalRequired) {
        if (!(key in finding)) {
          return `findings[${index}] is agent-fixable but missing required field "${key}"`;
        }
      }
    }
  }
  return null;
}

function main() {
  const [, , schemaPath, dataPath] = process.argv;
  if (!schemaPath || !dataPath) {
    throw new Error("usage: node validate-review-findings.mjs <schema.json> <findings.json>");
  }
  const schema = JSON.parse(readFileSync(schemaPath, "utf8"));

  let payload;
  try {
    payload = JSON.parse(readFileSync(dataPath, "utf8"));
  } catch (err) {
    console.error(`validate-review-findings: "${dataPath}" is not valid JSON: ${err.message}`);
    process.exit(1);
  }

  const error = validate(schema, payload);
  if (error) {
    console.error(`validate-review-findings: ${error}`);
    process.exit(1);
  }
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  main();
}
