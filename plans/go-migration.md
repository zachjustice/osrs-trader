# Go migration — working contract

Read this before you touch a Go file in this worktree. It is the shared brief
every migration agent works from.

## What we are doing

We port the `flip` CLI and its web API from Python (`flip/`) to Go. The Python
code stays in the tree during the port and is the **reference implementation**.
When Go and Python disagree, Python is right unless a docstring says otherwise.

The acceptance gate already exists: `conformance/`. It is a separate Go module
that execs a `flip` binary and speaks HTTP to a real `flip web` subprocess. It
never imports the implementation, so it grades Python and Go the same way.

```sh
cd conformance
FLIP_BIN=<repo>/bin/flip go test ./...     # grade the Go port
go test ./...                              # grade Python (the baseline)
```

The parity bar is **ordering + tolerance**, not byte-equality. Item IDs and
their order must match exactly. Floats must match within an epsilon, because
Go's quantile and slope math will legitimately differ in the last bits.

## Layout

The root is now a Go module, `github.com/zachjustice/osrs-trader`.

| Go package | Ports |
|---|---|
| `cmd/flip` | `flip/cli.py` (cobra commands) |
| `internal/clock` | `flip/clock.py` |
| `internal/taxes` | `flip/tax.py` |
| `internal/config` | `flip/config.py` |
| `internal/wiki` | `flip/api.py` |
| `internal/series` | `flip/series.py` |
| `internal/estimators` | `flip/estimators.py` |
| `internal/evaluate` | `flip/evaluate.py` |
| `internal/store` | `flip/store.py` |
| `internal/journal` | `flip/journal.py` |
| `internal/grade` | `flip/grade.py` |
| `internal/backtest` | `flip/backtest.py` |
| `internal/tradelog/offers` | `flip/tradelog/offers.py` |
| `internal/tradelog/matching` | `flip/tradelog/matching.py` |
| `internal/tradelog/web` | `flip/tradelog/web.py` |

`flip/notify.py` and `flip migrate-journal` are **out of scope** — neither is in
the conformance contract.

Build with `go build -o bin/flip ./cmd/flip`. Do not run plain `go build ./...`
at the repo root: the binary would be named `flip`, which collides with the
`flip/` Python package directory. Use `go vet ./...` to typecheck everything.

## Dependencies are pinned. Do not add more.

`go.mod` carries exactly three direct dependencies:

- `modernc.org/sqlite` — pure-Go SQLite, no cgo. Driver name is `"sqlite"`.
- `gopkg.in/yaml.v3` — config parsing.
- `github.com/spf13/cobra` — the CLI, standing in for Python's typer.

Everything else is the standard library. Notably: `net/http` for the web server
(no framework), and hand-written numerics (no third-party math package).

**Do not run `go get` or `go mod tidy`.** Several agents work in this module at
once and would race on `go.mod`/`go.sum`. If you genuinely need a dependency,
stop and report it instead of adding it.

## How to port a module

1. **Read the Python module's docstring first.** In this codebase they carry
   real design rationale — which divergences from a prior implementation are
   intentional, which invariants a table must uphold. They are not boilerplate.
   Carry that rationale into the Go doc comment. Do not restate it as a
   translation note; write it as the Go package's own reasoning.

2. **Port the code, not the idioms.** Write Go that reads like Go. Return
   `error` instead of raising. Use exported structs where Python used
   dataclasses. Do not build a numpy emulation layer — a Python vectorised
   expression over a dense array is usually a plain Go loop over a `[]float64`.

3. **Pin behaviour with a parity fixture.** This is the important step and the
   main defence against a silent numeric drift. For each non-trivial function:
   run the *Python* function over a set of inputs, capture its outputs as JSON
   into `testdata/`, and write a table-driven Go test that reads that JSON and
   asserts the Go function agrees. Generate the fixture with a short script:

   ```sh
   uv run python -c '
   import json
   from flip.series import ...
   print(json.dumps(...))
   ' > internal/series/testdata/hampel_parity.json
   ```

   Commit the generator script alongside the fixture (a `gen_fixtures.py` in
   the package's `testdata/`) so the fixture can be regenerated and reviewed.
   A fixture with no generator is a magic number.

   Compare floats with a tolerance, not `==`. Use a relative epsilon of `1e-9`
   for pure arithmetic and `1e-6` where a quantile or a slope is involved.

4. **NaN is load-bearing.** `flip/series.py` uses `NaN` to mean "this bucket had
   no trades". Go has `math.NaN()` and `math.IsNaN()`; use them the same way.
   Remember `NaN != NaN`, so a Go test comparing two series must special-case
   it. Do not substitute a sentinel like `-1` or a `*float64` — the dense-grid
   index arithmetic depends on the array staying a plain `[]float64`.

5. **Sorting is a portability hazard.** Python's `sorted`/`list.sort` is
   **stable**. Go's `sort.Slice` is **not**. Anywhere the Python sorts and then
   truncates — the `MAX_PREFILTER_ITEMS = 200` cut in `evaluate.py` fires on
   every production run — use `sort.SliceStable`, or add an explicit tie-break
   on item ID. Ties at a truncation boundary change which items survive, and
   the conformance suite compares item IDs exactly.

6. **Integer division and rounding differ.** Python's `//` floors toward
   negative infinity; Go's `/` on ints truncates toward zero. They disagree on
   negatives. Python's `round()` is banker's rounding (half to even); Go's
   `math.Round` is half away from zero. `flip/tax.py` floors per unit — get this
   exactly right, the conformance suite has three tests aimed at it.

## The three seams

These exist only so the conformance suite can run hermetically. The Go port
must honour all three, with identical semantics.

- **`FLIP_API_BASE`** — overrides the wiki API base URL. Read it in
  `internal/wiki`.
- **`FLIP_NOW`** — freezes the clock. `internal/clock.Now()` returns this unix
  timestamp (float seconds) when the variable is set. Every module must read
  the clock through this package. A stray `time.Now()` outside
  `internal/clock` is a bug, and it will make a test flake rather than fail.
- **`--json`** — on `run`, `explain`, `grade`, and `collect --status`. Emits the
  machine-readable form of everything the prose prints.

They are environment- and flag-level on purpose. They are **not** config keys,
because the operator config surface is closed (see "Config surface" in the root
`CLAUDE.md`). Do not add a knob.

## Output the suite actually reads

Most assertions run against `--json`, so you do not have to reproduce Python's
Rich tables character for character. A handful of plain lines *are* asserted as
substrings, for example:

```
Prefilter: 52 items → 5
```

Before you finish a command, grep `conformance/` for the assertions that target
it and make those exact strings come out right:

```sh
grep -rn "Stdout\|Contains" conformance/cli_<yourcommand>_test.go
```

That grep is the specification. Prefer it over guessing from the Python.

## Rules for every agent

- Only edit files inside the Go packages you were assigned, plus their
  `testdata/`. Do not edit `flip/`, `tests/`, `conformance/`, `runelite-plugin/`,
  or `web/`.
- Do not run a git command that changes state — no `commit`, `add`, `checkout`,
  `stash`, `reset`, `clean`. Read-only git is fine.
- Run `gofmt -l <your packages>` and fix anything it lists. Note that `gofmt -l`
  **exits 0 even when it prints filenames**, so never chain it with `&&` and
  trust the exit code. Read the output.
- Run `go vet ./...` before you report done. A package that does not compile
  blocks every other agent in the module.
- Report what you could not do. A gap you name is cheap; a gap you paper over
  costs a debugging session later.

## Status: the port is complete and passing

All 14 packages are ported. Against `bin/flip`, `conformance/` reports **65
passed, 2 skipped, 0 failed** — the same two skips the Python produces
(`TestServeSPA` needs a built `web/dist`; `TestQuote503WithoutConfig` is
unreachable through the real CLI). Verified hermetic under a dead proxy, and
stable across three consecutive suite runs.

The suite takes 37s against the Go binary and 4m28s against Python.

### What the parity fixtures actually caught

Worth knowing, because it tells you where to look first when something drifts:

- A Go schema string that had dropped the inline SQL comments Python's DDL
  carries. `sqlite_master.sql` preserves them verbatim, so the schema dumps
  disagreed.
- Rounding: `math.Round` where `math.RoundToEven` was needed. Python's `round()`
  is banker's rounding and the window-length arithmetic lands on `.5`.
- Every agent that ran the "break a constant, confirm the test fails, revert"
  check found its fixtures were load-bearing. One found the opposite and said
  so — see the sort caveat below. Keep doing that check.

### Known debt

**`internal/tradelog/offers` opens `journal.db` twice.** It calls
`journal.Open` to apply the schema, closes it, then opens its own `*sql.DB` for
queries, because `internal/journal` does not export its handle. Two pools on one
file is survivable — WAL lets readers through and `_busy_timeout=5000` makes
writers wait rather than fail — but it is not the shape you would design. The
fix is an exported accessor on `internal/journal` and a shared handle.

**The 200-item truncation test proves less than it looks like it does.**
`Prefilter` correctly uses `sort.SliceStable`. But the fixture cannot
demonstrate `sort.Slice` diverging from it, because Go's pdqsort detects an
all-equal-key input and no-ops. The test does catch the realistic regression (a
tie-break added on item ID), so the invariant is guarded — but it would not
catch someone swapping the stable sort for an unstable one.

**`internal/wiki`'s tests take ~9s** on real `time.Sleep` retry backoff. Making
the sleep injectable would take that to near zero.

### Deliberate divergences from Python

Each is documented in the owning package's doc comment. Collected here so they
are findable:

- **Cache files are not interchangeable.** `internal/wiki` derives its key the
  same way Python does, but the two implementations never share a cache
  directory and byte-compatibility was not a goal.
- **`backtest` reads the clock through the seam.** Python's `_run_api` calls
  raw `time.time()` rather than its own `now=` parameter. The Go port routes it
  through `internal/clock`, per the seam rule. This only matters when
  `market.db` has data.
- **`web` takes an injected `Hooks` interface.** Python's `web.py` reaches into
  `cli.py` with a function-local import to dodge a cycle. Go cannot, so
  `cmd/flip` implements `Hooks` and injects it. A nil `Hooks` is a legal
  degraded mode: a bare ledger viewer with `/api/quote` returning 503.
- **`grade.GradeSuggestion` drops the `cfg` parameter.** It is unused in the
  Python function body too.
- **`store.InsertWindow` drops `min_rows`.** Vestigial in Python; nothing read
  it.

### Out of scope

`flip migrate-journal` and `flip/notify.py` are not ported and not in the
conformance contract.
