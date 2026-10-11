# Agent guide

`flip` is an OSRS Grand Exchange research CLI and RuneLite companion. It helps
an operator choose manual passive offers; it does not automates play.

## Where to look

- Domain language: [`CONTEXT-MAP.md`](CONTEXT-MAP.md).
- Scoring, filtering, allocation, replay: [`docs/model.md`](docs/model.md) and
  [`docs/adr/`](docs/adr/).
- Packages, storage, configuration, web routes and policies, test seams:
  [`docs/architecture.md`](docs/architecture.md)
- One package's invariants: its package doc comment
- One route's request and response: Swagger under `internal/tradelog/web/docs/`, then the handler file
- e2e harness and manual QA: [`e2e/README.md`](e2e/README.md)

## Commands
Personal CLI commands need --user; flip web is env-configured only.

```sh
go build -o bin/flip ./cmd/flip   # avoid `go build ./...` at the root: it overwrites the `flip` directory
go vet ./...
go test ./internal/...
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...   # see e2e/README.md
```

## Gotchas

- **Owner comes from the Principal.** Personal handlers read through
  `journalForPrincipal`; HTTP input never selects an owner. Lift a route-registry
  denial by adding a real check plus a caller-bound handler.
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
- **Package doc comments** record invariants and intentional divergences.
- **Comments explain why** the code is as it is, for a reader who never saw
  the PR; the case for a change belongs in the PR body.
- **Avoid tautological tests**: prefer tests that exercise logic and edge cases
  and avoid tests that write the code twice. For example: asserting constants exist,
  config values exist, or the text in a SQL query.
- **Contracts:** frozen numeric fixtures, the Plugin DTO goldens, and the
  authorize page fixtures change only deliberately (regenerate with `-update`).
  CLI output or filter changes need e2e coverage; API changes need regenerated
  Swagger (`go generate ./cmd/flip`).
- **Manual QA** runs the production path via `cd e2e && go run ./tools/qa`;
  `flip web` has no test mode.

## Workflow

Issues: GitHub, see [`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md) and [`triage-labels.md`](docs/agents/triage-labels.md).
Branch naming convention: `ticket/<issue-number>` if there's a github issue or `<feature|bug>/<descriptive-name>`
PR template: .github/pull_request_template.md

Branch protection on main is applied by hand, requires status checks, and requires no approvals because every PR shares one author.
