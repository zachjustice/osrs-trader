# Contributing

`flip` is a research tool: it helps an operator choose manual offers, and it
never automates play. Changes that would automate the game are out of scope.

## Before you start

Read the [Agent guide](AGENTS.md).

[`README.md`](README.md) indexes the domain and architecture docs.

## Verify

Run what PR CI runs, for the areas you touched.

[`.github/workflows/pr-ci.yml`](.github/workflows/pr-ci.yml) is the source of
truth for the checks and their versions; it path-filters test suites for
efficiency on pull requests. A push to `main` runs every job, then deploys to
production.
Draft PRs skip the test suites and fail the aggregate PR check. Marking a PR
ready for review starts its tests, and each later push runs them again. Go
unit tests run once, under `-race` when Go sources change.

## Change Guidelines

- **CLI output, API shapes, and filter semantics** need matching e2e coverage.
- **Frozen numeric fixtures are contracts.** Regenerate one only when you have
  deliberately validated the new behavior, and say so in the PR.
- **Web API changes** need updated Swagger annotations and a regenerated spec
  (`go generate ./cmd/flip`).
- **Strategy changes** — scoring, filtering, allocation, replay — stay
  explainable through `evaluate.Evaluate` and `flip explain`.
