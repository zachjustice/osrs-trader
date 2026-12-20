// Copied into the test driver's disposable scripts directory.
import { spawnSync } from "node:child_process";
import { readFileSync, writeFileSync } from "node:fs";

const [, , mode, engine, model, effort, file, output] = process.argv;
const prompt = readFileSync(file, "utf8");
const args = ["--model", model, "--effort", effort];
if (engine === "claude") {
  args.push("--permission-mode", process.env.RUN_AGENT_SAFE === "1" ? "auto" : "acceptEdits");
  if (mode === "review") args.push("--json-schema", "{}", "--output-format", "json");
  if (mode === "fix") args.push("--output-format", "text");
  args.push("-p", prompt);
} else {
  if (mode === "review") args.push("--output-schema", "stub", "-o", output);
  args.push(mode === "implement" ? prompt : "-");
}
if (!process.env.FIXTURE_PROVIDERS || !["claude", "codex"].includes(engine)) throw new Error("Missing CLI stubs.");
const result = spawnSync(process.env.FIXTURE_PROVIDERS + "/" + engine, args, { input: prompt, encoding: "utf8" });
process.stdout.write(result.stdout || "");
if (mode === "review" && engine === "claude" && result.status === 0) {
  writeFileSync(output, JSON.stringify(JSON.parse(result.stdout).structured_output));
}
process.exitCode = result.status ?? 1;
