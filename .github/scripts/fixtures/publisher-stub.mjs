// The driver tests use a local bare origin and local fake providers.
import { execFileSync, spawnSync } from "node:child_process";
import { copyFileSync, existsSync, mkdirSync, writeFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { join } from "node:path";

const [, , phase, , , , base, ...args] = process.argv;
const head = () => execFileSync("git", ["rev-parse", "HEAD"], { encoding: "utf8" }).trim();
if (phase === "open-pr" || phase === "push") {
  console.log(head());
} else {
  mkdirSync(".scratch", { recursive: true });
  if (phase === "conflict") spawnSync("git", ["merge", "--no-edit", "origin/" + base]);
  const result = spawnSync(fileURLToPath(new URL("./run-agent.sh", import.meta.url)), args.slice(0, 6), { stdio: "inherit" });
  for (const file of ["pr-body.md", "research-comment.md"]) {
    if (existsSync(".scratch/" + file)) copyFileSync(".scratch/" + file, join(process.env.RUNNER_TEMP, file));
  }
  writeFileSync(join(process.env.RUNNER_TEMP, "approved-head"), head());
  process.exitCode = result.status ?? 1;
}
