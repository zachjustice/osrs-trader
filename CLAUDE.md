# Agent guide

## Orientation

`flip` is an OSRS Grand Exchange research CLI and RuneLite companion. It helps
an operator choose manual passive offers; it does not automate play. Read
[`CONTEXT-MAP.md`](CONTEXT-MAP.md) when it exists; otherwise read
[`CONTEXT.md`](CONTEXT.md) for domain language.

Before changing scoring, filtering, allocation, or replay, read
[`docs/model.md`](docs/model.md) and the relevant ADRs in [`docs/adr/`](docs/adr/).
Before changing package boundaries, storage, configuration, web integration,
or test seams, read [`docs/architecture.md`](docs/architecture.md). Historical
experiments and superseded designs are in `plans/done/`; they are evidence, not
the current contract.

## Commands

```sh
go build -o bin/flip ./cmd/flip
go test ./internal/...
go vet ./...

cd e2e && go test ./...
cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...

bin/flip accounts list
bin/flip run --user "$USER_ID"
bin/flip run --user "$USER_ID" -c config.yaml
bin/flip run --no-journal                     # browse only: touches no record
bin/flip explain "Nature rune"
bin/flip collect
bin/flip collect --status
bin/flip grade --user "$USER_ID"
bin/flip calibrate-fill --user "$USER_ID"
bin/flip backtest --source db --universe prefilter
bin/flip web --user "$USER_ID"
printf '%s' "$PASSWORD" | bin/flip accounts bootstrap \
    --email operator@example.com --display-name Operator --password-stdin
bin/flip accounts migrate-owner --user "$USER_ID" --backup "$PATH" --dry-run
bin/flip accounts migrate-owner --user "$USER_ID" --backup "$PATH"
```

Rehearse `accounts migrate-owner` only against isolated fixtures or copies,
never the operator's real journal. See [`docs/owner-migration.md`](docs/owner-migration.md).

`journal.db` is shared and every personal row has an Account owner, so any
command that reads or writes one requires an explicit `--user` (get ids from
`flip accounts list`). Market-only work -- `collect`, `backtest`, `explain`,
and `run --no-journal` -- has no owner and takes none.

Never run `go build ./...` at the repository root: it would write a `flip`
binary over the root `flip` directory. Build with `-o bin/flip` and use
`go vet ./...` for whole-repository type checking.

## Working rules

- Keep model behavior auditable through `evaluate.Evaluate` and `flip explain`.
- Treat `config.OperatorKeys` as the fixed operator configuration surface.
  Strategy constants belong in their owning packages; `RemovedKeys` must fail
  loudly rather than silently reintroducing an old knob.
- Package and file doc comments often record invariants and intentional
  divergences. Read them before editing the package.
- Preserve the `market.db` cache versus `journal.db` operator-record boundary.
  Ownership follows that same line: personal rows carry a `user_id` and are
  reachable only through `journal.ForUser`; the market cache has no owner.
- Run identity (`runs.run_id`) is an opaque database-allocated integer; never
  add arithmetic that treats an id as a time. See `docs/architecture.md` for
  the full timestamp model.
- Changes to CLI output, API shapes, or filter semantics require matching e2e
  coverage. Frozen numeric fixtures are contracts; regenerate them only from
  deliberately validated behavior.
- For web API changes, update Swagger annotations and regenerate the checked-in
  spec with `go generate ./cmd/flip` when the `swag` CLI is available.
- `web/dist` is generated and gitignored. Build the frontend when visual web
  behavior is in scope; without it, `flip web` starts but the root page fails.

## Agent skills

### Issue tracker

Issues live in GitHub Issues (zachjustice/osrs-trader), via the `gh` CLI. See
[`docs/agents/issue-tracker.md`](docs/agents/issue-tracker.md).

### Triage labels

The canonical labels are `needs-triage`, `needs-info`, `ready-for-agent`,
`ready-for-human`, and `wontfix`. See
[`docs/agents/triage-labels.md`](docs/agents/triage-labels.md).

### PR workflow

Opened PRs are reviewed, fixed, and merged by two decoupled automation
workflows rather than by an agent working the PR by hand. See
[`docs/agents/pr-workflow.md`](docs/agents/pr-workflow.md).

### Domain docs

Read `CONTEXT-MAP.md` when present to locate each context's glossary and ADRs.
Otherwise, `CONTEXT.md` is the glossary and `docs/adr/` records durable
decisions. See [`docs/agents/domain.md`](docs/agents/domain.md).
