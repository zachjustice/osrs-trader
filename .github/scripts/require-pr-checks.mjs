import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { pathToFileURL } from "node:url";

// GitHub treats a skipped job as a successful required check. Distinguish
// intentional path-filter skips from selected jobs that never ran.
export function requirePRChecks(needs) {
  if (needs.changes?.result !== "success") {
    throw new Error("changes must succeed before PR checks can pass");
  }
  const groups = {
    go: ["go-tests", "go", "e2e"],
    web: ["web-tests", "web"],
    runelite: ["runelite-plugin"],
    scripts: ["script-tests", "scripts"],
  };
  for (const [filter, jobs] of Object.entries(groups)) {
    const selected = needs.changes.outputs?.[filter];
    if (selected !== "true" && selected !== "false") {
      throw new Error(`Missing change detection result for ${filter}`);
    }
    const expected = selected === "true" ? "success" : "skipped";
    for (const job of jobs) {
      const result = needs[job]?.result;
      if (result !== expected) {
        throw new Error(`${job}: expected ${expected}, got ${result ?? "missing"}`);
      }
    }
  }
}

if (import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  requirePRChecks(JSON.parse(readFileSync(0, "utf8")));
}
