// The operator selects a prepared guest directory and its local Colima engine.
// Only trusted driver-supplied, validated arguments may cross the SSH boundary.
import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { readFileSync } from "node:fs";
import { options, command } from "../worker-runtime.mjs";

export const limit = 128 * 1024 * 1024;
const files = ["worker.py", "guard.py", "setup.py", "warm.py"];
export function runtime() {
  const hash = createHash("sha256");
  for (const file of files) hash.update(file + "\0").update(readFileSync(new URL(file, import.meta.url))).update("\0");
  hash.update(JSON.stringify({ options, command }));
  return { options, command, version: hash.digest("hex") };
}

export function profileContext(profile) {
  if (!/^[a-zA-Z0-9][a-zA-Z0-9_-]*$/.test(profile || "")) throw Error("Invalid Colima profile");
  return profile === "default" ? "colima" : `colima-${profile}`;
}

export function validateDirectory(directory) {
  if (!/^\/var\/tmp\/flip-clove\.[a-zA-Z0-9]+$/.test(directory || "")) throw Error("Invalid Clove guest directory");
  return directory;
}

export function ssh(profile, args, input, timeout = 3600000) {
  profileContext(profile);
  return execFileSync("colima", ["ssh", "--profile", profile, "--", ...args], {
    input, encoding: "utf8", maxBuffer: limit, timeout, stdio: ["pipe", "pipe", "pipe"],
  }).trim();
}

export function guest(profile, directory, action, ...args) {
  validateDirectory(directory);
  // All guest operation arguments are fixed words, image IDs or commit/digest IDs.
  if (![action, ...args].every(arg => /^[a-zA-Z0-9:_-]+$/.test(arg))) throw Error("Invalid guest operation");
  return ssh(profile, ["env", `HOME=${directory}`, "FLIP_CLOVE_RUNNER=1", "python3",
    `${directory}/worker.py`, action, ...args], undefined, 120000);
}

export function selectClove(job) {
  if (!process.env.AGENT_CLOVE_PROFILE || job.exchange || job.phase === "research") return;
  const profile = process.env.AGENT_CLOVE_PROFILE;
  const directory = validateDirectory(process.env.AGENT_CLOVE_DIR);
  const context = profileContext(profile);
  const active = execFileSync("docker", ["context", "show"], { encoding: "utf8", timeout: 10000 }).trim();
  if (active !== context || process.env.DOCKER_HOST) throw Error("Clove profile must match the active local Docker context");
  return { profile, directory, context, version: runtime().version };
}

export function guardedCommand(args) {
  return ["python3", "-I", "-c", readFileSync(new URL("guard.py", import.meta.url), "utf8"), "--exec", ...args];
}
