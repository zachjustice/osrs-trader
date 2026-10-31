# e2e

Black-box acceptance suite for the `flip` server and internal tools. It execs
a `flip` binary — never a Go import — so it exercises the production process,
compiled fresh or prebuilt via `FLIP_BIN`.

It drives `flip web` as a real HTTPS process (`harness.Workdir.StartWeb`,
`e2e/harness/web.go`: a throwaway self-signed certificate, a free loopback
port, a cookie-jar client) to cover the public surface, the fail-closed
deployment-configuration checks, and the route-registry denial boundary at
the process level. Every denied route's own handler behavior -- everything
personal -- is still proven by `internal/tradelog/web`'s own httptest tests
against real SQLite, since the registry denies them before they run.

This is its own Go module, sibling to `cmd/flip`. It has one dependency,
`modernc.org/sqlite` (pure Go, no cgo). Backup tests decrypt with the standard `age` CLI,
which `harness.AgeTool` builds once from the version the root `go.mod` pins as
a tool, so they need the Go toolchain but nothing from `setup.sh`. Publishing
backups runs against `harness.StartFakeS3`, an in-process loopback bucket
that accepts only new objects, so no test reaches real storage. The full suite needs the built frontend.
The harness builds a temporary `flip` binary when `FLIP_BIN` is unset, with a
deployment layout that points its page-shell asset lookup at `web/dist`.

## Running

On a fresh checkout, prepare what the suite and `tools/qa` need (the `flip`
binary, `web/node_modules`, Playwright's Chromium browser, and the page shells)
with one command:

```sh
e2e/setup.sh                                          # idempotent
```

then:

```sh
cd e2e
go test -parallel 4 ./... -count=1                  # full suite, no test cache
go test ./... -run TestExplain -count=5             # flake check without page-navigation tests
```

The Home and Account access browser journeys drive separate `tools/qa`
compiled HTTPS deployments with Chromium. Every
`web/tests/*.production.pw.ts` file joins the default e2e suite. Each viewport
project receives its own disposable journal and mail capture, so Account
lifecycle checks can follow real emailed links without sharing send budgets.
The History journey authorizes a Plugin in its disposable deployment, detects
the Account's Primary Character, uploads offers through that Character's
compiled API, and reads the resulting History through the real page at phone,
tablet, and desktop widths. It checks loading, empty and
stale refresh states, full-set sorting with accessible desktop and phone
controls, pagination and upload invalidation, exact partial Flip details,
Back restoration, and clearing after sign-out and Account change.
The History filter journey runs the browser in a different timezone from the
Account's saved zone and checks date presets, custom dates, owned item search,
Back restoration, and late or failed reads for a changed selection. The History
isolation journey changes Account once, on the desktop project only, since one
Account change covers that contract.

The Characters journey registers an Account, checks the empty-Account RuneLite
guidance, detects a Character through an authorized Plugin and checks the list
at phone, tablet and desktop widths.

The Character connection journey has the authorized Plugin detect a second
Character and opens the confirmation page the server names in a signed-out
browser: signing in leads to the page, which links the Character as Inactive.
A second signed-out browser opens another Character's page, registers a new
Account and verifies its email; the context survives both and the page then
refuses it to that Account.

The Character actions journey confirms a second Character with the explicit
free replacement, then replaces back, chooses the Primary character, releases a
Character that RuneLite detects again without restoring it, and sees a stale
assignment preview refused after another tab took the last slot.

The purchased-slot journey seeds one slot in its disposable `tools/qa` journal
through `tools/seed-character-slot`, built by the e2e driver. It confirms an
initial assignment without a clock, then previews and confirms a named paid
slot's first switch through the compiled HTTPS site and checks the deadline on
Characters. `e2e/setup.sh` supplies the binary, page shells and Chromium used
by this journey on a fresh checkout.

The billing journey starts `cmd/fakestripe` through `tools/qa -stripe-bin`,
then drives the compiled HTTPS site through signup, verification, annual
pricing, a declined card, a pending Checkout return, and a signed payment
confirmation. `e2e/setup.sh` builds the fake binary with `flip`; the default
e2e suite starts one isolated fake for each browser viewport. The same HTTPS
journey previews an annual pack proration, keeps the existing slots usable
through a pending invoice and page reload, then confirms the added capacity.
It also previews, cancels and resumes renewal on the website. The separate
billing boundary journey gives fake Stripe a short paid period and advances
the QA clock to its exact end, checking that two linked Characters keep
access until then and the Primary returns to the free slot afterward. The
billing interval journey uses the same clock to schedule annual billing on a
monthly plan, then moves fake Stripe across the boundary and pays the renewal,
checking that capacity is kept and the annual price is applied.

The Account deletion journey (`cli_accounts_delete_test.go`) is not a browser
journey: it builds `cmd/fakestripe` itself, buys a Subscription for two
Accounts through the compiled server, then runs `flip accounts delete` and
`flip accounts deletion-ledger apply` against the stopped server's journal and
a pre-deletion copy, restarting the server between steps.

The restore-check journey (`cli_accounts_restore_check_test.go`) is not a
browser journey either: it takes a `flip journal backup` before and after a
deletion, runs `flip accounts restore-check` with throwaway `age` identities
(the pinned `go tool age-keygen`, as the backup tests use), and serves the
checked copy to prove every restored credential and the deleted Account fail.

The multi-Account lifecycle journey (`cli_accounts_lifecycle_test.go`) composes
those slices in one compiled-binary scenario with no seeded Accounts: two
registrations verified through captured mail, Plugin Connect, detection,
uploads, advice and Decisions against the fake Wiki, a device revocation, then
deletion, backups and restore-check with the service stopped. The checked copy
is served on the same origin at the same frozen clock, so a credential it
refuses would otherwise still be live.

The Plugin upgrade journey has an authorized Plugin find its second
Character inactive, then asks for a billing context with the Plugin's bearer
and opens only the returned path in a signed-out browser. Signing in restores
the purchase for that Character; a pending Checkout payment shows on the
Plugin's next advice request as a payment notice, and the confirmed payment
assigns the Character there.

The renewal grace journey runs fake Stripe's clock a week behind the QA
clock, so the declined renewal's seven-day deadline falls a minute ahead of
the server while the Browser session stays signed in. It checks the grace
notice and its portal remedy, an unchanged deadline after a Stripe retry, the
Primary character's fallback at the exact deadline, a free replacement during
the fallback, and the restored plan after the overdue invoice is paid.
`TestCompiledRenewalGraceExpiryAndRecovery` covers the same lifecycle through
the compiled server's signed webhooks and records the billing summaries the
website renders.

The capacity reduction journey uses the same compiled HTTPS deployment and fake Stripe through `tools/qa`. It names the Characters to keep, revises and clears the selection, then verifies the next paid boundary and Character access. `e2e/setup.sh` prepares every binary and browser it needs.

The Free allowance journey checks Account's billing panel and its unopened
Usage window, then has `tools/seed-usage-idea` record one served idea in the
disposable journal, since a QA deployment has no market to advise from. The
authorized Plugin's buy, repeated and filled, goes through the compiled upload,
and Account and Characters show one use and the window's reset time.

The Caddy deployment check (`deploy_caddy_test.go`) runs the shipped
`deploy/Caddyfile` under the pinned Caddy release in front of the compiled
server, on loopback ports with Caddy's internal CA. The suite downloads
nothing, so the test skips unless `FLIP_CADDY_BIN` names the binary;
`e2e/setup.sh` fetches and verifies it, and CI exports it:

```sh
export FLIP_CADDY_BIN="$(deploy/validate-caddy.sh --bin)"   # from the repository root
```

To test a specific prebuilt binary, build it at the repository root with
`go build -o bin/flip ./cmd/flip`, then run
`FLIP_BIN="$PWD/../bin/flip" go test ./... -count=1` from `e2e/`. The absolute
path matters because each test starts the binary from an isolated workdir.

In a restricted environment, Go may need writable build and module caches.
Set `GOCACHE` and `GOMODCACHE` to writable directories outside the checkout
before running `go build`, `go run`, or `go test`. For example:

```sh
mkdir -p /tmp/flip-go-build-cache /tmp/flip-go-mod-cache
export GOCACHE=/tmp/flip-go-build-cache GOMODCACHE=/tmp/flip-go-mod-cache
```

`FLIP_BIN` is split on spaces, so a multi-word command works. When it is
unset, `harness.flipBin()` does NOT run `go run ./cmd/flip` per test --
`go run <path>` resolves module context from the process's *current*
working directory even when given an absolute package path, and every test
here execs the CLI with `cwd` set to a throwaway per-test `Workdir` (that
isolation, not shared with any other test, is what makes `./config.yaml`,
`./data/*.db`, and `./.cache/` hermetic), so `go run` fails the moment cwd
leaves the module. Instead, the first call to `flipBin()` walks up from the
test binary's own working directory to find the repo root (a directory
containing a `cmd/flip` subdirectory), runs `go build -o <tempfile>
<root>/cmd/flip` once, and every test execs that same temp binary
thereafter — memoized with `sync.OnceValue` for the whole test process.

Every test gets a fresh temp CWD (`harness.NewWorkdir`), a fresh fake-wiki
`httptest.Server` (`harness.NewFakeWiki`), and (via `Workdir.Env`) the
hermeticity env: `FLIP_API_BASE` pointed at the fake wiki, `FLIP_NOW` frozen
to a specific unix timestamp, `COLUMNS=200`, `NO_COLOR=1`, `TERM=dumb`, and `HOME=<workdir>`
(an older plugin's Offer History File would resolve under `$HOME/.runelite/flipcopilot/`; no current code reads it).

`flip web` runs a market scheduler from its first moment, so
`Workdir.StartWeb` points `FLIP_API_BASE` at a closed local port
(`harness.OfflineAPIBase`) unless the test names its own: its ticks fail
fast, offline, and `POST /api/recommendations` answers 503. A test about
Recommendations passes a `FakeWiki`'s `BaseURL` and the fixture's `FLIP_NOW`
(`cli_web_recommendations_test.go`); one that counts market requests waits for
the first tick to publish before it starts counting. The scheduler ticks every
300 seconds; a test that needs a second real tick sets
`FLIP_MARKET_TICK_SECONDS` to a few seconds (`cli_web_quote_cache_test.go`
pairs it with a mutable `FLIP_NOW` to tell the ticks apart). `FakeWiki`'s
`SetTimeseriesDelay`, `TimeseriesRequests` and `PeakTimeseriesItems` observe
on-demand Quote evaluations, each of which fetches its item's timeseries. The `tools/qa` launcher
passes the developer's own `FLIP_API_BASE` through (unset means the real Wiki,
which is what makes Recommendations available in a manual session); its own
tests default it to the same closed port.

`Workdir.Env` also *removes* `FORCE_COLOR`, `CLICOLOR_FORCE`, `CLICOLOR`, and
`COLORTERM` from the inherited environment, and `Result.Stdout`/`Stderr` have
ANSI escapes stripped. Both matter: Rich checks `FORCE_COLOR` *before*
`NO_COLOR`, so a developer with it
set in their shell would otherwise get different results from one without —
and Rich styles numbers separately from surrounding words, so `700 committed`
arrives as `\x1b[1;2m700\x1b[0m\x1b[2m committed`, failing a
contiguous-substring assertion on a line that is actually correct.

### Hermeticity

No test touches the real wiki API. The suite passes with all outbound HTTP
proxied to a dead port:

```sh
ALL_PROXY=http://127.0.0.1:1 HTTPS_PROXY=http://127.0.0.1:1 \
  NO_PROXY=127.0.0.1,localhost FLIP_BIN="$PWD/../bin/flip" go test ./... -count=1
```

There is also a built-in canary: `testdata/wiki`'s trimmed `/mapping` has 52
items where the live API has ~4,650, so any leak to the real endpoint shows up
immediately as a wrong prefilter count and a blown golden.

## Layout

- `harness/` — the reusable machinery: `Workdir` (sandboxed CWD + config.yaml,
  and the old Plugin's `trades.json` path, which tests plant to prove the
  server never reads it), `FakeWiki` (httptest server serving `testdata/wiki/`, with
  fault-injection knobs), `Run`/`RunRaw`
  (subprocess exec, with and without a default owner), `SeedMarket`/
  `SeedRuns`/`SeedSuggestions`/`SeedOffers`/`SeedOverrides`/`SeedUsers`
  (direct SQLite writes matching `internal/store` and `internal/journal`'s
  DDL verbatim), `PluginOffer`/`PluginJSON`/`OfferRow`
  (fixture builders), and `ApproxEqual`/`SameOrder`/`ParseCSV` (numeric
  assertions with an epsilon rather than byte-equality, since quantile/
  estimator arithmetic can legitimately differ in the last few bits).
- Owner-aware helpers: `journal.db` is shared and every personal row has an
  Account, so `Run` appends `--user DefaultOwnerID` to an owner-scoped
  subcommand that did not name one (and seeds that account), while `RunRaw`
  passes argv through untouched — that is how a test observes what a command
  does with no owner at all. `SeedAccountRow` adds a second Account for
  cross-owner cases.
- `harness/journal_snapshot.go` contains `PersonalRowSnapshot`, which uses
  SQLite `quote()` to compare a journal's rows without converting their types.
- `harness/hermetic/` — the parts of a hermetic loopback deployment that are
  not themselves tests: a throwaway TLS certificate, a free loopback port, and
  the real ESMTP capture server `flip web` delivers Account lifecycle mail to
  (`MailServer`, whose `MailEnv` is the FLIP_MAIL_* environment that points a
  process at it), and the `flip web` process supervision itself (`StartWeb`:
  start, wait for a caller-supplied readiness probe, SIGINT-then-Kill stop).
  `harness/web.go` and `harness/smtp.go` are thin `*testing.T` adapters over
  it — `t.Fatalf` instead of an error, `t.Cleanup` instead of a `Stop` call,
  ANSI-stripped output, plus the two assertions only a test wants
  (`WaitForMessages`, `AssertNoMoreMessages`). The split exists because
  `tools/qa` stands up the same deployment with no test around it, and one
  copy of the machinery is what keeps the suite and that launcher from
  drifting apart. The one thing the two genuinely disagree about is the
  readiness probe — the suite drives a skip-verify client, the launcher one
  that trusts its session certificate and nothing else — so that is what
  `StartWeb` takes as a function rather than deciding itself.
- `testdata/wiki/` — the recorded wiki-API corpus (`tools/capture`'s
  output). `mapping.json`, `latest.json`, `1h.json`,
  `timeseries/{id}-{5m,1h}.json`, `5m/{latest,<ts>}.json`, `meta.json`
  (`captured_at`, `item_count`, `item_ids`).
- `testdata/market/five_minute.jsonl` — one JSON object per `five_minute`
  row, derived from the captured 5m timeseries. Feed it to
  `harness.LoadMarketJSONL` + `Workdir.SeedMarket` to rebuild a small
  `market.db` per test without re-hitting the network.
- `testdata/plugin/` — `trades.json` variants (`happy.json`,
  `in_flight.json`, `malformed.json`, `partial_fill.json`) in the Offer History
  File shape earlier plugin versions wrote,
  `{"trades":[{"id","name","h":{"sO":[...]}}]}`, which the one-time import reads.
- `testdata/golden/` — per-case expected shortlist/explain/grade JSON,
  baselined against a known-good `flip` binary as each `*_test.go` file is
  written. Holds `run_shortlist.json` (unseeded market.db, exercising the
  prefilter's 1h single-snapshot fallback) and `run_shortlist_seeded.json`
  (market.db pre-loaded via `SeedMarket`, exercising the store-backed
  multi-hour persistence gate a real operator actually runs under); more get
  added as cases are written.
- All `testdata/wiki/` JSON is stored **compact** (no indentation) — it is
  machine-captured and never hand-edited, and pretty-printing it cost ~1.9MB.
  `FakeWiki` serves these files as raw bytes, so formatting is invisible to
  every test; `tools/capture` writes compact so re-captures stay small.
  `testdata/plugin/` and `testdata/golden/` stay pretty-printed — those are
  hand-maintained and meant to be read.
- `tools/capture/` — the one-shot recorder (below).
- `tools/qa/` — the manual QA launcher (below).

## Operator load rehearsal

`tools/load` measures the single-server model under 25 active Accounts. It
runs outside the automated suite because its latency and memory numbers depend
on the host. Every simulated Account is a Test Account from
`flip accounts create-test` (docs/account-administration.md §6): verified,
with one granted Character slot and so Paid access, as a paying person has.
The harness signs each one in, sets its Personal preferences through
`PUT /api/preferences` (default horizon 480, no profit or margin floor, an
empty blacklist; display and notifications as they were), links two devices
per Account, and sends traffic from one active device. Both targets so load
the same operating point, whatever template or earlier run left the Account.

By default it starts a disposable `tools/qa` compiled HTTPS deployment with
the fake Wiki, provisions the Test Accounts with that deployment's binary, and
never opens the operator's journal or contacts the real Wiki:

```sh
e2e/setup.sh
cd e2e
FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -out load-rehearsal.md
```

The default run warms for 10 minutes, soaks for 30 minutes across scheduler
cycles and a journal backup, then sends the 60 Recommendation requests per
minute per Account for five minutes and measures five minutes of recovery. The
Markdown output includes the server host's CPU, memory, disk and OS, traffic,
latency, p95 and status codes per request type in each phase, the soak's
slowest 10-second window with its UTC time and request mix, memory samples
from the start of setup (setup's peak and the step it fell in are reported
beside the load peaks; the memory gates judge only samples after load begins,
and judge resident plus swapped memory, `VmRSS` plus `VmSwap` from
`/proc/<pid>/status`, so a host cannot pass them by swapping; where swapped
memory cannot be read, as on macOS, the report says so and the gates judge
resident memory alone),
scheduler completions, fake Wiki
pipeline counts, gates and any measure it could not take. Include that output
verbatim in the release rehearsal. A failed gate exits nonzero; `NOT MEASURED`
needs operator review. `-keep` retains the disposable workdir for inspection.

Latency is gated per endpoint, in the soak and again in recovery, over every
request in the phase, whatever else ran on the host at the time: someone
waiting on a request cannot tell whether a scheduler cycle, a backup or a
`flip collect` run is under way. Each gate holds its endpoint's p95 to a
budget:

| Endpoint | p95 budget |
|---|---|
| `POST /api/characters/{character}/recommendations` | 500 ms |
| `POST /api/characters/{character}/decisions` | 250 ms |
| `GET /api/characters/{character}/quote/{item}` | 250 ms |
| `GET /api/characters/{character}/last-buy/{item}` | 250 ms |
| `POST /api/characters/{character}/offer-observations` | 250 ms |
| `GET /api/characters/{character}/slots` | 250 ms |
| `GET /api/tax-config` | 250 ms |

Recommendations get more because they are the only request that scores.
Evidence and slot-change requests share `/offer-observations` and its gate;
the per-request-type table says which of them was slow. An endpoint with
fewer than 20 requests in a phase reads `NOT MEASURED` with its count. The
harness sends a Decision only once its Account has had a Recommendation with
an item; until then a planned Decision goes out as a Recommendation and is
timed as one, and the report counts those per phase. The soak's p95 during a
scheduler cycle or backup, its p95 during the backup and its slowest window
are diagnostic measures without a verdict. The resilience gates are not a
latency benchmark.

The resilience run then probes the production on-demand Quote allowance of
90 per minute with burst 30 while a second Account sends an intended Plugin
Quote. From a full bucket it sends Quotes until the first refusal, which must
carry Retry-After, waits 10 seconds, and sends until the next refusal. The
gate expects 30 admissions plus one per elapsed refill by each refusal, within
one, and reports `NOT MEASURED` when the harness took more than three refill
intervals to reach the first refusal. Probe requests stay out of the latency
profile.

Locally each Account speaks from its own loopback source address when the
host routes them (Linux does), as 25 people would; otherwise every Account
uses 127.0.0.1 and setup waits out the per-address sign-in and authorize
budgets. On macOS, `sudo ifconfig lo0 alias 127.0.0.N up` for N = 2..26 gives
distinct addresses; remove the aliases afterward. A quick check uses three
Accounts and a 20-second scheduler tick:

```sh
cd e2e
FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -smoke -out load-smoke.md
```

The smoke run checks the harness path in a few minutes. Its shortened window
may contain no fake Wiki pipeline cache miss or request during the brief
backup, so the overlap p95 can correctly be listed as not measured, and its
three Accounts may send too few requests for some endpoint gates. Use the default
run for the release result.

### At production market scale

The e2e corpus holds 52 items, so a default local cycle scores a handful of
them in a fraction of a second. `-wiki DIR` serves another corpus in
`testdata/wiki`'s layout (`meta.json`, `mapping.json`, `1h.json`,
`latest.json`, `timeseries/<id>-<timestep>.json`), and `-market-db FILE`
seeds the deployment's `market.db` with that file's last eight days of
`five_minute` history, moved forward by the whole hours the corpus is, so the
Prefilter reads production-sized history. A corpus captured at the same time
as the history's last row keeps the two aligned. Both serve only a local
run. To approximate the production host's one vCPU and memory limit, point
`-bin` at a wrapper in a directory beside `bin/`, so `web/dist` still
resolves, that runs the server with `GOMAXPROCS=1 GOMEMLIMIT=430MiB`:

```sh
mkdir -p onecpu
printf '#!/bin/sh\nGOMAXPROCS=1 GOMEMLIMIT=430MiB exec %s/bin/flip "$@"\n' "$PWD" > onecpu/flip
chmod +x onecpu/flip
cd e2e
go run ./tools/load -profile resilience -warmup 5m -bin "$PWD/../onecpu/flip" \
  -wiki /path/to/corpus -market-db /path/to/market.db -out load-scale.md
```

Run the first three commands from the repository root. Remove `onecpu/`
afterward.

On a fast multi-core Mac the wrapper alone does not reproduce the host: the
single P keeps up, and nothing swaps. To reproduce memory pressure, run the
harness in a VM shaped like the host ([below](#in-a-vm-shaped-like-the-host)).

A local backup runs at the CPU and I/O priority `deploy/systemd/flip-backup.service`
gives the host's (`nice`, and `ionice` where the host has it). The harness
refuses a unit setting it cannot reproduce. The harness's own journal holds a
few hundred kilobytes against the host's hundreds of megabytes, so its backup
lasts under a second. The report gives the p95 of requests during the backup
beside the overlap measure, which pools it with cycles. To overlap a
production-sized backup, have the `-bin`
wrapper first back up a schema-current journal of the host's size when it is
called as `journal backup`. The harness times both as one backup, run at the
unit's priority.

Every report also reads the server log's `slow request` lines, which flip
web writes for each request over 250 ms. For each endpoint in soak and
recovery it gives the number of slow requests and the p50 and p95 of their
wait for a work slot, a Recommendation's wait for a preflight slot, and their
running time, so a slow endpoint shows whether it queued or worked. A request
is placed by its arrival time in the line. Without the server log (`-url`
without `-ssh`) the section says it was not measured.

A `-url` run with `-ssh` also reads each `flip collect` run in the load window
from `flip-collect.service`'s start jobs in the host's systemd journal.
`flip-collect.timer` starts one a minute after each 5-minute window closes, at
normal priority, and it writes the `market.db` each scheduler cycle reads. The
report lists each run's start and duration, the soak's p95 and request count
during them, and how many of the slowest window's requests fell during one.
These are measures without a verdict: every endpoint gate already counts every
request, and a collector run never excuses a memory sample from the growth
gate. A local run, whose harness started `flip web` itself, and a `-url` run
without `-ssh` say the runs were not observed.

Every report, local or `-url`, lists the server log's `market pass` lines:
one per scheduler cycle, naming how long each stage took. A seeded
`market.db` has no hourly rollup yet. The first cycle builds all 168 hours,
so its Prefilter history is several times a later cycle's.

#### In a VM shaped like the host

The operator's Mac keeps one: the Lima VM `flip464`, with one vCPU, 960 MiB of
memory, a 2 GiB swap file and Go under `/usr/local/go`. Check `limactl list`.
Its workspace `~/vm464` is mounted at the same path inside the VM and holds:

- `lima.yaml`: recreate the VM with `limactl create --name=flip464 ~/vm464/lima.yaml`.
- `go.tgz`: the Linux Go that provisioning extracts. It must be at least the
  root `go.mod`'s version, because `env.sh` sets `GOTOOLCHAIN=local`.
- `env.sh`: puts Go on `PATH`, resolves modules offline from the mounted host
  cache, and keeps `TMPDIR` on disk rather than tmpfs.
- `corpus/`: a 4674-item corpus captured at the last row of `data/market.db`.
  `corpusgen/` rebuilds one from the repository's `.cache`.

`/var/tmp/market.db` on the VM's own disk is a copy of the collector's
`data/market.db`. SQLite cannot open `-market-db` from a read-only mount.
Refresh it with the corpus so the two stay aligned.

From the repository root, snapshot the commit, build it for Linux and run it:

```sh
W=$HOME/vm464
S=$W/src-$(git rev-parse --short HEAD)
mkdir -p $S/bin $S/linuxbin $S/onecpu && git archive HEAD | tar -x -C $S
(cd $S && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o bin/flip ./cmd/flip)
(cd $S/e2e && go mod download && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o ../linuxbin/load ./tools/load)
(cd $S/web && npm ci && npm run build && rm -rf node_modules)
printf '#!/bin/sh\nGOMAXPROCS=1 GOMEMLIMIT=430MiB exec %s/bin/flip "$@"\n' $S > $S/onecpu/flip && chmod +x $S/onecpu/flip
limactl start flip464
limactl shell flip464 -- bash -c ". $W/env.sh && cd $S/e2e && ../linuxbin/load -profile resilience -warmup 5m \
  -bin $S/onecpu/flip -wiki $W/corpus -market-db /var/tmp/market.db -out $S.md > $S.log 2>&1"
limactl stop flip464
```

`go mod download` fills the mounted cache with what the harness's
`go build ./tools/qa` needs. The run takes about 17 minutes, so start the
`limactl shell` line in the background. The report lands at `$S.md`.

### Against the production host

`-url` loads a running host instead, with its own Wiki, journal and
configuration. It writes Recommendations, Decisions and Offer evidence to the
Test Accounts' Portfolios, runs a real published backup, and spends real Wiki
fetches, so run it deliberately:

```sh
cd e2e
export FLIP_LOAD_ADMIN_EMAIL=you@example.com FLIP_LOAD_ADMIN_PASSWORD='…'
go run ./tools/load -url https://flip.zachjustice.dev -ssh root@HOST -out load-production.md
```

- **Test Accounts.** With `-ssh` the harness runs `flip accounts create-test`
  on the host and keeps the printed credentials in memory, which also rotates
  out any session an earlier run left. `-accounts-file creds.json` signs in
  with credentials made earlier instead. create-test prints every active Test
  Account, oldest first, so either source can hold more than `-accounts`; the
  harness takes the first ones. Either way, the run signs every Test Account
  it signed in out everywhere when it ends, Ctrl-C included; a second Ctrl-C
  exits at once and skips that.
- **Scheduler cycles** come from the operator's own administrator sign-in in
  `FLIP_LOAD_ADMIN_EMAIL` and `FLIP_LOAD_ADMIN_PASSWORD`; the harness never
  makes a Test Account an administrator, and logs that one session out
  afterward. Without them, the scheduler gate is `NOT MEASURED`.
  `-tick-seconds` must match the host's `FLIP_MARKET_TICK_SECONDS` (default
  300), even with `-smoke`.
- **Host-side measures** go over root SSH (key-based, one multiplexed
  connection): resident and swapped memory of the `flip-web` unit, database-busy
  and slow-request lines in its journal, `flip collect` runs from
  `flip-collect.service`'s, the soak's backup through `flip-backup.service`, the
  post-resilience `PRAGMA integrity_check`, and the host description. Without
  `-ssh` each is `NOT MEASURED`.
- **Full market pipelines** are always `NOT MEASURED`: the host's Wiki traffic
  is not visible to the harness.
- **Quotes** need items outside the host's Market Snapshot. The harness quotes
  items from the fake Wiki's capture once each, keeping those whose Quote was
  scored on demand rather than served from the Snapshot, and stops at 40.
  If the Snapshot holds every one, the on-demand Quote probe is
  `NOT MEASURED`.
- **One address.** Setup comes from one client address, so it waits out the
  sign-in limit of 5 per minute and the authorize limit of 10 per minute;
  about five minutes for 25 Accounts. Measured traffic is limited per Account.
- **Latency** includes the network round trip. Run on the host itself, as
  below, or from a machine in the host's region to judge the server.

#### On the host itself

`tools/load/production/stage.sh` copies the harness to `/root/flip-load` on
the host with the administrator credentials (the `FLIP_LOAD_ADMIN_EMAIL` and
`FLIP_LOAD_ADMIN_PASSWORD` lines in `~/.config/flip/flip-load-admin.env`, or
`FLIP_LOAD_ADMIN_ENV`), a `run.sh` wrapper, a memory
sampler and an `ssh` shim, so `-ssh root@localhost` runs the host-side
measures there. It reaches the host only through an ssh alias in your own
`~/.ssh/config` (default `flipprod`; override with `FLIP_LOAD_SSH_HOST`):

```
Host flipprod
  HostName flip.zachjustice.dev
  User root
  BatchMode yes
  ControlMaster auto
  ControlPath ~/.ssh/cm-%C
  ControlPersist 3h
```

Everything, including file copies, goes through `ssh flipprod`, so one
`Bash(ssh flipprod *)` allow rule in `.claude/settings.local.json` covers an
agent-driven run. That rule is root on production; keep it out of the shared
settings. Build the harness from the same commit as the script:

```sh
cd e2e
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/flip-load-linux ./tools/load
tools/load/production/stage.sh /tmp/flip-load-linux
ssh flipprod 'cd /root/flip-load && tmux new-session -d -s flipload "./run.sh /root/flip-load/load-production.md" \
  && tmux new-window -t flipload "./sample.sh /root/flip-load/load-production.md.mem"'
```

The run appends `EXIT <status>` to `<report>.log` when it ends. Copy the
results back with `ssh flipprod 'cd /root/flip-load && tar -c *.md*' | tar -x -C DIR`,
then remove `/root/flip-load`, which holds the credentials. Staging refuses to
overwrite a directory an earlier run left.

## Manual QA launcher

`tools/qa` starts one isolated, disposable deployment for a manual pass over
the Account lifecycle, and prints what a person needs to drive it:

```sh
cd e2e
go run ./tools/qa                          # https://127.0.0.1:8443
go run ./tools/qa -addr 127.0.0.1:9443     # a second one alongside the first
go run ./tools/qa -keep                    # keep the workdir to inspect its journal
go run ./tools/qa -bin ../bin/flip         # skip the go build
go run ./tools/qa -build-web               # rebuild web/dist first
go run ./tools/qa -json                    # newline-delimited events for an agent
```

It uses `FLIP_BIN` if that is set, else builds `../bin/flip` (the only location
from which the server resolves `../web/dist`, see `defaultWebDist`), builds the
page shells if `web/dist` is missing, starts the `harness/hermetic` SMTP
capture server, and runs the compiled `flip web` with its working directory
inside a throwaway temp directory — so `data/journal.db` resolves *there* and
the operator's own record is never opened. Then it prints the deployment's URL
and certificate, a ready-to-open loopback PKCE Plugin authorization URL with
its verifier and state, and every message the server delivers, link included
and transfer encoding already undone. Ctrl-C stops the server and removes the
workdir.

### Machine-readable mode (`-json`)

`-json` replaces the walkthrough with newline-delimited JSON on stdout -- one
object per line, each with an `event` discriminator -- so an agent can boot the
real stack and drive it without scraping prose. The process streams for its
whole lifetime: read the first line, keep reading. It composes with every other
flag (`-addr`, `-dir`, `-bin`, `-root`, `-build-web`, `-keep`) and changes none
of their behavior. It is the same launcher on the same production path, not a
test mode.

Stdout carries nothing but events. Build progress, the server's own output and
every error are plain text on **stderr**; exit codes are unchanged. A start
failure never emits `ready`, so "never came up" (no `ready` line, non-zero
exit) is distinguishable from "came up then died" (`ready` seen, then a
non-zero exit with no `stopping`).

| `event` | When | Keys |
|---|---|---|
| `ready` | Exactly once, after the server answers | `base_url`, `cert_file`, `dir`, `journal_path`, `flip_bin`, `web_dist`, `mail_addr`, `dir_removed_on_exit`, `plugin` |
| `mail` | Once per captured message | `n` (1-based), `at` (RFC 3339, when the capture relay accepted it), `to` (SMTP envelope recipients), `subject`, `links` |
| `stopping` | On a clean, requested shutdown (Ctrl-C / SIGTERM) | none |

`plugin` holds `authorization_url`, `client_id`, `redirect_uri`,
`code_verifier`, `state` and `device_name` -- the loopback PKCE request, exactly
what the human mode prints. `links` is always an array of every delivered link
in message order (empty for an advisory with none), already decoded: never parse
a mail body. The deployment's cookie and CSRF keys and the SMTP password are
never emitted. The key sets are a published contract
(`tools/qa/report_test.go`); a rename is a breaking change.

#### Lifecycle

- **Start:** a start failure never prints `ready`; the launcher exits non-zero
  with the reason on stderr (an address already in use is the common one). A
  script must therefore wait on the first line **or the process exiting** --
  waiting on the first line alone hangs forever -- and should keep stderr
  rather than discarding it. `-addr 127.0.0.1:0` picks a free port, which
  avoids a stale launcher still holding the default 8443.
- **Stop:** send SIGTERM or SIGINT; either gives a clean `stopping`, then the
  workdir is removed (unless `-keep`). A background process started from a
  non-interactive shell ignores SIGINT, so a script should use SIGTERM. Run a
  built launcher (`go build -o /tmp/qa ./tools/qa`), not `go run`, which does
  not reliably pass the signal on and can leave the server and its port held.
- **Scratch files:** keep cookie jars and event logs in a temp directory, not
  the working tree (`/e2e/jar` is ignored as a backstop).

#### Worked example

Boot, register over HTTPS with `--cacert`, take the verification link from a
`mail` event, verify, sign in, approve, exchange. This is
`tools/qa/example.sh` verbatim, and a test (`go test ./tools/qa`) both checks
that the README copy matches the file and runs it against the compiled server,
so it cannot drift from the API. The exchange is manual by design: nothing
listens on `redirect_uri`, and capturing it is the Plugin's job.

```sh
#!/usr/bin/env bash
# Worked example for `qa -json`: boot, register over HTTPS, read the
# verification link from a mail event, verify, sign in, approve the Plugin's
# request, exchange the code. Run it from anywhere; it needs bash, curl, jq,
# and a built bin/flip + web/dist (e2e/setup.sh).
set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
QA=
trap '[ -z "$QA" ] || { kill -TERM $QA 2>/dev/null; wait $QA 2>/dev/null; }; rm -rf "$work"' EXIT
QA_BIN=${QA_BIN:-$work/qa}
[ -x "$QA_BIN" ] || (cd "$here" && go build -o "$QA_BIN" .)
export FLIP_BIN=${FLIP_BIN:-$here/../../../bin/flip}

# Boot on a free port. stderr is kept: it is where a failed start says why.
"$QA_BIN" -json -addr 127.0.0.1:0 >"$work/events" 2>"$work/stderr" &
QA=$!

# The first line is `ready`. If the launcher dies first it never prints one,
# so wait on the process too, or a failed start would hang this loop forever.
until [ -s "$work/events" ] || ! kill -0 $QA 2>/dev/null; do sleep 0.2; done
if [ ! -s "$work/events" ]; then
  echo "the QA launcher never came up:" >&2; cat "$work/stderr" >&2; exit 1
fi
READY=$(head -1 "$work/events")                # {"event":"ready",...}
BASE=$(jq -r .base_url <<<"$READY"); CERT=$(jq -r .cert_file <<<"$READY")

# -f: a refused request fails the script here, not as a hang waiting for mail.
curl_() { curl -fsS --cacert "$CERT" -b "$work/jar" -c "$work/jar" -H "Referer: $BASE/" "$@"; }
csrf()  { curl_ "$BASE/api/auth/csrf" | jq -r .csrf_token; }
post()  { local path=$1 body=$2; shift 2
          curl_ -X POST -H "X-CSRF-Token: $(csrf)" -H 'Content-Type: application/json' \
                -d "$body" "$@" "$BASE$path"; }

post /api/auth/register \
  '{"email":"agent@example.com","password":"correct horse battery staple","display_name":"Agent"}' >/dev/null

# The verification link is a structured field of the mail event.
until LINK=$(jq -r 'select(.event=="mail") | .links[0] // empty' "$work/events" | head -1) && [ -n "$LINK" ]; do
  kill -0 $QA 2>/dev/null || { echo "the QA launcher exited:" >&2; cat "$work/stderr" >&2; exit 1; }
  sleep 0.2
done
post /api/auth/email/verify "$(jq -nc --arg t "${LINK#*#}" '{token:$t}')" >/dev/null
post /api/auth/login '{"email":"agent@example.com","password":"correct horse battery staple"}' >/dev/null

# Approve the Plugin's pending request; the code lands in the redirect.
AUTH=$(jq -r .plugin.authorization_url <<<"$READY")
RID=$(curl_ -H 'Accept: application/json' "$AUTH" | jq -r .request_id)
CALLBACK=$(post /api/auth/authorize/approve "$(jq -nc --arg r "$RID" '{request_id:$r}')" \
           -o /dev/null -w '%{redirect_url}')
CODE=$(sed -n 's/.*[?&]code=\([^&]*\).*/\1/p' <<<"$CALLBACK")
STATE=$(sed -n 's/.*[?&]state=\([^&]*\).*/\1/p' <<<"$CALLBACK")
[ "$STATE" = "$(jq -r .plugin.state <<<"$READY")" ] || { echo "callback state mismatch" >&2; exit 1; }

TOKEN=$(curl -fsS --cacert "$CERT" -d grant_type=authorization_code \
  -d client_id="$(jq -r .plugin.client_id <<<"$READY")" \
  --data-urlencode code="$CODE" \
  --data-urlencode redirect_uri="$(jq -r .plugin.redirect_uri <<<"$READY")" \
  --data-urlencode code_verifier="$(jq -r .plugin.code_verifier <<<"$READY")" \
  "$BASE/api/auth/token" | jq -r .access_token)

# The credential authenticates a Plugin request.
curl -fsS --cacert "$CERT" -H "Authorization: Bearer $TOKEN" "$BASE/api/me"; echo
```

Because the working directory is what decides which `data/journal.db` the
server opens, `-dir` is the one way this tool could be aimed at a real record
(`-dir ..` from `e2e/` would hand it the repository's own). So a directory that
already holds a journal is **refused**: this tool only ever creates the journal
it is going to throw away.

Two things it deliberately is not:

- **Not a weaker server mode.** It configures the ordinary production path —
  real TLS, a complete `FLIP_WEB_*`/`FLIP_MAIL_*` environment the binary
  validates itself, fresh per-run cookie and CSRF keys — and explicitly
  *clears* `FLIP_WEB_LOCAL_USER_ID` (a retired setting the binary refuses) so an
  inherited value cannot fail the run, and `FLIP_NOW` so a
  developer's frozen clock cannot silently expire every action token. There is
  nothing here for `flip web` to grow a flag for.
- **Not a mail mock.** The capture server speaks the production protocol
  (ESMTP, mandatory STARTTLS, AUTH PLAIN, certificate verification ON), so the
  link it prints is the link the binary built from its configured origin. That
  is the whole reason manual registration QA previously needed a real relay
  while the frontend tests mocked the API.

One product limit belongs in every manual pass: **the verification return
context lives in the same browser profile that started the registration.**
Opening the emailed link in another profile, or a private window, loses it, so
the verify page cannot send you back where you came from — the pending Plugin
authorization itself survives, and the original tab can still carry on. The
launcher prints this too.

`tools/qa` has its own tests (`go test ./tools/qa`), which are the closest
thing the suite has to a browser-shaped test of the compiled server: they
register through the real HTTPS front with a client that trusts only the
printed certificate, and assert the captured verification link points back at
the running deployment. Like the page-navigation test, they need `web/dist`
built.

## The Plugin cold-start journey and the page fixtures

`cli_web_authorize_cold_start_test.go` drives the whole loopback
Plugin approval from a cold Browser start without a browser: the HTML entry at
`GET /api/auth/authorize`, registration, the real mailed verification link,
a pending and then a verified sign-in, preview, a form-encoded approval whose
303 is delivered to a listener on `127.0.0.1:0`, the S256 exchange, and a
bearer `GET /api/me` -- plus a denied second request, so success and error
redirects are both held to the exact registered URI and their own state. It
also asserts that no page shell, `return_to`, `Location` or mailed link
carries the verifier, challenge, state, redirect URI, raw request, Plugin
label, code or Account id.

The same test is the producer of `web/tests/fixtures/authorize-responses.json`,
the responses the Playwright suite mocks `/api/**` with, and the contract
check between the two layers: each JSON response the pages read is compared
exactly with its fixture (only `user_id` and `csrf_token`, random per run, are
replaced by placeholders). A server shape change therefore fails here rather
than passing in a mocked browser. Regenerate after a deliberate change with

```sh
go test . -run TestWebAuthorizeColdStart -update   # from e2e/, package . only
```

The production browser journey follows a real Plugin request through its
loopback decision callback. The cold-start Go journey also exchanges the code
for a Plugin token.

`cli_web_workspace_recommendations_test.go` is the trading
workspace's producer the same way, for `web/tests/fixtures/workspace-responses.json`:
against the frozen market it records the preferences the page preselects its
Horizon from, a 503 before the first tick, a run whose Suggestions carry both
null and set last prices (and one markup item name), an empty run, and the
409, 422, 429 (with its `Retry-After`, the one header a fixture records), 500
and pending-Account 403 answers, and pins that the same Idempotency-Key with
the identical body replays the stored run byte for byte. Regenerate with
`go test . -run TestWebWorkspaceRecommendations -update`.

`cli_web_ledger_test.go` produces `web/tests/fixtures/ledger-responses.json`
for the `/history` Offer ledger: two Accounts holding the same uuid with
different rows and conflicting overrides, an override set and cleared under
CSRF, a 404 for another Account's Offer, an empty Portfolio, and the pending
Account the page restricts; it also pins the anonymous 303 to sign-in.
Regenerate with `go test . -run TestWebLedgerPage -update`.

`cli_web_history_views_test.go` produces
`web/tests/fixtures/history-responses.json` for the same page's Flip Log,
daily profit and cashflow graph, and Top Earners: one Account's flips with a
null `standing_ms` and a null `roi`, the unknown-time `unrecognized_income`
and `unrecognized_spend` totals, a half-open calendar-day `start_ms`/`end_ms`
range (server in America/New_York, crossing 2026-03-08), an exact item filter,
every view after an override, a 503 `timeseries_too_large`, and an empty
Account. It pins that the three reads agree on realized profit and refuse the
retired `start`/`end`. The recorded numbers are New York's days, the zone
the Playwright suite sends as `tz`. Regenerate with
`go test . -run TestWebHistoryViews -update`.

`cli_web_history_test.go` also pins the day-zone rule with the server in
America/New_York: `/api/timeseries` requires one IANA `tz` (a missing,
repeated, empty, `Local` or offset value is 422), and
`TestWebHistoryDaysFollowTheRequestedZone` asks the same Account for
America/Los_Angeles days across Los Angeles' own 23-hour 2026-03-08 and gets
Los Angeles' buckets, not the server's.

## Re-running `tools/capture`

`tools/capture` hits the **real** wiki API (`https://prices.runescape.wiki`)
for ~50 hand-picked item ids and rewrites `testdata/wiki/` +
`testdata/market/five_minute.jsonl`. It is not run in CI — run it by hand
when the fixture set needs refreshing (e.g. an item's mapping data changed,
or more history is needed):

```sh
cd e2e
go run ./tools/capture
```

It fetches `/mapping`, `/latest`, `/1h`, `/timeseries` (both `5m` and `1h`)
per id, and `/5m` once for the current window — then derives ~35 historical
`/5m` windows from the just-captured 5m timeseries (rather than issuing
dozens more live `/5m?timestamp=...` requests) and derives
`testdata/market/five_minute.jsonl` from the same timeseries data. It sends
a descriptive `User-Agent` and sleeps briefly between requests to stay
polite to the wiki API. It writes `testdata/wiki/meta.json`'s `captured_at`
unix timestamp; tests should pin `FLIP_NOW` to that value (or a value
derived from it) so staleness/coverage gates behave as they did at capture
time.

The item id list is hardcoded at the top of `tools/capture/main.go`, each
special case commented with why it's there (a sub-50gp item, a
`tax.DEFAULT_EXEMPT_IDS` item, a very-high-price item that hits the 5M tax
cap, members-only vs F2P, thin vs dense markets, etc). If the network is
unavailable, the tool fails loudly (a non-200 response panics with the URL
and body) rather than producing partial or fabricated fixture data.

## Re-baselining goldens

Once `*_test.go` files exist and reference `testdata/golden/*.json`, baseline
a golden by running the `flip` binary and capturing its output for the case
in question — e.g.:

```sh
go run ./cmd/flip explain "Nature rune" --json > e2e/testdata/golden/explain_nature_rune.json
```

then commit the file. Most numeric fields in a golden are compared with
`harness.ApproxEqual` (an epsilon), since quantile/estimator arithmetic can
legitimately differ in the last few bits between runs or platforms.

The shortlist golden (`run_shortlist*.json`) is the exception: `buy`,
`sell`, and `qty` are whole numbers in the `Quote` itself and are compared
EXACTLY, so `runGoldenRow` decodes them as `int64`. Capture them as bare
integers -- a float-formatted value like `49355.0` fails `json.Unmarshal`
and surfaces as an opaque `parse golden` failure rather than a value
mismatch.
