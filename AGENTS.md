# Agent guide

Quality Flipping Algorithm (QFA) is an OSRS Grand Exchange web app and RuneLite plugin that advises
manual offers; it never automates play. CLI tools serve internal research and
operations (ADR 0019).

## Where to look

- Domain terms and OSRS constraints: [`docs/agents/domain.md`](docs/agents/domain.md).
- Scoring, filtering, allocation, replay: [`docs/model.md`](docs/model.md);
  decisions in [`docs/adr/`](docs/adr/).
- Packages, storage, routes, configuration, test seams:
  [`docs/architecture.md`](docs/architecture.md); invariants in package doc comments.
- API contracts: Swagger under `internal/tradelog/web/docs/`, then the handler.
- Frontend: [`web/AGENTS.md`](web/AGENTS.md); RuneLite plugin:
  [`runelite-plugin/AGENTS.md`](runelite-plugin/AGENTS.md).
- e2e and manual QA: [`e2e/README.md`](e2e/README.md); deployment: [`docs/deployment.md`](docs/deployment.md).
- Tickets: read [`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md) before creating or changing one.
- Research on journal or market data: read [research-workflow.md](docs/agents/research-workflow.md) before drafting specs or tickets.

## Commands

Personal CLI commands need `--user`; `flip web` is configured by environment only.

```sh
go build -o bin/flip ./cmd/flip   # `go build ./...` at the root overwrites the `flip` directory
go vet ./...
go test ./internal/...
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...
```

## Gotchas

- **Owner comes from the Principal.** Personal handlers read through
  `journalForPrincipal`; Portfolio handlers resolve the path's Character inside
  that Account before any Portfolio access. Unknown and foreign Characters get
  the same not-found. Lift a route-registry denial only with a real check and a
  caller-bound handler.
- **Personal SQL lives only in `internal/journal`** (via `journal.ForUser`);
  `market.db` is an ownerless cache. Timestamps are `_ms` columns.
  `consumers_test.go` enforces both.
- **Schema change:** bump `journal.SchemaVersion`, add an upgrade step, run
  `go test ./internal/journal -run TestSchemaGolden -update`, keep the previous
  golden (ADR 0011).
- **Recommendation ids are opaque**, never times.
- **Operator config** is fixed at `config.OperatorKeys`; `RemovedKeys` fail
  loudly. Strategy constants live in their owning packages.
- **Model changes stay auditable** through `evaluate.Evaluate` and `flip explain`.
- **Comments and docs** hold rationale and non-obvious constraints, tersely;
  change history goes in PR bodies.
- **Tests** Each test and assertion must catch a distinct, plausible regression.
  Derive expected results independently of production logic. Isolate competing
  conditions and exercise decision boundaries. Avoid tautologies, duplicated
  implementation, and assertions on static copy, constants, SQL text or docs.
- **Contracts** change only deliberately (`-update`): frozen numeric fixtures,
  Plugin DTO goldens, authorize page fixtures. CLI output or filter changes
  need e2e coverage; API changes need regenerated Swagger (`go generate ./cmd/flip`).
- **Merging to `main` deploys to production** (live Stripe, real Accounts)
  once CI passes, including unattended `ticket-afk.sh` merges
  ([pushed deploys](docs/deployment.md#pushed-deploys)).
- **Production** is https://flip.zachjustice.dev. The maintainer is its only
  user: run authorized load tests on demand unless told a time. For manual QA,
  `cd e2e && go run ./tools/qa` starts a disposable local deployment with the
  production configuration (`flip web` has no test mode).
- An OSRS account can be signed in on only one device at a time. Players must log
  out before switching between mobile and desktop; the login screens usually make
  the switch take at least 30 seconds. Only the RuneLite desktop client supports
  plugins.
- The game sets Grand Exchange Slots: free-to-play Characters have 3, and member
  Characters have 8 including free-to-play worlds. World type restricts eligible
  items, not a member Character's Slots. `flip` reads game state to plan advice;
  it cannot change GE Slots.
- As of Dec 10 2026, this project is a side-project with 1 user, the maintainer, and no
  production traffic. Hard cut overs, testing in prod, load tests in prod are
  currently acceptable. (UPDATE THIS BULLET AFTER LAUNCH)
- No implicit state machines: when a feature has more than two modes,
  model it as one explicit state value (discriminated union or reducer)
  with named transitions, instead of several booleans spread across files.

## Workflow

- `clove new <branch> --json` creates a warmed worktree.
  Run `clove guide` for the command reference. `.clove.toml` warms Go,
  e2e, Gradle and web dependencies. The ticket driver uses Clove for its
  custom-path worktrees on managed macOS checkouts.

- Branches: `ticket/<issue-number>` with an issue; `feature/<name>` or `bug/<name>` otherwise.
- PRs: use `.github/pull_request_template.md`.
