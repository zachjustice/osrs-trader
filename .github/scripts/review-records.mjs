// The operator's driver owns decisions. GitHub comments are publication
// receipts used to match approved prompt text, never a source of authority.
import { createHmac, randomBytes } from "node:crypto";
import {
  constants, closeSync, existsSync, fstatSync, lstatSync, mkdirSync, openSync, readFileSync,
  renameSync, unlinkSync, writeFileSync,
} from "node:fs";
import { fileURLToPath, pathToFileURL } from "node:url";
import { resolve } from "node:path";

const directory = fileURLToPath(new URL("../../.scratch/review-records/", import.meta.url));
const sha = /^[a-f0-9]{40}$/;

function readPrivate(path) {
  const fd = openSync(path, constants.O_RDONLY | constants.O_NOFOLLOW);
  try {
    const stat = fstatSync(fd);
    if (!stat.isFile() || stat.uid !== process.getuid() || (stat.mode & 0o077)) {
      throw new Error("Review storage requires owner-only files");
    }
    return readFileSync(fd);
  } finally {
    closeSync(fd);
  }
}

function keyFor(dir, create) {
  const path = resolve(dir, "key");
  if (create) {
    try {
      writeFileSync(path, randomBytes(32), { flag: "wx", mode: 0o600 });
    } catch (error) {
      if (error.code !== "EEXIST") throw error;
    }
  }
  const key = readPrivate(path);
  if (key.length !== 32) throw new Error("Invalid review record key");
  return key;
}

function sign(record, key) {
  return createHmac("sha256", key).update(JSON.stringify(record)).digest("hex");
}

function recordPath(dir, identity) {
  const { repository, pr, id, branch, base } = identity;
  if (!/^[\w.-]+\/[\w.-]+$/.test(repository) || !Number.isSafeInteger(pr) || pr < 1 ||
      typeof id !== "string" || !id || !/^ticket\/[1-9]\d*$/.test(branch) || !base) {
    throw new Error("Missing review identity");
  }
  return resolve(dir, repository.replace("/", "@") + "-" + pr + ".json");
}

function privateDirectory(dir) {
  const stat = lstatSync(resolve(dir));
  if (!stat.isDirectory() || stat.uid !== process.getuid() || (stat.mode & 0o077)) {
    throw new Error("Review storage requires an operator-owned private directory");
  }
}

export function readRecord(identity, dir = directory) {
  const path = recordPath(dir, identity);
  if (existsSync(path + ".pending")) throw new Error("Review record update in progress or interrupted");
  return loadRecord(identity, dir);
}

function loadRecord(identity, dir) {
  const path = recordPath(dir, identity);
  let envelope;
  try {
    privateDirectory(dir);
    envelope = JSON.parse(readPrivate(path));
  } catch (error) {
    if (error.code !== "ENOENT") throw error;
    return { version: 1, identity, generation: 0, review: null, threads: [], attempts: 0, ciFixRounds: 0 };
  }
  const { record, mac } = envelope;
  if (mac !== sign(record, keyFor(dir, false)) || record.version !== 1 ||
      Object.entries(identity).some(([key, value]) => record.identity[key] !== value)) {
    throw new Error("Review record could not be verified for this pull request");
  }
  return record;
}

function saveRecord(state, change, dir = directory) {
  const path = recordPath(dir, state.identity);
  mkdirSync(dir, { mode: 0o700, recursive: true });
  privateDirectory(dir);
  // Serialize publishers and reject a second decision made on stale evidence.
  const temporary = path + ".pending";
  const fd = openSync(temporary, "wx", 0o600);
  try {
    const record = loadRecord(state.identity, dir);
    if (state.generation !== record.generation || !sha.test(state.headSha)) {
      throw new Error("Review state changed during this phase");
    }
    change(record);
    record.generation++;
    const mac = sign(record, keyFor(dir, true));
    writeFileSync(fd, JSON.stringify({ record, mac }), { flush: true });
    renameSync(temporary, path);
  } catch (error) {
    unlinkSync(temporary);
    throw error;
  } finally {
    closeSync(fd);
  }
}

export function recordReview(state, receipt, threads, dir) {
  if (!receipt.id || !receipt.body || threads.some((thread) => !thread.id || !thread.body) ||
      new Set(threads.map((thread) => thread.id)).size !== threads.length) {
    throw new Error("Missing or duplicate finding receipt");
  }
  saveRecord(state, (record) => {
    if (record.threads.some((thread) => thread.marker === "needs-human" && !thread.isResolved)) {
      throw new Error("The previous review requires a human decision");
    }
    record.review = { ...receipt, sha: state.headSha };
    record.threads = threads;
  }, dir);
}

// Charge one round regardless of how many findings the fixer answered. Spend
// the review too, so even a fix reporting success without a commit is checked.
export function recordFix(state, results, dir) {
  saveRecord(state, (record) => {
    if (record.review?.sha !== state.headSha || record.review.spent) throw new Error("Fix lacks a current review");
    const pending = record.threads.filter((thread) => !thread.isResolved && thread.marker === "agent-fixable");
    const outcomes = new Map(results.map((result) => [result.threadId, result.outcome]));
    if (!pending.length || pending.length !== results.length || pending.some((thread) => !outcomes.has(thread.id))) {
      throw new Error("Fix results do not match the selected review");
    }
    for (const thread of pending) {
      thread.isResolved = outcomes.get(thread.id) === "fixed";
      if (!thread.isResolved) thread.marker = "needs-human";
    }
    record.attempts++;
    record.review.spent = true;
  }, dir);
}

export function recordCiFix(state, dir) {
  saveRecord(state, (record) => {
    if (record.review?.sha !== state.headSha || record.review.spent) throw new Error("CI fix lacks a current review");
    record.ciFixRounds++;
    record.review.spent = true;
  }, dir);
}

export function releaseHolds(state, findings, dir) {
  saveRecord(state, (record) => {
    for (const finding of findings) {
      const thread = record.threads.find((entry) => entry.id === finding.id);
      if (thread?.marker !== "needs-human" || thread.isResolved) throw new Error("Human hold changed");
      thread.isResolved = true;
    }
  }, dir);
}

if (process.argv[1] && import.meta.url === pathToFileURL(resolve(process.argv[1])).href) {
  const [, , action, statePath, resultsPath] = process.argv;
  const state = JSON.parse(readFileSync(statePath, "utf8"));
  if (action === "ci-fix") recordCiFix(state);
  else if (action === "fix") recordFix(state, JSON.parse(readFileSync(resultsPath, "utf8")));
  else throw new Error("Expected fix or ci-fix");
}
