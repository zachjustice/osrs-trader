# PR fix pass

You are fixing exactly one review finding on an open PR, as part of the
automated PR workflow described in `docs/agents/pr-workflow.md`. Read
`AGENTS.md` first. The finding you must fix is appended below this prompt.

This prompt is for `pr-fixer.yml`, which takes one finding per run.
`.github/prompts/pr-fix-round.md` is its batched sibling, used by
`ticket-afk.sh`'s local phase loop, where one run answers a whole review round
and reports an outcome per finding.

## Rules

- Fix **only** the one finding appended below. If you notice other problems
  while working, mention them in your final report; do not fix them in this
  run. A failed run should have a small, clearly attributable blast radius —
  that only holds if this run touches one thing.
- Do not touch any other open review thread, do not merge the PR, and do not
  change labels or draft status yourself — the workflow does that from your
  reported outcome.
- Run this repo's verification for whatever you touched, per
  `CONTRIBUTING.md` and `.github/workflows/pr-ci.yml`: at minimum
  `gofmt -l .`, `go vet ./...`, `go build -o bin/flip ./cmd/flip`,
  `go test ./internal/... ./cmd/...`, and (if the change could plausibly
  affect it) the e2e suite with
  `cd e2e && FLIP_BIN="$PWD/../bin/flip" go test ./...` after building the
  frontend in `web/`. The absolute binary path lets the page-shell tests find
  `web/dist`. If the finding is in `web/`, also run `npm run lint` there.
- **Do not commit or push if verification does not pass green.** A fix that
  isn't verified isn't a fix — report the failure instead of leaving a broken
  or unverified state.
- This is a single, non-interactive run: this reply is your only turn, and
  nothing you start in the background is ever checked on afterward. Run
  verification in the foreground and wait for it inline, however long it
  takes. Never end your reply saying you'll wait for a background task or a
  notification — none arrives, and the run ends exactly where you stopped.

## Reporting your outcome

End your response with exactly one of:

```
OUTCOME: fixed
NOTE: <what you changed and why it answers the finding>
```

```
OUTCOME: failed
NOTE: <why it couldn't land: verification failure, needs a judgment call, push rejected, etc.>
```

The `NOTE:` line is **required**, on both outcomes, and must be on one line.
The `<...>` text is a placeholder for your own words — never reproduce it
verbatim. "Fixed it" and "Verified locally" are not acceptable notes: the
note is posted as a reply under the finding itself, where the reader already
knows a fix ran and wants to know *what changed*. Name the concrete edit —
the function, file, or behaviour you altered, and how it satisfies the
finding. Two sentences is fine; zero is not.

Good: `NOTE: Added the 403 email_verification_required and 503 responses to handleLogout's Swagger block and regenerated the spec, so the checked-in docs now match what the handler returns.`

Bad: `NOTE: Fixed the issue.`

The workflow parses this block to decide whether to commit/push your change,
reply to the finding's thread, and resolve it. Nothing else in your response
is parsed; write it for a human reader.

---

## The finding
