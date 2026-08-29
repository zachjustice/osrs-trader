# Swagger documentation contract

`flip web` serves the OpenAPI 2.0 document at `/swagger/doc.json` and the
Swagger UI at `/swagger/index.html`. The checked-in files under
`internal/tradelog/web/docs/` are generated artifacts, not an independent API
definition:

- `docs.go` embeds the document registered by the running server.
- `swagger.json` is the machine-readable checked-in copy.
- `swagger.yaml` is the human-readable checked-in copy.

The generation entry point is the directive in `cmd/flip/main.go`:

```sh
go generate ./cmd/flip
```

It requires the `swag` CLI matching the module dependency. If the executable
is not installed, an equivalent reproducible check is:

```sh
GOCACHE=/private/tmp/osrs-trader-gocache \
  go run github.com/swaggo/swag/cmd/swag@v1.16.6 \
  init -g cmd/flip/main.go -d . --parseInternal \
  -o /private/tmp/osrs-trader-swagger-check \
  --exclude web,e2e,runelite-plugin,plans
```

Generate into a temporary directory when the worktree contains uncommitted
documentation changes. The web package test validates JSON syntax, YAML
syntax, and parity between `docs.go` and `swagger.json`; it does not replace a
review of endpoint annotations when an HTTP contract changes.
