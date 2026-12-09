# e2e

Black-box acceptance suite for the `flip` binary and the internal tools. Tests
exec a compiled `flip` and speak HTTPS and SMTP to it, so they exercise the
process that ships. This is a separate Go module so it cannot import flip's
packages.

## Running

```sh
e2e/setup.sh                    # once per checkout; idempotent
cd e2e
export FLIP_BIN=$PWD/../bin/flip FLIP_CADDY_BIN=$(../deploy/validate-caddy.sh --bin)
go test -parallel 4 ./... -count=1
```

- `FLIP_BIN` must be an absolute path to one binary with `../web/dist` beside
  it. The browser journeys and `tools/qa` refuse anything else. The suite
  tests that binary, not your working tree, so rebuild it
  (`go build -o bin/flip ./cmd/flip` from the root) after every Go change.
- Without `FLIP_CADDY_BIN`, `deploy_caddy_test.go` skips. CI sets it.
- Backup tests build the `age` CLI from the root `go.mod`, so they need only
  the Go toolchain.
- In a sandbox, point `GOCACHE` and `GOMODCACHE` at writable directories
  outside the checkout.

Focused runs, with `FLIP_BIN` exported:

```sh
go test . -run TestExplain -count=5                                   # repeat a subset to check for flakes
go test . -run 'TestProductionBrowserJourneys/^history$/desktop-1440' # one browser journey, one viewport
```

### Hermeticity

No test reaches the real Wiki, Stripe, mail relay or backup storage. Each
process gets a fake (or a closed port) for each, and `Workdir.Env` drops
inherited variables that could reach real storage or change a result
(`isolatedEnvVars`, `harness/cli.go`). To prove it, run the suite from the
same shell with outbound traffic sent to a dead proxy. The module cache must
already be warm:

```sh
ALL_PROXY=http://127.0.0.1:1 HTTPS_PROXY=http://127.0.0.1:1 \
  NO_PROXY=127.0.0.1,localhost go test ./... -count=1
```

## Writing tests

- `Workdir.Run` appends `--user DefaultOwnerID` to owner-scoped commands that
  name no owner. Use `RunRaw` to test what a command does without one.
- Configuration that must fail closed goes through `RunRawEnv`: `StartWeb`
  fails the test if the server does not come up.
- `StartWeb` starts the two processes production runs: `flip scorer` and
  then `flip web`, in the workdir under one environment, so both use its
  `data/generations`. The scorer cycles immediately; `StartWeb` points it at a
  closed port, so `POST /api/recommendations` answers 503. For Market
  Snapshots, pass a `FakeWiki`'s `BaseURL` and the capture's `FLIP_NOW`
  (`cli_web_recommendations_test.go`). For a second cycle, set
  `FLIP_MARKET_TICK_SECONDS` to a few seconds (`cli_web_quote_cache_test.go`);
  both processes read it. To age a generation, use a `MutableClock`.
- `WebProcess.Stop` stops both. `WebProcess.Restart` restarts `flip web` alone
  as systemd does (SIGTERM, then wait for it to exit), handing it the running
  scorer; `WebProcess.Scorer` stops the scorer alone.
  `StartWebAloneAt` starts `flip web` with no scorer, for a scorer started
  elsewhere (`cli_web_generations_test.go`).
- `StartScorer` starts `flip scorer` by itself. This module cannot decode a
  generation, so assert on the scorer's log, on `PublishedGeneration`, the
  highest number recorded beside the generation file (`cli_scorer_test.go`),
  or on what `flip web` serves from it.
- Pin `FLIP_NOW` to the capture time (`marketFixtureNow`) for anything that
  reads the recorded market, because staleness and coverage gates depend on
  it.

## Browser journeys

`TestProductionBrowserJourneysUseQAHTTPSDeployment` runs every
`web/tests/*.production.pw.ts` spec at three viewports. Each run gets its own
`tools/qa` deployment with a fresh journal and mail capture. Each spec
describes what its journey checks.

- A spec named `billing*` gets fake Stripe. A spec that needs the mutable QA
  clock must be added to the clock list in `cli_web_production_browser_test.go`.
- Specs reach their deployment through `FLIP_QA_*` variables. `web/tests/qa.ts`
  holds the helpers for mailed links, Plugin bearers and Character detection.
- Whatever a new journey needs on a fresh checkout belongs in `e2e/setup.sh`.
- Failure artifacts land in `web/test-results/production/<spec>/<viewport>/`.

## Page fixtures

The mocked Playwright suite replays `web/tests/fixtures/*.json`. Each file is
recorded from the compiled server by the e2e test that names it, and that test
fails when the server's responses drift from the file
(`page_fixtures_test.go`). After a deliberate API change, regenerate from
`e2e/`:

```sh
grep -l history-responses.json *_test.go     # find the producer
go test . -run TestWebHistoryViews -update   # package . only: other packages reject -update
```

## Test data

- `testdata/wiki/` and `testdata/market/five_minute.jsonl` are recorded by
  `tools/capture`. Never hand-edit them. The Wiki JSON is compact on purpose,
  because pretty-printing cost about 1.9 MB.
- `testdata/plugin/` holds Offer History Files from earlier Plugin versions.
  `internal/tradelog/flipcopilot` tests read them, not this suite.

### Re-capturing the Wiki corpus

```sh
cd e2e && go run ./tools/capture
```

It calls the real Wiki API and is never run in CI. A new capture moves
`meta.json`'s `captured_at`. Tests pin the old value (`marketFixtureNow` and
literal `1787273002`s) along with numbers derived from the old corpus, so
expect to update them. The item list, with the reason for each item, is at the
top of `tools/capture/main.go`.

## Manual QA launcher

```sh
cd e2e
go run ./tools/qa                          # https://127.0.0.1:8443
go run ./tools/qa -json -addr 127.0.0.1:0  # newline-delimited events for a script or agent
go run ./tools/qa -h                       # -keep, -bin, -stripe-bin, -clock-file, ...
```

It runs the ordinary production configuration in a throwaway workdir: `flip
web` and `flip scorer` beside it, real TLS, real SMTP to a capture server, a
fresh journal, and no test mode. It prints the certificate, a Plugin
authorization URL, every delivered mail and both processes' output. Ctrl-C
removes the workdir.

A verification link opened in a different browser profile or a private window
loses the return context. The pending Plugin authorization survives.

### Scripting `-json`

- Stdout carries only `ready`, `mail` and `stopping` events. Diagnostics go to
  stderr, so keep it. The fields are a contract pinned by
  `tools/qa/report_test.go`; see `environment` in `describe.go` and the
  events in `report.go`.
- The `ready` event includes `web_pid` and `scorer_pid` for local memory sampling.
- A failed start never prints `ready`. Wait for the first line **or** for the
  process to exit, or the script hangs.
- Stop with SIGTERM, because a background job from a non-interactive shell
  ignores SIGINT. Run a built launcher (`go build -o /tmp/qa ./tools/qa`):
  `go run` does not reliably forward the signal and can leave the port held.
- `-addr 127.0.0.1:0` avoids colliding with a stale launcher on 8443.
- Keep cookie jars and event logs in a temp directory (`/e2e/jar` is ignored
  as a backstop).

`tools/qa/example.sh` is a working script that registers, verifies from a
`mail` event, signs in, approves the Plugin request and exchanges the code.
`go test ./tools/qa` runs it. The exchange is manual because nothing listens
on `redirect_uri`.

## Operator load rehearsal

`tools/load` measures the single-server model under 25 active Accounts. It
stays out of the automated suite because its numbers depend on the host. Each
simulated Account is a Test Account
([docs/account-administration.md §6](../docs/account-administration.md#6-test-accounts)).
A failed gate exits nonzero, and `NOT MEASURED` needs operator review. Record
the report verbatim in the release rehearsal. The harness overwrites each
Account's Personal preferences with the same load preferences (the report
names them), so both targets load the same operating point whatever an
earlier run left.

The representative profile staggers Account interactions and Plugin polls,
then tops up traffic to at least 10 requests per second. Each Account starts
its evidence uploads at a different offset and adds 0–30 seconds of jitter
to the five-minute interval after each upload, following RuneLite's ordinary
delivery cadence.

Latency is gated per endpoint, in the soak and in recovery, over every request
in the phase: someone waiting cannot tell whether a scheduler cycle, a backup
or a `flip collect` run is under way. Recommendations get a 500 ms p95 budget
because they are the only request that scores; every other endpoint gets
250 ms (`endpoints` in `tools/load/measure.go`). An endpoint with fewer than 20
requests in a phase reads `NOT MEASURED`. The p95 during cycles and the backup,
and the slowest window, are diagnostics without a verdict. Every report also
reads the server log's slow-request lines, so a slow endpoint shows whether it
queued for a slot or worked.

```sh
e2e/setup.sh
cd e2e
FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -out load-rehearsal.md     # about an hour
FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -smoke -out load-smoke.md  # a few minutes; checks the harness only
```

By default it loads a disposable `tools/qa` deployment with the fake Wiki and
never opens the operator's journal. Its memory samples are `flip web`'s and
the scorer's together, on either target, since the cycle's peak moved to the
scorer but stays on the host. The memory gates judge each sample's sum, and the
report lists each process beside it. A sample that cannot read both processes
leaves the memory gates `NOT MEASURED`. Scheduler cycles and their
`market pass` lines come from the scorer's output. `-keep` keeps the workdir
for inspection.
On a remote host with `-ssh`, each memory read also samples `flip-web` and
`flip-scorer` cgroup CPU, the harness process's own CPU and the host CPU counters. The
CPU table reports each process's mean and peak share of one vCPU over valid
sample intervals in each phase and scheduler cycle. Host idle, iowait and
steal are percentages of total host CPU time in those intervals. The interval
count shows gaps from missing reads or unit restarts; CPU is diagnostic and
does not affect a gate. The harness row is the harness process's own CPU and
shares the measured vCPU only when it runs on the host, as `production/run.sh`
does.
A remote report marks each `flip-web` and `flip-scorer` restart from systemd's
journal on the load clock, including a restart still in progress when read.
The local target has no systemd restarts. The unexpected-status timeline groups
each request type's failures by minute from load start and shows the server's
error code when the response has one. It distinguishes a fast `server_busy`
503 from another 503 and a proxy 502, and lets the failures be compared with
restart markers. The markers are diagnostic: requests during a restart still
count against every gate. A memory read missed while a unit is restarting is
marked in the report; memory sampling resumes and its other samples remain
available to the gates.
A smoke run may not measure the overlap p95, and its three Accounts may send
too few requests for some endpoint gates. Use the default run for the release
result.

Each Account should speak from its own loopback address, as 25 people would.
Otherwise setup waits out the per-address sign-in and authorize limits. Linux
routes `127.0.0.0/8` already. On macOS, add aliases first and remove them
afterward:

```sh
for n in $(seq 2 26); do sudo ifconfig lo0 alias 127.0.0.$n up; done
for n in $(seq 2 26); do sudo ifconfig lo0 -alias 127.0.0.$n; done
```

### At production market scale

The e2e corpus has 52 items. `-wiki DIR` serves a larger corpus in
`testdata/wiki`'s layout. `-market-db FILE` seeds eight days of that file's
`five_minute` history, shifted to now. Capture the corpus at the history's last
row so the two stay aligned. To approximate the host's one vCPU and memory
limit, wrap the binary, which runs both processes. `tools/qa` looks for
`<bin>/../web/dist`, so the wrapper's directory must sit beside `bin/`:

```sh
# from the repository root
mkdir -p onecpu
printf '#!/bin/sh\nGOMAXPROCS=1 GOMEMLIMIT=430MiB exec %s/bin/flip "$@"\n' "$PWD" > onecpu/flip
chmod +x onecpu/flip
cd e2e
go run ./tools/load -profile resilience -warmup 5m -bin "$PWD/../onecpu/flip" \
  -wiki /path/to/corpus -market-db /path/to/market.db -out load-scale.md
```

Remove `onecpu/` afterward. On a fast multi-core Mac the wrapper does not
reproduce memory pressure because nothing swaps. Use the VM below.

- The first cycle against a seeded `market.db` builds the hourly rollup for
  all 168 hours, so its Prefilter stage is several times slower than later
  cycles. The report's `market pass` lines show the time per stage.
- The local journal backs up in under a second, while the host's takes much
  longer. To overlap a production-sized backup, have the `-bin` wrapper back
  up a schema-current journal of the host's size when it is called as
  `journal backup`. The harness runs backups at
  `deploy/systemd/flip-backup.service`'s `nice`/`ionice` priority and refuses
  unit settings it cannot reproduce.

#### In a VM shaped like the host

The operator's Mac keeps one: the Lima VM `flip464`, with one vCPU, 960 MiB of
memory, a 2 GiB swap file and Go under `/usr/local/go` (`limactl list`). Its
workspace `~/vm464` is mounted at the same path inside the VM and holds:

- `lima.yaml`: recreate the VM with `limactl create --name=flip464 ~/vm464/lima.yaml`.
- `go.tgz`: the Linux Go that provisioning extracts. It must be at least the
  root `go.mod`'s version, because `env.sh` sets `GOTOOLCHAIN=local`.
- `env.sh`: puts Go on `PATH`, resolves modules offline from the mounted host
  cache, and keeps `TMPDIR` on disk rather than tmpfs.
- `corpus/`: a 4674-item corpus captured at the last row of `data/market.db`.
  `corpusgen/` rebuilds one from the repository's `.cache`.

`/var/tmp/market.db` on the VM's own disk is a copy of the collector's
`data/market.db`, because SQLite cannot open `-market-db` from a read-only
mount. Refresh it along with the corpus.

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

`go mod download` fills the mounted cache for the harness's
`go build ./tools/qa` inside the VM. The run takes about 17 minutes, so start
the `limactl shell` line in the background. The report lands at `$S.md`.

### Against the production host

`-url` loads a running host instead. It writes Recommendations, Decisions and
Offer evidence to the Test Accounts' Portfolios, runs a real published backup,
and spends real Wiki fetches, so run it deliberately:

```sh
cd e2e
export FLIP_LOAD_ADMIN_EMAIL=you@example.com FLIP_LOAD_ADMIN_PASSWORD='…'
go run ./tools/load -url https://flip.zachjustice.dev -ssh root@HOST -out load-production.md
```

- `-ssh` (root, key-based) provisions the Test Accounts on the host and takes
  the host-side measures: `flip-web`'s and `flip-scorer`'s memory,
  database-busy and slow-request log lines, scheduler cycles and their
  `market pass` lines from `flip-scorer.service`, `flip collect` runs from
  `flip-collect.service`, the backup, the integrity check and the host
  description. Without it, pass `-accounts-file` with
  earlier `flip accounts create-test` output, and the host measures report
  `NOT MEASURED`. Collector runs are diagnostics only: they excuse no request
  or memory sample.
- `FLIP_LOAD_ADMIN_EMAIL` and `FLIP_LOAD_ADMIN_PASSWORD` are the operator's
  administrator sign-in, which times scheduler cycles. Without them, the
  scheduler gate reports `NOT MEASURED`.
- `-tick-seconds` must match the host's `FLIP_MARKET_TICK_SECONDS` (default
  300), even with `-smoke`.
- Full market pipelines always report `NOT MEASURED`, because the host's Wiki
  traffic is invisible. The on-demand Quote probe also reports
  `NOT MEASURED` if the host's Market Snapshot already holds every candidate
  item.
- Setup comes from one address, so it waits out the rate limits: about five
  minutes for 25 Accounts.
- Latency includes the network round trip. To judge the server, run on the
  host itself, as below, or from a machine in the host's region.
- On exit, including Ctrl-C, the run signs every Test Account out everywhere.
  A second Ctrl-C skips that and leaves their sessions live.

#### On the host itself

`tools/load/production/stage.sh` copies the harness, the administrator
credentials (`FLIP_LOAD_ADMIN_EMAIL` and `FLIP_LOAD_ADMIN_PASSWORD` lines in
`~/.config/flip/flip-load-admin.env`), a `run.sh` wrapper, a memory sampler and an `ssh` shim to
`/root/flip-load`, so `-ssh root@localhost` takes the host-side measures
there. The script's header lists its overrides. It reaches the host only
through an ssh alias in your own `~/.ssh/config` (default `flipprod`):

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
settings. Build the harness from the same commit as the script, and stage it:

```sh
cd e2e
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /tmp/flip-load-linux ./tools/load
tools/load/production/stage.sh /tmp/flip-load-linux
```

Staging refuses a host whose `/health` doesn't answer 200 through Caddy, and
refuses to overwrite a directory an earlier run left. It prints the pre-flight
facts: the release `/opt/flip` resolves to, `flip-web`'s and `flip-scorer`'s
`GOMEMLIMIT`, `free -m`, and the OOM kills since boot. Check them against the
release you deployed and the units' limits before going on.

Run the smoke run first. It takes a few minutes and proves the harness works
against the host before an hour goes into the full run:

```sh
ssh flipprod 'cd /root/flip-load && tmux new-session -d -s flipload "./run.sh /root/flip-load/load-smoke.md -smoke"'
ssh flipprod 'tail -n 1 /root/flip-load/load-smoke.md.log'   # EXIT 0 once it has finished
```

Then the full run, with the memory sampler beside it:

```sh
ssh flipprod 'cd /root/flip-load && tmux new-session -d -s flipload "./run.sh /root/flip-load/load-production.md" \
  && tmux new-window -t flipload "./sample.sh /root/flip-load/load-production.md.mem"'
```

`run.sh` stops `flip-backup.timer` before the harness starts, because the
harness takes its own backup in the soak. It starts the timer again when the
run ends: on exit, on failure, on Ctrl-C, or when tmux closes its window. It
passes the first signal on to the harness, so the harness still signs its Test
Accounts out; a second signal skips that, like a second Ctrl-C. It refuses to
start while `flip-backup.service` is running, and leaves a timer that was
already stopped stopped. `<report>.log` records each step and ends with
`EXIT <status>` when the run is over. If the log says the timer could not be
started, run `systemctl start flip-backup.timer` yourself.

Copy the results back with `ssh flipprod 'cd /root/flip-load && tar -c *.md*' | tar -x -C DIR`,
then remove `/root/flip-load`, which holds the credentials.
