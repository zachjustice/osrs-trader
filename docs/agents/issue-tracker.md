# Issue tracker: GitHub

Issues and specs for this repo live as GitHub issues. Use the `gh` CLI for all operations.

## Conventions

- **Create an issue**: `gh issue create --title "..." --body "..."`. Use a heredoc for multi-line bodies.
- **Read an issue**: `gh issue view <number> --comments`, filtering comments by `jq` and also fetching labels.
- **List issues**: `gh issue list --state open --json number,title,body,labels,comments --jq '[.[] | {number, title, body, labels: [.labels[].name], comments: [.comments[].body]}]'` with appropriate `--label` and `--state` filters.
- **Comment on an issue**: `gh issue comment <number> --body "..."`
- **Apply / remove labels**: `gh issue edit <number> --add-label "..."` / `--remove-label "..."`
- **Close**: `gh issue close <number> --comment "..."`

Infer the repo from `git remote -v`; `gh` does this automatically when run inside a clone. This repo is `zachjustice/osrs-trader`.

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

Run `gh issue view <number> --comments`. Read its native parent, children, and
blockers using the relationship commands below when assessing scope or readiness.

## Native relationships and scheduling

GitHub sub-issues define parent membership. Native dependency edges define
prerequisites, including closed prerequisites. Bodies hold specifications,
explanatory links, and model/effort annotations. Relationship metadata belongs
in GitHub; body text and task lists do not select or unblock tickets.

Use the REST API for relationships. Endpoint paths take issue **numbers**;
relationship fields take numeric database **IDs**, obtained from `.id`
(not `.number` or `.node_id`). These examples use shell variables
`repo`, `parent`, `child`, and `blocker`:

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

An absent parent returns HTTP 404. Distinguish that response from authentication,
permission, and network failures. Stop on a conflicting parent; leave
`replace_parent` unset. Re-read relationships after writes and before removing
obsolete metadata. Preserve specification links and explanatory prose. Retry
transient failures with a bound, preserve the failing exit status, and stop if
retries are exhausted. An API failure is never an empty frontier.

For scheduling, read the parent's paginated direct sub-issues in GitHub sibling
order. Keep children in this repository that are open, labelled
`ready-for-agent`, and either unassigned or assigned to the authenticated
operator (`gh api user --jq .login`). Put operator-assigned tickets first,
preserving sibling order within both groups. Exclude `ready-for-human` tickets
and re-read current labels before selecting or resuming work.

Read each candidate with `gh api repos/$repo/issues/$child`.
`issue_dependencies_summary.blocked_by` counts open blockers; zero admits the
ticket even when closed prerequisites remain linked. Require a present,
nonnegative integer JSON number: missing, null, or invalid summaries are errors.
First eligible unblocked child wins. Use the same membership and assignment
rules when deciding whether an open `ticket/*` PR can resume. Dependencies are
direct edges; add only the stated prerequisites, without inferred transitive
edges.

API reference: [sub-issues](https://docs.github.com/en/rest/issues/sub-issues)
and [issue dependencies](https://docs.github.com/en/rest/issues/issue-dependencies).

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
