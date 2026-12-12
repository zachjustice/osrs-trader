# Issue tracker: GitHub

Issues and specs for this repo live as GitHub issues. Use the `gh` CLI for all operations.

Labels and triage rules: [`triage-labels.md`](triage-labels.md).

## Conventions

- **Create an issue**: `gh issue create --title "..." --body "..."`. Use a heredoc for multi-line bodies.
- **Read an issue**: `gh issue view <number> --json title,body,labels,comments`, which prints the body and comments even when piped (`--comments` alone prints only comments when piped). Filter with `--jq`.
- **List issues**: `gh issue list --state open --json number,title,body,labels,comments --jq '[.[] | {number, title, body, labels: [.labels[].name], comments: [.comments[].body]}]'` with appropriate `--label` and `--state` filters.
- **Comment on an issue**: `gh issue comment <number> --body "..."`
- **Apply / remove labels**: `gh issue edit <number> --add-label "..."` / `--remove-label "..."`
- **Close**: `gh issue close <number> --comment "..."`

Infer the repo from `git remote -v`; `gh` does this automatically when run inside a clone. This repo is `zachjustice/osrs-trader`.

## Acceptance criteria an agent can check

Every ticket is one of three kinds:

- **Code** (`ready-for-agent`): every criterion is checkable from a fresh
  worktree: code, tests, the e2e suite and checked-in fixtures. Split anything
  else into a ticket blocked by this one; otherwise review flags the missing
  evidence and `ticket-afk.sh` hands the ticket back. A criterion that uses
  the research extract (the pseudonymized journal `flip journal
  export-research` writes) or `data/market.db`, as named in the ticket's
  `## Data` section, also counts as checkable by an agent.
- **Research** (`ready-for-agent` + `research`): delivers findings, not code,
  from the operator's local data. `ticket-afk.sh` posts the findings on the
  issue and closes it; there is no PR. The body gives absolute data paths
  (worktrees have no `data/`) and says to work on a copy, since opening a
  journal upgrades it (ADR 0011).
- **Human** (`ready-for-human`): anything needing the production host, live
  Stripe, real Accounts, or data not on the operator's machine.

## Pull requests as a triage surface

**PRs as a request surface: no.** _(Set to `yes` if this repo treats external PRs as feature requests; `/triage` reads this flag.)_

When set to `yes`, PRs run through the same labels and states as issues, using the `gh pr` equivalents:

- **Read a PR**: `gh pr view <number> --comments` and `gh pr diff <number>` for the diff.
- **List external PRs for triage**: `gh pr list --state open --json number,title,body,labels,author,authorAssociation,comments` then keep only `authorAssociation` of `CONTRIBUTOR`, `FIRST_TIME_CONTRIBUTOR`, or `NONE` (drop `OWNER`/`MEMBER`/`COLLABORATOR`).
- **Comment / label / close**: `gh pr comment`, `gh pr edit --add-label`/`--remove-label`, `gh pr close`.

GitHub shares one number space across issues and PRs, so a bare `#42` may be either: resolve with `gh pr view 42` and fall back to `gh issue view 42`.

## When a skill says "publish to the issue tracker"

Create a GitHub issue.

## When a skill says "fetch the relevant ticket"

Run `gh issue view <number> --json title,body,labels,comments` (plain `--comments` prints only comments when piped). Read its native parent, children, and
blockers using the relationship commands below when assessing scope or readiness.

## Github native relationships

GitHub sub-issues define parent membership. Native dependency edges define
prerequisites, including closed prerequisites.

`ticket-afk.sh` uses these relationships to order work. Keep parent membership
and dependency edges accurate so automation selects prerequisites before
dependent tickets.

Use the REST API for relationships:
```sh
repo=zachjustice/osrs-trader
child_id=$(gh api "repos/$repo/issues/$child" --jq .id)
blocker_id=$(gh api "repos/$repo/issues/$blocker" --jq .id)

# Read membership and prerequisites, including every page.
gh api "repos/$repo/issues/$child/parent"
gh api --paginate --slurp "repos/$repo/issues/$parent/sub_issues?per_page=100"
gh api --paginate --slurp "repos/$repo/issues/$child/dependencies/blocked_by?per_page=100"

# Add only missing edges after comparing the reads above.
gh api --method POST "repos/$repo/issues/$parent/sub_issues" -F sub_issue_id="$child_id"
gh api --method POST "repos/$repo/issues/$child/dependencies/blocked_by" -F issue_id="$blocker_id"

# Set sibling order explicitly when needed; before_id is also supported.
previous_id=$(gh api "repos/$repo/issues/$previous" --jq .id)
gh api --method PATCH "repos/$repo/issues/$parent/sub_issues/priority" \
  -F sub_issue_id="$child_id" -F after_id="$previous_id"
```

API reference: [sub-issues](https://docs.github.com/en/rest/issues/sub-issues)
and [issue dependencies](https://docs.github.com/en/rest/issues/issue-dependencies).

## Branch protection

Protection on `main` is applied manually and requires status checks. Approvals
are not required because every PR shares one author.

## Wayfinding operations

Used by `/wayfinder`. The **map** is a single issue with native **child** tickets.
Follow the relationship and scheduling rules above.

- **Map**: an issue labelled `wayfinder:map`, holding Notes / Decisions-so-far / Fog.
- **Child ticket**: attach to the map with the sub-issues API. Label
  `wayfinder:<type>` (`research`/`prototype`/`grilling`/`task`).
  Add `ready-for-agent` when actionable.
- **Blocking / frontier**: record native dependencies and select the first
  eligible unblocked child using the ordering above.
- **Claim**: `gh issue edit <n> --add-assignee @me`, the session's first write.
- **Resolve**: comment with the answer, close the child, then append a context
  pointer (gist + link) to the map's Decisions-so-far.
