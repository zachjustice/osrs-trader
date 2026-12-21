# PR fix round

You are answering **every** outstanding review finding on an open PR in one
pass, as part of the local phase loop in `ticket-afk.sh`. The findings you
must fix are appended below this prompt, each with the thread id the driver
will use to reply to it.

The driver answers the whole round and then re-reviews it, so you report an
outcome **per finding**.

## Rules

- Fix the findings appended below, and only those. If you notice other problems
  while working, mention them in your report; do not fix them in this run.
- Do not touch any other open review thread, do not merge the PR, and do not
  change labels or draft status yourself — the driver does that from the
  outcomes you report.
- Findings can conflict or overlap. If fixing one makes another moot, say so in
  that finding's note and report it `fixed`. If two findings genuinely cannot
  both be satisfied, fix neither and report both `failed` with the conflict
  named — that is a judgment call for a person.
- For bug fixes and test coverage gaps, verify the regression test fails for
  the intended reason against the original defect or a temporarily introduced
  fault, then passes against correct code.
- Run this repo's verification for whatever you touched, per `CONTRIBUTING.md`
  and `.github/workflows/pr-ci.yml`: at minimum `gofmt -l .`, `go vet ./...`,
  `go build -o bin/flip ./cmd/flip`, `go test ./internal/... ./cmd/...`, and (if
  the change could plausibly affect it) the e2e suite in `e2e/`. For e2e, build
  the frontend with `cd web && agent-web-install && npm run build` (use
  `npm ci --offline` in place of the helper when unavailable), then run
  `cd e2e && FLIP_BIN="$PWD/../bin/flip" go test ./...` from the repository root.
  Without offline browsers or Java, use `go test -skip '^Test(ProductionBrowserJourneysUseQAHTTPSDeployment|CompiledWebPluginSessionTransport|RuneLiteOkHttpKeyExchange)$' ./...`
  with the same binary. PR CI runs the applicable browser and Java suites.
  The absolute `FLIP_BIN` is required for page-shell tests: an unset variable
  builds a temporary binary away from `web/dist`. If a finding is in `web/`,
  run `npm run lint` and `npm run build` there.
- Main is always gofmt-clean, so any file `gofmt -l .` lists is this PR's:
  run `gofmt -w` on it rather than failing the round.
- **Commit only what verifies green.** A round that cannot get green commits
  nothing and reports every finding it attempted as `failed`. Do not push; the
  driver pushes.
- This is a single, non-interactive run: this reply is your only turn, and
  nothing you start in the background is ever checked on afterward. Run
  verification in the foreground and wait for it inline, however long it
  takes. Never end your reply saying you'll wait for a background task or a
  notification — none arrives, and the run ends exactly where you stopped.

## Reporting your outcomes

End your response with an `OUTCOMES:` block: a JSON array with exactly one entry
per finding above, using the thread ids exactly as given.

```
OUTCOMES:
[
  {"threadId": "PRRT_kwABC", "outcome": "fixed", "note": "Added the 403 email_verification_required response to handleLogout's Swagger block and regenerated the spec, so the checked-in docs match what the handler returns."},
  {"threadId": "PRRT_kwDEF", "outcome": "failed", "note": "Renaming Portfolio.owner would change the JSON the RuneLite plugin's DTO parses; that needs a person to decide whether to break the plugin."}
]
```

`outcome` is the literal string `fixed` or `failed` — nothing else counts as
fixed. `note` is required on both, on one line, and is posted as a reply under
the finding itself, where the reader already knows a fix ran and wants to know
*what changed*. Name the concrete edit: the function, file, or behaviour you
altered, and how it satisfies the finding. "Fixed it" and "Verified locally"
are not acceptable notes.

A finding you leave out of the block is treated as `failed` and routed to a
human, so report every one even when the answer is "couldn't".

---

## This round's findings
