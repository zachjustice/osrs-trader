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
  no PR. If a child needs production trading data, follow the
  [research journal guide](research-journal.md) to stage the existing extract
  for that child in the checkout that runs `ticket-afk.sh`. List the absolute
  paths inside the container under `## Data` in each research issue. Work on
  a copy when opening a journal (ADR 0011).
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

For ordinary tickets the driver trusts the repository owner's GitHub User
node ID. To authorize additional authors and editors, set
`TICKET_TRUSTED_USER_IDS` in the operator shell to a comma-separated list of
User node IDs. Verify each identity before adding it. Obtain the ID with
`gh api users/LOGIN --jq .node_id`. Keep the driver's checkout and environment
outside worker access.

The driver pins the issue and selected discussion in
`.scratch/agent-input-previews/ticket-N/revision`. It rechecks the snapshot
during work and on restart. If the revision changes or evidence is incomplete,
inspect the saved previews, resolve the discrepancy and use
`./ticket-afk.sh --requeue N` to start a new selection. Inspect any existing
work against the revised instructions before requeueing. PR discussion is
filtered per entry. Private review receipts authenticate findings. CI repair
gets the selected run ID, head and failed checks.

## Supervised exchange

For manual proposals, choose a reviewed
offline Linux image with Git, Bash, Python 3, tar and coreutils, usable by
UID 10001. Keep credentials out of it. Set `AGENT_IMAGE` to the full local
image ID from `docker image inspect --format '{{.Id}}' IMAGE`. Set
`AGENT_EXCHANGE=1` for manual proposals.

Inspect `job.json` under `.scratch/agent-output-previews/ticket-N/exchange/`.
Work only in an isolated environment. The bundle includes reachable history.
Write proposed Bash commands to `proposal.sh` beside the job, then rerun the
same command. The offline worker runs the proposal in `/tmp/work`. Commit
changes there, leave a clean checkout and follow the job's output format.
Review each result as described in `./ticket-afk.sh --help`. Move rejected
proposals and pending JSON out of the preview directory before retrying.
