// Run from the trusted driver checkout, before opting in to Clove.
import { execFileSync } from "node:child_process";
import { copyFileSync, mkdtempSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { guest, limit, profileContext, runtime, ssh, validateDirectory } from "./transport.mjs";

const [profile, image, old] = process.argv.slice(2);
profileContext(profile);
if (image === "--discard") {
  guest(profile, validateDirectory(old), "discard");
  process.exit(0);
}
if (!/^sha256:[0-9a-f]{64}$/.test(image || "") || old) {
  throw Error("Usage: node prepare-worker.mjs PROFILE IMAGE_ID | PROFILE --discard GUEST_DIR");
}
const ref = "refs/remotes/origin/main";
const base = execFileSync("git", ["rev-parse", ref], { encoding: "utf8" }).trim();
if (!/^[0-9a-f]{40}$/.test(base)) throw Error("Invalid base commit");
const directory = mkdtempSync(join(tmpdir(), "clove-seed-"));
let lab;
let transferred = false;
try {
  execFileSync("git", ["bundle", "create", join(directory, "base.bundle"), ref], { stdio: "ignore" });
  for (const file of ["worker.py", "guard.py", "setup.py", "warm.py"])
    copyFileSync(new URL(file, import.meta.url), join(directory, file));
  writeFileSync(join(directory, "metadata.json"), JSON.stringify({ ...runtime(), base, image }), { mode: 0o600 });
  lab = validateDirectory(ssh(profile, ["mktemp", "-d", "/var/tmp/flip-clove.XXXXXXXX"]));
  const bytes = execFileSync("tar", ["-C", directory, "-cf", "-", "."], {
    env: { ...process.env, COPYFILE_DISABLE: "1" }, maxBuffer: limit,
  });
  ssh(profile, ["tar", "-xf", "-", "-C", lab], bytes);
  transferred = true;
  ssh(profile, ["env", `HOME=${lab}`, "FLIP_CLOVE_RUNNER=1", "python3", `${lab}/setup.py`]);
  console.log(lab);
} catch (error) {
  if (lab) {
    try {
      if (transferred) guest(profile, lab, "discard");
      else ssh(profile, ["rm", "-rf", "--", lab]);
    } catch { console.error(`Clove seed preparation failed in ${lab}. Discard it before retrying.`); }
  }
  throw error;
} finally {
  rmSync(directory, { recursive: true, force: true });
}
