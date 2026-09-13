# flip-research

`flip` is an OSRS Grand Exchange research CLI and RuneLite companion. It
produces recommendations for manual offers; it does not automate play.

## Documentation

- [Agent guide](AGENTS.md): repository conventions, development commands, and
  verification expectations.
- [Contributing](CONTRIBUTING.md): how to land a change — verification, the
  contracts a change owes, and pull-request expectations.
- [Context map](CONTEXT-MAP.md): domain boundaries and their relationships.
- [Market-intelligence glossary](CONTEXT.md): the core domain language.
- [Flip model](docs/model.md): market data, evaluation, allocation, and
  feedback behavior.
- [Architecture](docs/architecture.md): packages, storage, configuration, and
  interfaces.
- [Architecture decisions](docs/adr/): durable design decisions.
- [Web UI](web/README.md): frontend-specific development notes.

Use `flip --help` and `flip <command> --help` to discover the CLI.

## Common commands

```sh
# Build the CLI.
go build -o bin/flip ./cmd/flip

# Get recommendations, or inspect one item's evaluation.
bin/flip run
bin/flip run -c config.yaml
bin/flip explain "Nature rune"

# Collect market history and inspect its coverage.
bin/flip collect
bin/flip collect --status

# Replay the model against market data, or grade recorded suggestions.
bin/flip backtest --source db
bin/flip grade

# Audit fill-model capture rates using recorded offers and market coverage.
bin/flip calibrate-fill

# Investigate one collected item, or find strong items the shortlist missed.
go run ./cmd/profile "Nature rune"
go run ./cmd/misses

# Create this journal's one initial administrator (setup, run once).
printf '%s' "$PASSWORD" | bin/flip accounts bootstrap \
    --email operator@example.com --display-name Operator --password-stdin

# Preview ownership conversion of an isolated version-7 journal. This reads
# the source without creating the backup, report, or SQLite sidecar files.
bin/flip accounts migrate-owner --user "$USER_ID" \
    --backup /private/recovery/journal-before-owner.db --dry-run

# Build, develop, lint, or preview the web trade log.
(cd web && npm install && npm run build)
(cd web && npm run dev)
(cd web && npm run lint)
(cd web && npm run preview)
bin/flip web

# Verify Go changes.
go test ./internal/...
go test ./...                    # full root-module suite, including cmd tests
go vet ./...
(cd e2e && go test ./...)
(cd e2e && FLIP_BIN=$PWD/../bin/flip go test ./...)

# Regenerate the checked-in web API specification after API annotation changes.
go generate ./cmd/flip

# Refresh e2e market fixtures from the live Wiki API; rewrites test data.
(cd e2e && go run ./tools/capture)
```

If migration preflight reports blockers, export the named table/key rows and
repair an isolated copy. Rerun the dry-run against that copy until it is ready,
then repeat it against the protected source. The converter does not drop,
merge, or repair personal records automatically. A legacy key containing text
that is unsafe to print is shown as a `sha256:` reference; export that table on
the isolated copy and match the key's SHA-256 digest locally.
