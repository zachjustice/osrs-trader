// Structural check for a review payload, run by run-agent.sh on both the
// primary Codex path and the Claude fallback path (the usage-limit swap).
// Codex's
// `--output-schema` enforces review-findings.schema.json's shape at the API
// level, but that schema format can't express "fixModel/fixEffort are
// required when disposition is agent-fixable" (Codex's structured-output
// mode forbids `allOf`/`if`/`then`, so those fields are merely nullable in
// the schema) - this script enforces that conditional requirement itself,
// on both paths. It reads the schema's own required-field lists rather than
// duplicating them, so it tracks review-findings.schema.json without a
// matching edit here for everything except that one conditional rule - but
// it is not a general JSON Schema validator, only this schema's specific
// shape (a top-level object plus one `finding` definition).
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

const CONDITIONAL_REQUIRED_WHEN_AGENT_FIXABLE = ["fixModel", "fixEffort"];

// Codex's schema lists file/line/fixModel/fixEffort in `required` purely
// because strict structured-output mode demands every property be required
// (nullable stands in for "optional"). A Claude fallback response is free
// text the model wasn't forced into that shape, so treat a field as
// structurally mandatory here only when its schema type excludes null.
function isNullable(propertySchema) {
  return Array.isArray(propertySchema?.type) && propertySchema.type.includes("null");
}

export function validate(schema, payload) {
  if (payload === null || typeof payload !== "object" || Array.isArray(payload)) {
    return "payload is not a JSON object";
  }
  for (const key of schema.required) {
    if (isNullable(schema.properties[key])) continue;
    if (!(key in payload)) return `missing required top-level field "${key}"`;
  }
  if (!Array.isArray(payload.findings)) return `"findings" is not an array`;

  // An aborted review is its own result, not a review with findings: a finding
  // beside it would be posted by nothing and read by no one, so the payload is
  // malformed rather than half of each.
  const abortReason = payload.abortReason ?? null;
  if (abortReason !== null) {
    if (typeof abortReason !== "string" || abortReason.trim() === "") {
      return `"abortReason" must be null or a non-empty reason`;
    }
    if (payload.findings.length > 0) return `an aborted review ("abortReason" set) cannot carry findings`;
  }

  const findingSchema = schema.definitions.finding;
  const dispositionEnum = findingSchema.properties.disposition.enum;

  for (const [index, finding] of payload.findings.entries()) {
    if (finding === null || typeof finding !== "object" || Array.isArray(finding)) {
      return `findings[${index}] is not an object`;
    }
    for (const key of findingSchema.required) {
      if (isNullable(findingSchema.properties[key])) continue;
      if (!(key in finding)) return `findings[${index}] missing required field "${key}"`;
    }
    if (!dispositionEnum.includes(finding.disposition)) {
      return `findings[${index}].disposition "${finding.disposition}" is not one of ${dispositionEnum.join(", ")}`;
    }
    if (finding.disposition === "agent-fixable") {
      for (const key of CONDITIONAL_REQUIRED_WHEN_AGENT_FIXABLE) {
        if (finding[key] === null || finding[key] === undefined) {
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
