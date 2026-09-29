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

# List the accounts on this journal, to get the id every personal command
# needs. `journal.db` is shared and every personal row has an owner, so any
# command that reads or writes one takes an explicit --user.
bin/flip accounts list

# Get recommendations, or inspect one item's evaluation.
bin/flip run --user "$USER_ID"
bin/flip run --user "$USER_ID" -c config.yaml
bin/flip run --no-journal              # browse only: touches no record, takes no owner
bin/flip explain "Nature rune"

# Collect market history and inspect its coverage. Market-only work has no
# owner, so collect, backtest and explain take none.
bin/flip collect
bin/flip collect --status

# Replay the model against market data, or grade recorded suggestions.
bin/flip backtest --source db
bin/flip grade --user "$USER_ID"

# Audit fill-model capture rates using recorded offers and market coverage.
bin/flip calibrate-fill --user "$USER_ID"

# Investigate one collected item, or find strong items the shortlist missed.
# Both read one account's shortlist history, so both need that account.
go run ./cmd/profile -user "$USER_ID" "Nature rune"
go run ./cmd/misses -user "$USER_ID"

# Create this journal's one initial administrator (setup, run once).
printf '%s' "$PASSWORD" | bin/flip accounts bootstrap \
    --email operator@example.com --display-name Operator --password-stdin

# Build, develop, lint, or preview the web frontend. `flip web` serves the
# built data-free login/account/trading shells under their explicit route
# policies; build web/dist before compiling or exercising those pages.
# Configure the server with FLIP_WEB_* environment variables (see
# internal/tradelog/web.LoadSecurityConfig).
(cd web && npm install && npm run build)
(cd web && npm run dev)
(cd web && npm run lint)
(cd web && npm run preview)

# Temporary localhost bridge for the current unauthenticated RuneLite plugin.
# Setting this variable bypasses auth, restores the legacy GET recommendation
# route and scheduler, and serves plain HTTP on 127.0.0.1:8000. Unset it to
# return to the normal HTTPS/authenticated server. FLIP_WEB_ADDR may override
# the listener, but local mode accepts numeric loopback addresses only.
FLIP_WEB_LOCAL_USER_ID="$USER_ID" bin/flip web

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
