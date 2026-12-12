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
