// Fake gh for the disposable ticket-afk rehearsal. All public state lives in
// EPIC_STATE and every branch head comes from a real local bare Git remote.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { existsSync, appendFileSync, readFileSync, writeFileSync } from "node:fs";
import { e2eJobs, raceJobs, scriptJobs, webJobs } from "../pr-ci-jobs.mjs";

const { EPIC_STATE: file, EPIC_ORIGIN: origin } = process.env;
const state = JSON.parse(readFileSync(file));
const args = process.argv.slice(2);
const [command, sub, number] = args;
const flag = (name) => args.includes(name) ? args[args.indexOf(name) + 1] : undefined;
const field = (name) => args.find(a => a.startsWith(name + "="))?.slice(name.length + 1);
const repo = "zachjustice/quality-flipping-algorithm";
const endpoint = args.find(a => a.startsWith("repos/"))?.replace(`repos/${repo}`, "");
const git = (...args) => execFileSync("git", ["--git-dir", origin, ...args], { encoding: "utf8" }).trim();
const branch = t => `ticket/${t.number}`;
const head = t => git("rev-parse", `refs/heads/${branch(t)}`);
const author = { id: "U_owner", login: "owner" };
const provenance = { author, editor: null, lastEditedAt: null, userContentEdits: { totalCount: 0, nodes: [] } };
const page = (nodes = []) => ({ nodes, pageInfo: { hasNextPage: false } });
const labels = t => [{ name: t.hold ? "ready-for-human" : "ready-for-agent" }];
const prNumber = t => 1000 + t.number;
const ticket = id => state.find(t => t.number === Number(id));
const byPr = id => ticket(Number(id) - 1000);
const pr = t => ({ ...t.pr, id: `PR_${prNumber(t)}`, number: prNumber(t), headRefName: branch(t),
  headRefOid: head(t), baseRefName: "main", state: t.merged ? "MERGED" : "OPEN",
  isCrossRepository: false, mergeable: t.conflict && !t.work.some(w => w.phase === "conflict") && t.advanced
    ? "CONFLICTING" : "MERGEABLE" });
const issue = t => ({ number: t.number, repository_url: `https://api.github.com/repos/${repo}`,
  state: t.merged ? "closed" : "open", title: `Task ${t.number}`, body: t.body ?? "Implement this task.",
  labels: labels(t), assignees: t.claimed ? [author] : [] });
const body = () => flag("--body-file") ? readFileSync(flag("--body-file"), "utf8") : flag("--body") ?? field("body");
const save = () => writeFileSync(file, JSON.stringify(state));
function comment(t) {
  const id = "IC_" + t.comments.length;
  t.comments.push({ ...provenance, id, body: body() });
  return { node_id: id, body: body() };
}

function graphql() {
  if (field("query").includes("updateIssueComment")) {
    const t = state.find(t => t.comments.some(c => c.id === field("id")) && !t.merged && !t.hold);
    t.comments.find(c => c.id === field("id")).body = body();
    return {};
  }
  assert.match(field("query"), /AgentInputSnapshot/);
  const n = field("number");
  const isPr = field("query").includes("pullRequest(number:");
  const t = isPr ? byPr(n) : ticket(n);
  const entry = isPr ? { ...pr(t), comments: page(t.comments), reviews: page(), reviewThreads: page() }
    : { ...issue(t), id: "I_" + n, comments: page() };
  return { data: { repository: { id: "R_test", owner: author, [isPr ? "pullRequest" : "issue"]: {
    ...entry, ...provenance, timelineItems: { nodes: [], filteredCount: 0 },
  } } } };
}

function merge(t, expected) {
  assert.equal(head(t), expected);
  assert.equal(t.pr.isDraft, false);
  assert.equal(t.merged, undefined);
  git("merge-base", "--is-ancestor", "main", expected);
  git("update-ref", "refs/heads/main", expected);
  t.merged = expected;
  return { merged: true, sha: expected };
}

function execute() {
  if (flag("--repo")) assert.equal(flag("--repo"), repo);
  if (command === "auth" && sub === "status") return;
  if (command === "api") {
    if (sub === "user") return author.login;
    if (sub === "graphql") return graphql();
    if (endpoint === "") return !existsSync(process.env.HOME + "/no-push");
    if (endpoint?.startsWith("/actions/runs")) return { workflow_runs: [] };
    if (endpoint === "/issues/99/sub_issues?per_page=100") return [state.map(issue)];
    if (endpoint === "/rules/branches/main") return [{ type: "required_status_checks",
      parameters: { strict_required_status_checks_policy: !state.some(t => t.looseMain) } }];
    if (endpoint?.startsWith("/actions/workflows/pr-ci.yml/runs?")) {
      const sha = new URLSearchParams(endpoint.split("?")[1]).get("head_sha");
      const t = state.find(t => t.pr && !t.pr.isDraft && head(t) === sha);
      const runs = t && t.runHead === sha ? [{ event: "pull_request", head_sha: sha, head_repository: { full_name: repo },
        pull_requests: [{ number: prNumber(t), base: { ref: "main" }, head: { ref: branch(t), sha } }],
        id: t.run, created_at: "2026-01-01T00:00:00Z" }] : [];
      return { workflow_runs: runs };
    }
    const [, resource, id, action, label] = endpoint?.split("/") ?? [];
    if (resource === "issues" && !action) return ticket(id).blockedBy?.filter(n => !ticket(n)?.merged).length ?? 0;
    const t = byPr(id);
    if (action === "merge") return merge(t, field("sha"));
    if (action === "comments") return comment(t);
    if (action === "labels") {
      if (ticket(id)) {
        if (label === "ready-for-human") ticket(id).hold = false;
        else assert.equal(field("labels[]"), "ready-for-agent");
      } else if (label) t.pr.labels = t.pr.labels.filter(l => l.name !== label);
      else t.pr.labels.push({ name: field("labels[]") });
      return {};
    }
  }
  if (command === "issue") {
    const t = ticket(number);
    if (sub === "view") {
      if (flag("--jq")?.includes("join")) return labels(t)[0].name;
      if (flag("--jq") === "[.labels[].name]") return labels(t).map(label => label.name);
      return issue(t)[flag("--json")];
    }
    if (sub === "edit") {
      if (flag("--add-label") === "ready-for-human") t.hold = true;
      if (flag("--add-assignee")) t.claimed = true;
      return;
    }
    if (sub === "comment") { t.notice = body(); return; }
  }
  if (command === "label" && sub === "create") return;
  if (command === "pr") {
    if (sub === "list") {
      if (flag("--head")) return state.filter(t => t.pr && branch(t) === flag("--head")).map(pr);
      // An unrelated ticket PR remains open throughout, including on restart.
      return [757, ...state.filter(t => t.pr && !t.merged).map(t => t.number)].join("\n");
    }
    if (sub === "create") {
      const t = ticket(flag("--head").split("/")[1]);
      if (t.interrupt && !t.interrupted) {
        t.interrupted = head(t);
        save();
        const driver = Number(process.env.EPIC_DRIVER_PID);
        assert.ok(Number.isSafeInteger(driver) && driver > 1);
        process.kill(driver, "SIGTERM");
        process.exit(1);
      }
      assert.ok(!t.pr);
      assert.ok(args.includes("--draft"));
      t.pr = { title: flag("--title"), body: body(), isDraft: true, labels: [] };
      t.created = head(t);
      return `https://github.com/${repo}/pull/${prNumber(t)}`;
    }
    const t = byPr(number);
    if (sub === "view") {
      if (flag("--json") === "state,headRefOid") return `${pr(t).state} ${head(t)}`;
      return pr(t);
    }
    if (sub === "comment") return comment(t);
    if (sub === "merge") {
      if (t.advanceAtMergeCall && !t.advanced) {
        const base = git("rev-parse", "main");
        const tree = git("rev-parse", base + "^{tree}");
        t.advanced = git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
          "commit-tree", tree, "-p", base, "-m", "Concurrent merge just before merge request");
        git("update-ref", "refs/heads/main", t.advanced, base);
        save();
        // Strict required checks reject a head behind main, even if the
        // client's previous base observation and matching head were valid.
        console.error("The head branch is not up to date with the base branch");
        process.exit(1);
      }
      return merge(t, flag("--match-head-commit"));
    }
    if (sub === "ready") {
      t.pr.isDraft = args.includes("--undo");
      if (!t.pr.isDraft) {
        t.run = (t.run ?? t.number * 100) + 1;
        t.runHead = head(t);
        if (t.moveHead) git("update-ref", "refs/heads/" + branch(t), git("rev-parse", "main"));
      }
      return;
    }
  }
  if (command === "run" && sub === "view") {
    assert.ok(!args.includes("--log-failed"));
    const t = state.find(t => t.run === Number(number));
    const conclusion = t.ciFailure && !t.work.some(w => w.phase === "ci-fix") ? "failure" : "success";
    const headSha = t.runHead;
    if (t.advanceAtMergeCheck && !t.advanced && t.checks.length === 1) {
      const base = git("rev-parse", "main");
      const tree = git("rev-parse", base + "^{tree}");
      t.advanced = git("-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid",
        "commit-tree", tree, "-p", base, "-m", "Concurrent merge at final check");
      git("update-ref", "refs/heads/main", t.advanced, base);
    }
    t.checks.push({ headSha, conclusion, run: t.run });
    return { databaseId: t.run, headSha, event: "pull_request", status: "completed", conclusion,
      jobs: ["changes", "go", "web", "runelite-plugin", "scripts", "PR checks",
        ...raceJobs, ...e2eJobs, ...webJobs, ...scriptJobs]
        .map(name => ({ name, status: "completed", conclusion: name === "go" ? conclusion : "success" })) };
  }
  throw new Error("Unhandled gh command " + args.join(" "));
}

try {
  const result = execute();
  save();
  if (result !== undefined) console.log(typeof result === "string" ? result : JSON.stringify(result));
} catch (error) {
  appendFileSync(file + ".errors", error.stack + "\n");
  throw error;
}
