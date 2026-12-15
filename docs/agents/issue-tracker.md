# Issue tracker: GitHub

Issues live in GitHub (`zachjustice/osrs-trader`); use `gh`. "Publish to the
issue tracker" means create an issue. Labels: [`triage-labels.md`](triage-labels.md).

## Commands

- Read: `gh issue view <n> --json title,body,labels,comments` (plain
  `--comments` prints only comments when piped). Filter with `--jq`.
- List: `gh issue list --state open --label <l> --json number,title,body,labels,comments`.
- Create: `gh issue create --title "..." --body "..."` (heredoc for multi-line bodies).
- Comment, label, close: `gh issue comment <n> --body`, `gh issue edit <n>
  --add-label/--remove-label`, `gh issue close <n> --comment`.

**PRs as a request surface: no.** _(`/triage` reads this flag.)_ A bare `#42`
may be a PR or an issue: try `gh pr view 42`, then `gh issue view 42`.

## Ticket kinds and acceptance criteria

- **Code** (`ready-for-agent`): every criterion is checkable from a fresh
  worktree: code, tests, the e2e suite, checked-in fixtures. Split anything
  else into a ticket blocked by this one; otherwise review flags the missing
  evidence and `ticket-afk.sh` hands the ticket back. A criterion that uses
  the research extract (the pseudonymized journal `flip journal
  export-research` writes) or `data/market.db`, as named in the ticket's
  `## Data` section, also counts as checkable by an agent.
- **Research** (`ready-for-agent` + `research`): findings from the operator's
  local data, not code. `ticket-afk.sh` posts them on the issue and closes it;
  no PR. The body gives absolute data paths (worktrees have no `data/`) and
  says to work on a copy, since opening a journal upgrades it (ADR 0011).
- **Human** (`ready-for-human`): needs the production host, live Stripe, real
  Accounts, or data not on the operator's machine.

## Relationships

Sub-issues define parent membership; dependency edges define prerequisites
(closed ones included). `ticket-afk.sh` orders work by them, so keep both
accurate. When fetching a ticket to assess scope or readiness, read its parent,
children and blockers too. Read before adding, and add only missing edges:

```sh
repo=zachjustice/osrs-trader
num_id() { gh api "repos/$repo/issues/$1" --jq .id; }

gh api "repos/$repo/issues/$child/parent"
gh api --paginate --slurp "repos/$repo/issues/$parent/sub_issues?per_page=100"
gh api --paginate --slurp "repos/$repo/issues/$child/dependencies/blocked_by?per_page=100"

gh api --method POST "repos/$repo/issues/$parent/sub_issues" -F sub_issue_id="$(num_id $child)"
gh api --method POST "repos/$repo/issues/$child/dependencies/blocked_by" -F issue_id="$(num_id $blocker)"
# Sibling order (before_id also works):
gh api --method PATCH "repos/$repo/issues/$parent/sub_issues/priority" \
  -F sub_issue_id="$(num_id $child)" -F after_id="$(num_id $previous)"
```

`main` requires status checks, not approvals (every PR has one author).

## Wayfinding (`/wayfinder`)

- **Map**: one issue labelled `wayfinder:map`, holding Notes / Decisions-so-far / Fog.
- **Child**: a sub-issue of the map, labelled `wayfinder:<research|prototype|grilling|task>`,
  plus `ready-for-agent` when actionable. Record blockers as dependencies; the
  frontier is the first eligible unblocked child.
- **Claim**: `gh issue edit <n> --add-assignee @me`, the session's first write.
- **Resolve**: comment the answer, close the child, then append a gist and link
  to the map's Decisions-so-far.

## Approve agent inputs

Supervise `ticket-afk.sh` runs until the maintainer completes the disposable
rehearsal in [#762](https://github.com/zachjustice/osrs-trader/issues/762).
The driver uses the approved issue snapshot for one ticket run. It checks PR
discussion again before review, fixes and CI fixes.

1. Preview the current issue from the driver checkout.

   ```sh
   mkdir -p .scratch
   node .github/scripts/agent-inputs.mjs preview zachjustice/osrs-trader 759 \
     .scratch/approved-agent-inputs .scratch/input-preview.json
   ```

   To preview PR discussion, append the PR number. The PR must belong to the
   issue's `ticket/<number>` branch. The driver also saves previews in
   `.scratch/agent-input-previews/ticket-<number>/` when assembling prompts.
2. Read the exact text and source in the preview. Append one line per approved
   digest to `.scratch/approved-agent-inputs` in the driver checkout. Keep this
   file under operator control. Removing a digest revokes that approval on the
   next read.
3. Start or rerun the driver. The issue title and body share a required
   approval. Discussion is included item by item, including replies from
   different authors. A fix round pauses until every selected finding is
   approved. CI fixes pause for approval of any fetched failure log tail. A
   follow-up review covers the full diff when the previous review record or a
   past finding lacks approval.

Approvals bind the repository, ticket, source identity, revision metadata and
text. An edit requires approval of the new digest. Missing source metadata
prevents approval. The approval file controls prompt assembly. Worker access
to GitHub and the host is tracked in
[#760](https://github.com/zachjustice/osrs-trader/issues/760).

## Approve CI optimizer batches

`./ci-optimize.sh 771 --plan` saves a local JSON preview of the issue inputs,
timings, and actions. Inspect the preview, then run
`./ci-optimize.sh 771 --apply PREVIEW DIGEST` with the printed digest. Creating
and enrolling a trial and dispatching a ready trial are separate batches.
A dispatch batch covers one child, since its merge can move the base. The
optimizer confirms closure directly and waits briefly for GitHub to close a
merged trial. An open child is shown by issue number. Run `--plan` again when
ready for the next batch.

If issue enrollment is interrupted, rerun the same `--apply PREVIEW DIGEST`
from the same checkout. The optimizer looks for the issue from the approved
preview and resumes at the pending link or label. An unconfirmed creation or
a change to the reviewed inputs leaves the pending step visible for
maintainer review. After resolving an enrollment manually or confirming
that GitHub never created the issue, retire the interrupted preview with
`touch .scratch/ci-optimize/applied-DIGEST`, using the pending preview's
digest in place of `DIGEST`. Then generate a fresh preview.

To include public research, use the `agent-inputs.mjs preview` command above
to find its digest. Pass `--research FILE` to the planner. Each line of the
file is `ISSUE PR|- DIGEST`, using `-` for issue discussion.

The driver scopes each trial to the approved child issue and runs the usual
code review and PR CI. A separate timing reviewer examines the trial once CI
passes. The timing workers follow the [isolated worker workflow](isolated-workers.md).
Stage sanitized Actions run and job metadata for both revisions in
`.scratch/agent-data/ticket-N/` in the driver checkout. Review the timing
research JSON and the timing verdict in the output previews. After approving
each pending worker output or adding a supervised exchange proposal, plan
and approve a fresh dispatch batch for the same child.

The timing evidence includes the head SHA, methods, gaps and cohorts with
GitHub Actions run links for each before-and-after pair. The target cohort
comes first. Distinct first-attempt runs measure the full queue wait.

If historical PR runs lack the required pairs, collect fresh runs at both
revisions. For a check set that runs the entire workflow, the maintainer can
dispatch PR CI on disposable refs pointing to the baseline and candidate
commits. Compare those dispatches with each other and document how they
represent the PR check set. Filtered check sets require comparable PR runs
that exercise the relevant filters.

The driver measures each pair from GitHub and posts the evidence and timing
review on the PR. When evidence falls short, the driver leaves the PR and
worktree open with the reason. After addressing the handoff, use the driver's
usual requeue command and approve a fresh optimizer batch for the child.
