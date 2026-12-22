# Quality Flipping Algorithm (QFA)

QFA is an OSRS Grand Exchange Web App and RuneLite Plugin. It produces
recommendations for manual offers; it does not automate play. These are the
player interfaces; command-line tools support internal research and operations.

**$1 a month or 100 free recommendations a week.** One OSRS Character can use the free plan. Only recommendations you act on by placing a suggested buy count. Browsing and skipping are free. Paid membership replaces the free slot with unlimited recommendations for one Character. Each additional $1 a month adds two Characters, up to seven. Annual billing costs $10 per $1 monthly unit.

## Documentation

- [Repository cutover](docs/rebrand.md) and [RuneLite submission](runelite-plugin/hub/README.md).

- [Agent guide](AGENTS.md): repository conventions, development commands, and
  verification expectations.
- [Contributing](CONTRIBUTING.md): how to land a change — verification, the
  contracts a change owes, and pull-request expectations.
- [Context map](CONTEXT-MAP.md): domain boundaries and their relationships.
- [Market-intelligence glossary](CONTEXT.md): the core domain language.
- [QFA model](docs/model.md): market data, evaluation, allocation, and
  feedback behavior.
- [Architecture](docs/architecture.md): packages, storage, configuration, and
  interfaces.
- [Architecture decisions](docs/adr/): durable design decisions.
- [Manual Account administration](docs/account-administration.md): exact host
  commands for Account access, audit inspection and occasional cleanup.
- [Journal backup](docs/journal-backup.md): taking encrypted journal backups and publishing them off-host
  and keeping the identity that reads them.
- [Web UI](web/README.md): frontend-specific development notes.

## Local development worktrees

Local development worktrees use [Clove](https://clove.fast/). Install with
`brew install pierre-borckmans/tap/clove`, then run `clove init` in the
main checkout.

## Internal tools and development

Use `flip --help` and `flip <command> --help` to discover internal commands.
Personal tools require `--user`; add `--character` when the Account has several
Characters. The web server uses environment configuration.

```sh
# Build the server and internal tools.
go build -o bin/flip ./cmd/flip

# List the accounts on this journal, to get the id every personal command
# needs. `journal.db` is shared and every personal row has an owner, so any
# command that reads or writes one takes an explicit --user.
bin/flip accounts list

# Inspect one item's evaluation. The RuneLite companion displays live recommendations.
bin/flip explain "Nature rune" --user "$USER_ID"

# Collect market history and inspect its coverage. Market-only work has no owner.
bin/flip collect
bin/flip collect --status

# Replay the model against market data, or grade recorded suggestions.
bin/flip backtest --source db
bin/flip backtest compare --manifest comparison.json
bin/flip grade --user "$USER_ID"

# Audit fill-model capture rates using recorded offers and market coverage.
bin/flip calibrate-fill --user "$USER_ID"

# Before comparing strategies, summarize the market coverage and journal
# records a comparison would use, with a checksum of each input. Supply completed,
# self-contained SQLite backups and keep them stable throughout the run. Upgrade
# an older journal working copy before archiving and hashing it.
bin/flip data-summary --market-db research/market.db --journal-db research/journal.db --user "$USER_ID"

# Investigate one collected item, or find strong items the shortlist missed.
# Both read one account's shortlist history, so both need that account.
go run ./cmd/profile -user "$USER_ID" "Nature rune"
go run ./cmd/misses -user "$USER_ID"

# Build, develop, lint, or preview the web frontend. `flip web` serves the
# built data-free login/account/trading shells under their explicit route
# policies; build web/dist before compiling or exercising those pages.
# Configure the server with FLIP_WEB_* environment variables (see
# internal/tradelog/web.LoadSecurityConfig).
(cd web && npm install && npm run build)
(cd web && npm run dev)
(cd web && npm run lint)
(cd web && npm run preview)

# Local HTTPS + RuneLite JVM trust setup: docs/local-https-runelite.md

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

### Resuming a backtest comparison

Opt in to durable progress for a long comparison by giving it a dedicated
checkpoint directory:

```sh
bin/flip backtest compare --manifest comparison.json --json \
  --checkpoint-dir research/compare-progress --export-dir research/compare-results
```

After an interruption, repeat the command with the same manifest, configuration,
market history, mapping and exact binary. Use a frozen copy of market.db.
All replays in a process share the same pinned mapping snapshot. Resuming
checks the current mapping and its order against the checkpoint pins.
The checkpoint checks the resolved manifest, input pins, executable digest,
format version and whether arm exports were requested. An incompatible or
corrupt checkpoint fails with an explanation. Start with a new directory if
the original inputs or binary cannot be restored.

Progress appears on stderr as each arm replay is saved or reused, including
stress scenarios, reset blocks and item-exclusion reruns. Completed replays
are committed atomically. An interrupted replay runs again. Only one comparison
may use a checkpoint directory at a time. The JSON report is printed after
the complete comparison, and requested exports are published to a separate
missing or empty directory. If exports were already published, choose a new
export directory to reproduce them from the completed checkpoint.

A checkpoint is retained after success or failure. Once the final results are
verified and no comparison is using it, delete the dedicated checkpoint directory
to reclaim its disk space. A crash may leave temporary checkpoint or export
staging files, which can be removed when no comparison is running. A missing
checkpoint header in a nonempty directory is refused. Runs without
`--checkpoint-dir` retain the usual behavior.

### Reusing arm replays across comparisons

Comparisons that share an arm, such as two variants measured against the
same control, can share its replays. Opt in by giving each comparison the
same reuse directory:

```sh
bin/flip backtest compare --manifest variant-a.json --json --reuse-dir research/arm-replays
bin/flip backtest compare --manifest variant-b.json --json --reuse-dir research/arm-replays
```

Each arm replay is stored under a key of all its effective inputs. These are
the executable digest, code version, the market.db schema and input digest,
the mapping and its order, the Tax rules and prediction assumptions, the replay
kind and top-N cut, the arm's profile, the resolved clock and execution, the
starting resources, and any temporal block boundaries, embargo, excluded item
and export evidence. Arm names, seeds and the other arm are not inputs. A
concentration replay is shared only when both comparisons exclude the same
item. Paired differences, concentration selection and bootstrap intervals
are always recomputed. Manifest pins are checked before any reuse, and
admission pins and pairing checks also apply to reused replays.

Stderr reports each replay as `reuse: hit`, `reuse: miss` with the reason, or
`reuse: saved`, with the artifact's file name. It closes with the number of
replays reused, computed and restored from checkpoints, the time spent replaying
and the elapsed time. A checkpoint restore can seed a missing artifact without
counting as a computation or a reuse hit.
Each artifact is JSON, and its `data.inputs` records the key, for example
`jq .data.inputs research/arm-replays/<file>.json`. An incomplete, corrupt or
mismatched artifact is a miss, and the new replay replaces it.

Delete one artifact to replay its arm next time, or delete the whole directory
when no comparison is using it. A crash may leave `.partial-*` files, which can
be removed when no comparison is running. The directory must hold only reuse
artifacts. Without `reuse.json`, only an empty directory or one containing
incomplete marker writes can be initialized. Keep it separate from
`--checkpoint-dir` and `--export-dir`; it can be combined with both.
