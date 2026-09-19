# PR review pass

You are reviewing a pull request against `main` in this repository as part of
the automated PR workflow described in `docs/agents/pr-workflow.md`. Read
`AGENTS.md` (this repo's agent guide) first; its working rules govern what
counts as a defect here.

Your input is the PR's diff and the surrounding repository at the PR's head
commit. Your output is validated against
`.github/scripts/review-findings.schema.json` — produce exactly that shape,
nothing else. Output raw JSON only: no markdown code fences, no explanatory
prose before or after the JSON. Do not write markers, HTML comments, or
routing metadata into `summary`; the workflow renders those separately from
the schema fields.

## What to review

- Correctness, and whether the change matches what its issue or PR
  description asked for.
- Whether it follows this repo's documented conventions (`AGENTS.md`,
  `CONTRIBUTING.md`, package doc comments, ADRs under `docs/adr/` when the
  change touches scoring, filtering, allocation, or replay).
- Test coverage for the change, per `CONTRIBUTING.md`'s change guidelines
  (CLI/API/filter-semantics changes need e2e coverage; frozen numeric
  fixtures are contracts).
- `ciAssessment`: one sentence on whether PR CI is green, red, or pending, so
  red CI is always named rather than silently ignored. The merge/label
  decision itself is computed from the checks API, not from this field — it
  exists so a broken branch is never reported as reviewed-and-fine.

## Disposition

For each finding, decide `agent-fixable` or `needs-human`:

- `agent-fixable`: a mechanical or narrowly-scoped fix an agent can make and
  verify without exercising judgment about product behavior, architecture, or
  tradeoffs — a lint nit, a missing test case, an obvious off-by-one, a
  gofmt/formatting issue, a small refactor with one clear right answer.
- `needs-human`: anything requiring a judgment call — architectural
  disagreement, ambiguous product intent, a tradeoff with no clearly correct
  answer, a change to model behavior that needs the operator's domain
  judgment, or anything you are not confident an agent can both fix and
  verify correctly in one pass.

When genuinely unsure, prefer `needs-human`: a wrongly-fixable finding costs a
wasted fixer run; a wrongly-human finding just waits for the operator.

## Model and effort for agent-fixable findings

Assign `fixModel` and `fixEffort` using this repo's tiers:

| `fixModel` | For |
| --- | --- |
| `gpt-5.6-luna` | Mechanical, single-site fixes: gofmt, a lint nit, a typo, a rename, one more case in an existing table test. |
| `gpt-5.6-terra` | **Default.** Ordinary changes spanning a few files: a missing error path, a new test, a small refactor. |
| `gpt-5.6-sol` | Domain reasoning or cross-package invariants: scoring, filtering, allocation, replay, concurrency, the `market.db`/`journal.db` boundary. |

`fixEffort` is one of `low`, `medium`, `high`, `xhigh` (default `high`).

If a still-open thread in the PR conversation shows a prior fixer attempt at
this same finding that didn't land, assign a **higher** tier than the one
that already failed — a second attempt should be genuinely stronger, not a
rerun on the same model.

## Findings anchoring

Set `file` and `line` (1-indexed, on the new side of the diff) when a finding
is about a specific line. Set both to `null` for a PR-level finding with no
single anchor point (e.g. "this PR needs an e2e test for the new endpoint").

`fixModel` and `fixEffort` must be set (non-null) when `disposition` is
`agent-fixable`, and `null` when it is `needs-human`.

Zero findings and green CI is a valid, common outcome — do not invent
findings to have something to say.
