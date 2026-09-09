# Go migration — outstanding work

The Go port is complete and on `main`. It passes `conformance/` (65 passed, 2
skipped) and is ~7x faster than the Python it replaces. `plans/go-migration.md`
is the migration's working contract and still describes how the port is built.

This file is the punch list left over. Read section 1 first: it is
time-sensitive against the removal of `flip/`.

Nothing here is a known-wrong behaviour. Everything here is either a decision
that the Python removal forces, or a test that guards less than it looks like it
guards.

> Written at the end of the migration session, before the Python removal
> landed. Verify current state before acting — some of this may already be done.

---

## 1. Decisions the Python removal forces

These stop being cheap once `flip/` is gone. Handle them in the same change that
deletes it, or immediately after.

### 1.1 Every parity fixture becomes unregenerable

Each Go package pins its numerics against JSON captured from the Python, and
each carries the generator that produced it:

```
internal/series/testdata/gen_fixtures.py
internal/estimators/testdata/gen_fixtures.py
internal/evaluate/testdata/gen_fixtures.py
internal/taxes/testdata/gen_fixtures.py
internal/config/testdata/gen_fixtures.py
internal/store/testdata/gen_fixtures.py
internal/journal/testdata/gen_fixtures.py
internal/grade/testdata/gen_fixtures.py
internal/backtest/testdata/gen_fixtures.py
internal/tradelog/offers/testdata/gen_fixtures.py
internal/tradelog/matching/testdata/gen_fixtures.py
```

Every one of them does `from flip.<module> import ...`. Delete `flip/` and they
all break. The fixtures themselves keep working — the Go tests read JSON, not
Python — so **nothing goes red**. That is the hazard: the loss is silent, and it
is only discovered later by someone who needs to regenerate.

Note what is actually lost. The fixtures stop being *derived from a reference
implementation* and become *frozen expected values*. That is a real demotion. A
frozen value cannot tell you whether a future Go change is a fix or a
regression; it can only tell you the number moved.

Pick one, deliberately:

- **(a) Record the resurrection point.** Keep the generators, and put the exact
  commit SHA of the last tree containing `flip/` at the top of each one, plus a
  line in `plans/go-migration.md`. Regenerating then means
  `git worktree add <tmp> <sha>` and running the script there. Cheapest option,
  keeps the capability, costs one comment per file. **Recommended.**
- **(b) Freeze and say so.** Delete the generators and add a header to each
  fixture stating it is a frozen contract, not a derived value, with the SHA it
  came from. Honest, cheaper to maintain, but you can never regenerate.
- **(c) Tag it.** `git tag python-reference <sha>` and reference the tag. Same as
  (a) but harder to delete by accident.

Whichever you pick, the SHA has to be recorded somewhere durable. A generator
that imports a module nobody can find is worse than no generator.

### 1.2 `conformance/` loses its baseline mode

The suite grades whichever binary `FLIP_BIN` names, defaulting to
`uv run --project <root> flip` — the Python. That default is what made it a
*cross-language* contract.

After the removal, `cd conformance && go test ./...` with no `FLIP_BIN` breaks.

Change the default in `conformance/harness/cli.go` to the Go binary
(`<repo>/bin/flip`), and make it fail with a clear message if that binary is
absent — "run `go build -o bin/flip ./cmd/flip` first" beats a confusing exec
error. Then update the "Two test suites, two jobs" and "Two implementations, one
contract" sections of the root `CLAUDE.md`, which both currently describe a
world with two live implementations.

Keep the suite black-box. It execs a binary and speaks HTTP, and that is still
worth having with one implementation — it is what lets you rewrite internals
freely. Do not be tempted to "simplify" it into importing the Go packages
directly; that would throw away the property the whole suite exists for.

### 1.3 `tests/` dies with the Python, and it covered more than conformance does

The Python white-box suite is 445 tests. `conformance/` is 67. They do not
overlap much by design — `tests/` monkeypatches internals, `conformance/` drives
a binary.

Before deleting, work out what `tests/` covered that neither `conformance/` nor
the Go unit tests do, and port the gaps. Two specific things:

- **The frozen-baseline parity tests.** 46 tests in `tests/test_evaluate.py`, 9
  in `tests/test_journal.py`, 8 in `tests/test_parity.py` and 2 in
  `tests/test_store_derived.py` skip unless `data/snapshots/rewrite-baseline.db`
  is present (gitignored, ~97MB, lives only in the main checkout). That is 65
  tests a casual `uv run pytest` never even runs. Decide whether that snapshot
  should become a Go fixture, or whether the baseline it pins is now obsolete.
- **`tests/test_web_live_shortlist.py`** and friends drive the server through
  `fastapi.testclient`. The Go equivalent (`internal/tradelog/web/web_test.go`)
  uses `httptest` and covers every endpoint, but was written against the
  conformance contract rather than against those tests. Diff the two lists.

Do this *before* the delete commit. Recovering intent from a deleted test file
is much harder than reading it in place.

---

## 2. Tests that guard less than they appear to

### 2.1 The 200-item prefilter truncation

**Status (2026-09-08): complete.** Added a focused static test that reads
`prefilter.go` and rejects the exact `sort.Slice(` call syntax while allowing
`sort.SliceStable(`. The existing all-equal data test remains responsible for
survivor order and the `MaxPrefilterItems` boundary. Verified with
`go test ./internal/evaluate -count=1`, `go test ./internal/... -count=1`,
`go vet ./...`, and `go build -buildvcs=false -o bin/flip ./cmd/flip`.

`evaluate.Prefilter` sorts by edge flow and truncates at
`MaxPrefilterItems = 200`. Python's sort is stable, Go's `sort.Slice` is not, and
ties at the truncation boundary change which items survive — which the
conformance suite compares exactly. This fires on every production run.

The code is correct: `Prefilter` uses `sort.SliceStable`.

The test is weaker than it looks. `internal/evaluate/prefilter_test.go` cannot
demonstrate `sort.Slice` diverging from `sort.SliceStable` on the fixture,
because Go's pdqsort detects an all-equal-key input and no-ops. It catches the
realistic regression — someone adding a tie-break on item ID — but it would not
catch someone swapping the stable sort for an unstable one.

For a real guard: either a linter rule banning `sort.Slice` in that package, or
a fixture whose keys are *nearly* rather than exactly tied so pdqsort has to do
work. The second is fiddly and may be Go-version-dependent; the first is blunt
and reliable. Prefer the first.

### 2.2 Three checks are still unpinned

**Status (2026-09-08): complete.** Moved the three comparisons into small
unexported predicates and added table-driven tests at the exact boundary and
the immediately adjacent values. Each case asserts the named check result, and
each failing case asserts that check as the first rejection reason. Verified
with `go test ./internal/evaluate -count=1`, `go test ./internal/... -count=1`,
`go vet ./...`, and `go build -o bin/flip ./cmd/flip`.

Carried over from the pre-migration conformance review and never closed:
`MAX_BUCKET_VOLUME_FRAC`, `min_qty`, and `half_life` have no test asserting
their threshold. Unlike coverage (`min 0.1`), staleness (`max 60m`) and
liquidity (`min 1.0`), they emit no threshold text for a black-box test to
assert against.

Closing this needs a synthetic threshold gauntlet plus new `FakeWiki` knobs
(`SetTimeseries`, `SetMappingExtra`) in `conformance/harness/wiki.go`. It was
deliberately deferred twice. Still worth doing, and now easier: with Go unit
tests you can hit `internal/evaluate` directly instead of driving the whole
binary.

---

## 3. Structural debt

### 3.1 `internal/tradelog/offers` opens `journal.db` twice

**Status (2026-09-08): complete.** `journal.Journal` now exposes a documented
borrowed `DB` accessor and remains the sole connection-pool owner. Offer and
override stores borrow that pool and have no open/close path of their own. The
web server opens one journal at construction, shares it with handlers and live
hooks, and closes it on shutdown; one-shot command paths own one journal for
their unit of work. A focused test proves offer SQL and journal SQL run in
sequence through the same pool. Verified with `go test ./internal/... -count=1`,
`go test ./cmd/flip -count=1`, `go vet ./...`, and
`go build -o bin/flip ./cmd/flip`.

It calls `journal.Open` to apply the schema, closes it, then opens its own
`*sql.DB` for queries, because `internal/journal` does not export its handle.

Two `database/sql` pools on one SQLite file is survivable — WAL lets readers
through, and `_busy_timeout=5000` (which matches Python's
`sqlite3.connect(timeout=5.0)` default) makes writers wait rather than fail. It
is not broken. It is just not the shape you would design, and the web server
runs both pools at once.

Fix: export an accessor on `internal/journal`, have `offers` take an existing
handle, collapse to one pool. Touches `offers`' constructor signature and its
tests.

### 3.2 `internal/wiki` tests spend ~9s in real retry sleeps

`internal/wiki` retries 3 times with 1.5s and 3s sleeps, matching Python. The
failure-path tests actually sleep. That is ~9s in a package that is otherwise
instant.

Make the sleep injectable (a package-level `var sleep = time.Sleep`, overridden
in tests, is enough). Keep the production timings identical — they match the
Python and the real API is rate-limited.

### 3.3 Two paths resolve relative to the binary

Go has no `__file__`, so two places walk from `os.Executable()`:

- `internal/tradelog/web`'s `defaultWebDist` → `<binary>/../web/dist`
- `cmd/flip`'s git-SHA lookup → runs `git rev-parse HEAD` from the binary's dir

Both are correct for the documented layout (`<repo>/bin/flip`), and both match
Python's own fragility — Python resolved `web/dist` from `__file__`, which
breaks equally if the package moves. But a Go binary is far more likely to be
copied somewhere than a Python package is.

If `flip` is ever installed outside the repo, both silently degrade: `/` starts
returning 500 and the journal records `(unknown)` for the commit. Worth an
env-var override (`FLIP_WEB_DIST`) if that becomes a real deployment.

---

## 4. Decisions deferred, not debts

Flagged so nobody rediscovers them as bugs.

**`flip migrate-journal` and `flip/notify.py` were never ported.** Neither is in
the conformance contract. `migrate-journal` validates against a hardcoded
`HISTORICAL_RUNS` set and exits 0 even on `MISMATCH`, which is why it was
excluded. If either is still wanted, it needs porting *before* the Python goes —
and `migrate-journal` needs its exit-code behaviour fixed as part of that.

**Prose output is not Rich.** The Go CLI prints tab-separated text where Python
printed Rich tables. Only seven literal substrings are pinned by the suite
(`Prefilter:`, `Prefilter: 52 items → 5`, `Journaled`,
`No journaled suggestions found`, `1.00M`, `7.00M`, `999`); everything else goes
through `--json`. Deliberate scope call, not an oversight. If the human-facing
table matters, it is unimplemented, and it is cosmetic work no test will drive.

**`flip backtest --source api` drops a progress line.** Python printed
"Backtesting N items…" before the replay. `internal/backtest.Run` exposes no log
hook, and no test asserts it. Trivial to add if the silence is annoying.

**Two conformance tests skip, on both implementations.** `TestServeSPA` needs a
built `web/dist`; `TestQuote503WithoutConfig` is unreachable through the real
CLI. Neither is a Go-specific escape.

---

## 5. Suggested order

1. Section 1, all of it, in or alongside the delete commit. It is the only
   time-sensitive part.
2. §3.1 and §3.2 — small, self-contained, make the suite faster and the code
   cleaner.
3. §2.1's lint rule — cheap, guards a hazard that fires on every run.
4. §2.2 — the largest piece, and the one that most improves real coverage.
5. §3.3 and §4 as they become relevant.

## Ground rules that still apply

- `plans/go-migration.md` documents the portability hazards that actually
  produced bugs in this port. Read it before changing numerics.
- Do not add a Go dependency to avoid writing a median. Three direct
  dependencies: `modernc.org/sqlite`, `gopkg.in/yaml.v3`, `spf13/cobra`.
- The config surface is closed. Strategy values are named constants in their
  owning package, not knobs. See "Config surface" in the root `CLAUDE.md`.
- Every strategy computation stays auditable through `flip explain` — do not add
  scoring logic that bypasses the `Evaluate()` check table.
- Do not run a bare `go build ./...` at the repo root while `flip/` still
  exists; the binary name collides with the Python package directory. Use
  `go build -o bin/flip ./cmd/flip`. (Once `flip/` is gone this stops mattering,
  but the `-o` form is still the documented one.)
