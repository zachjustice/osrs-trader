# Agent guide

`flip` is an OSRS Grand Exchange web app and RuneLite plugin for manual passive
offers; it does not automate play. CLI tools serve internal research and
operations (ADR 0019).

## Where to look

- Domain language and OSRS constraints: [`docs/agents/domain.md`](docs/agents/domain.md).
- Scoring, filtering, allocation, replay: [`docs/model.md`](docs/model.md) and
  [`docs/adr/`](docs/adr/).
- Packages, storage, configuration, routes, policies and test seams:
  [`docs/architecture.md`](docs/architecture.md).
- Package invariants: package doc comments.
- API contracts: Swagger under `internal/tradelog/web/docs/`, then the handler.
- Frontend work: [`web/AGENTS.md`](web/AGENTS.md).
- RuneLite plugin work: [`runelite-plugin/AGENTS.md`](runelite-plugin/AGENTS.md).
- e2e and manual QA: [`e2e/README.md`](e2e/README.md).
- Deployment: [`docs/deployment.md`](docs/deployment.md).
- Ticket creation, updates, labels, relationships and scheduling:
  [`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md); read before changing tickets.

## Commands
Personal CLI commands need `--user`; `flip web` is env-configured only.

```sh
go build -o bin/flip ./cmd/flip   # avoid `go build ./...` at the root: it overwrites the `flip` directory
go vet ./...
go test ./internal/...
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...   # see e2e/README.md
```

## Gotchas

- **Owner comes from the Principal.** Personal handlers read through
  `journalForPrincipal`; Portfolio handlers resolve the path's Character inside
  that Account before any Portfolio read or write. Unknown and foreign
  Characters answer the same not-found. Lift a route-registry denial by adding
  a real check plus a caller-bound handler.
- **Personal SQL lives only in `internal/journal`**, reached via
  `journal.ForUser`; `market.db` is an ownerless cache. Timestamps are `_ms`
  columns; `consumers_test.go` enforces both.
- **Schema change:** bump `journal.SchemaVersion`, add an upgrade step, run
  `go test ./internal/journal -run TestSchemaGolden -update`, keep the previous
  golden (ADR 0011).
- **Recommendation ids are opaque**, never times.
- **Operator config** is fixed at `config.OperatorKeys`; `RemovedKeys` fail
  loudly. Strategy constants live in their owning packages.
- **Model changes stay auditable** through `evaluate.Evaluate` and `flip explain`.
- **Comments and docs** explain rationale and non-obvious constraints; PR bodies
  hold change history. Package docs record invariants and intentional divergences.
- **Tests** exercise behavior and edge cases, not constants, SQL text or docs.
- **Contracts:** frozen numeric fixtures, the Plugin DTO goldens, and the
  authorize page fixtures change only deliberately (regenerate with `-update`).
  CLI output or filter changes need e2e coverage; API changes need regenerated
  Swagger (`go generate ./cmd/flip`).
- **Merging to `main` deploys to production** (live Stripe, real Accounts) once
  CI passes, including unattended merges by `ticket-afk.sh`
  ([`docs/deployment.md`](docs/deployment.md#pushed-deploys)).
- **Production load tests.** The maintainer is currently the only user.
  Run authorized load tests on demand unless the maintainer specifies a time.
- **Manual QA:** `cd e2e && go run ./tools/qa` starts a disposable local
  deployment with the production configuration; `flip web` has no test mode.
  https://flip.zachjustice.dev is production (live Stripe, real Accounts).

## Workflow

- Branches: `ticket/<issue-number>` with an issue; `feature/<name>` or `bug/<name>` otherwise.
- PRs: use `.github/pull_request_template.md`.
