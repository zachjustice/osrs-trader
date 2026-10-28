# Agent guide

`flip` is an OSRS Grand Exchange Web App and RuneLite Plugin. It helps an
operator choose manual passive offers; it does not automate play. Command-line
tools support internal research and operations (ADR 0019).

## Where to look

- Domain language: [`docs/agents/domain.md`](docs/agents/domain.md).
- Scoring, filtering, allocation, replay: [`docs/model.md`](docs/model.md) and
  [`docs/adr/`](docs/adr/).
- Packages, storage, configuration, web routes and policies, test seams:
  [`docs/architecture.md`](docs/architecture.md)
- One package's invariants: its package doc comment
- One route's request and response: Swagger under `internal/tradelog/web/docs/`, then the handler file
- Frontend UI, routing, forms, data access, styling and verification: [`web/AGENTS.md`](web/AGENTS.md).
- e2e harness and manual QA: [`e2e/README.md`](e2e/README.md)
- Production (live Stripe, real Accounts): https://flip.zachjustice.dev, set up per
  [`docs/deployment.md`](docs/deployment.md). Nothing serves flip locally; see Manual QA.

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
- **Package doc comments** record invariants and intentional divergences.
- **Comments explain why over what** the code is as it is, for a reader who never saw
  the PR; the case for a change belongs in the PR body. Avoid caveats, historical
  references, and accruing a review trail via code comments and documentation.
- **Documentation guidelines**: Documentation should describe "why" over "what",
  critical information not found elsewhere, or high level guidance that saves
  agents tokens.
- **Avoid tautological tests**: prefer tests that exercise logic and edge cases
  and avoid tests that write the code twice. For example: asserting constants exist,
  config values exist, or the text in a SQL query.
- **Contracts:** frozen numeric fixtures, the Plugin DTO goldens, and the
  authorize page fixtures change only deliberately (regenerate with `-update`).
  CLI output or filter changes need e2e coverage; API changes need regenerated
  Swagger (`go generate ./cmd/flip`).
- **Manual QA** runs the production path via `cd e2e && go run ./tools/qa`;
  `flip web` has no test mode.
- macOS sed -i needs an argument after -i

## OSRS and Runelite Basics

An Old-School Runescape (OSRS) player can only sign into their account on one device at a time. Users
can play on mobile or desktop but only the RuneLite desktop client supports plugins. Users must logout
from one session before logging in again which usually takes at least 30 seconds given the screens
the user must click through. The game, not `flip`, sets Grand Exchange Slots:
free-to-play Characters have 3, and member Characters have 8 even on free-to-play
worlds. World type restricts eligible items, not a member Character's Slots.
`flip` reads the game state to plan advice; it cannot change GE Slots.

## Workflow

- Issues: before creating or updating tickets read [`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md)
  or GitHub native relationships and scheduling.
- Labels: [`triage-labels.md`](docs/agents/triage-labels.md).
- Plans: work to do goes in an issue, a lasting decision in an ADR, and lasting
  how-it-works knowledge in `docs/`. Agent handoffs and drafts go in `.scratch/`
  (gitignored). There is no `plans/` directory.
- Branch naming convention: `ticket/<issue-number>` if there's a github issue or `<feature|bug>/<descriptive-name>` otherwise
- PR template: .github/pull_request_template.md
- Ticket automation: The script `ticket-afk.sh` will use native github dependency edges and parent relationships to determine
  the order of tickets to work. If those are not set correctly, the script will break and features will be missed or wrong.

Branch protection on main is applied by hand, requires status checks, and requires no approvals because every PR shares one author.
