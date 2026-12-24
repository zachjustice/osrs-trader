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

- At most one journey per two CPUs runs at once, whatever `-parallel` says
  (`journeyConcurrency`). CI runs each viewport on its own runner.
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
  `internal/tradelog/legacyoffers` tests read them, not this suite.

### Re-capturing the Wiki corpus

```sh
cd e2e && go run ./tools/capture
```

It calls the real Wiki API and is never run in CI. A new capture moves
`meta.json`'s `captured_at`. Tests pin the old value (`marketFixtureNow` and
literal `1787273002`s) along with numbers derived from the old corpus, so
expect to update them. The item list, with the reason for each item, is at the
top of `tools/capture/main.go`. `-from-cache` builds a production-scale corpus
instead (see [In a container shaped like the host](#in-a-container-shaped-like-the-host)).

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

The first run in a fresh worktree is slow: it installs and builds the web
pages (`npm ci`, `npm run build` in `web/`) before starting.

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

## Paired comparison benchmark

`tools/comparebench` times one complete `flip backtest compare` and checks its
results, so an optimization can show it is faster without changing an answer.
The workload is generated from code (`tools/comparebench/workload.go`): a small
market.db, config, `/mapping` and manifest that reach both DB replays, the
declared context and the eleven capacity stress scenarios, reset temporal
blocks with a block-bootstrap interval, the concentration rerun of each role
and the arm exports. The tool's own test runs it once to check that it still
reaches each of those paths. Change `workloadVersion` whenever the workload
changes. Timings and results compare only within one version.

```sh
cd e2e
go run ./tools/comparebench -out ~/flip-bench/base   # builds this checkout with -tags pprof; 3 cold, 3 warm, 1 profile run
```

- **Cold** runs each start from a fresh copy of the workload: a market.db flip
  has never opened and an empty Wiki cache. **Warm** runs reuse the last cold
  run's directory, so they measure repeat work without that setup. The
  **profile** run is a separate fresh run under the CPU profiler. Its time is
  kept out of both summaries.
- `bench.json` records each run's wall time, user and system CPU, peak RSS
  and allocation totals (bytes, allocations, GCs, from `runtime.MemStats` at
  exit). It also records the machine, the build (binary SHA-256, Go version,
  VCS revision, tags), the run counts, the command and any `GOMAXPROCS`, `GOGC`,
  `GOMEMLIMIT` and `GODEBUG` the runs inherited. Each phase is summarised as
  minimum, median and maximum.
- Every run's export must equal the first's, so a nondeterministic result
  fails the benchmark. No test asserts a timing.
- Allocation totals and profiles come from `cmd/flip/pprof_profile.go`, which
  only a `-tags pprof` build carries. `-bin` measures a prebuilt binary
  instead, and without that tag it reports times only.

Find the dominant work from the profiles the run prints:

```sh
go tool pprof -top -cum ~/flip-bench/base/flip ~/flip-bench/base/profile/cpu.pprof
go tool pprof -top -sample_index=alloc_space ~/flip-bench/base/flip ~/flip-bench/base/profile/heap.pprof
go tool pprof -http=: ~/flip-bench/base/flip ~/flip-bench/base/profile/cpu.pprof   # flame graph
```

To compare revisions, measure both on the same machine in one session, then
compare their results. From `e2e/`, use an existing clean main checkout for
`BASE` or create a temporary checkout with Clove as shown here.

```sh
clove guide
clove new -b origin/main feature/comparebench-base --json
BASE=$(clove path feature-comparebench-base)
go run ./tools/comparebench -repo "$BASE" -out ~/flip-bench/main
go run ./tools/comparebench -out ~/flip-bench/change
go run ./tools/comparebench diff ~/flip-bench/main ~/flip-bench/change
```

`-repo` builds another checkout with this checkout's profiling hook overlaid
(`go build -overlay`), so both builds are measured the same way. Go does not
stamp a worktree build with its VCS revision, so the record also keeps the
checkout's `git` HEAD and whether it was dirty. `diff` prints both builds and
code versions, then compares `comparison.json`, the pinned manifest and every
arm's `decisions.json`, `conservation.json` and `result.json` value by value.
It groups differences by admission identities, Decisions, conservation,
temporal intervals, temporal blocks, report and arm results, and exits 1 if
anything differs. The pinned code version is provenance, not a result.
`-tolerance` allows a relative difference in numbers. The default is exact.

`tools/comparebench/baseline.json` is the first record: 5 cold and 5 warm runs
at d2162a3 on a 2-CPU linux/arm64 sandbox with 4 GiB of memory, Go 1.26.12,
default runtime settings. Medians were 9.5 s wall and 10.6 s CPU for both cold
and warm runs, 68 MiB peak RSS, and 12.4 GiB allocated in 36.4 million
allocations. Cold and warm runs take the same time: Wiki and market.db setup is
negligible next to replay. In its profile, about 70 % of CPU is
`evaluate.EvaluateExperiment` at each decision. Most of that is quantity sizing
(`evaluate.chooseQty`, 55 %), which walks the fill curves and the joint-paths
estimator (`estimators.(*JointPaths).Outcomes`, 22 %). SQLite reads take about
15 %. `JointPaths.Outcomes` also allocates 42 % of all bytes. The Prefilter
replay costs about 1.7 times the top-volume replay. The temporal blocks and
their concentration reruns take about a fifth of the total. Record a new
baseline on the machine you compare on, because timings from different machines
do not compare.

## Operator load rehearsal

`tools/load` measures the single-server model under 25 active Accounts. It
stays out of the automated suite because its numbers depend on the host. Each
simulated Account is a Test Account
([docs/account-administration.md §6](../docs/account-administration.md#6-test-accounts)).
A failed gate exits nonzero, and `NOT MEASURED` needs operator review. Record
the report verbatim in the release rehearsal. The harness sends the same
trade horizon with every advice request and uses each target’s operator filters.

The representative profile staggers Account interactions and Plugin polls,
then tops up traffic to at least 10 requests per second. Each Account starts
its evidence uploads at a different offset and adds 0–30 seconds of jitter
to the five-minute interval after each upload, following RuneLite's ordinary
delivery cadence.

Latency is gated per endpoint over every soak request: someone waiting cannot
tell whether a scheduler cycle, a backup or a `flip collect` run is under way. Recommendations get a 500 ms p95 budget
because they are the only request that scores; every other endpoint gets
250 ms (`endpoints` in `tools/load/measure.go`). An endpoint with fewer than 20
requests in the soak reads `NOT MEASURED`. The p95 during cycles and the backup,
and the slowest window, are diagnostics without a verdict. Every report also
reads the server log's slow-request lines, so a slow endpoint shows whether it
queued for a slot or worked.

```sh
e2e/setup.sh
cd e2e
FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -out load-rehearsal.md     # about 45 minutes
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
`five_minute` history, shifted to now. Build the corpus from the same
machine's Wiki cache (`tools/capture -from-cache`, below) so the two stay
aligned. To approximate the host's one vCPU and memory limit, wrap the binary,
which runs both processes. `tools/qa` looks for `<bin>/../web/dist`, so the
wrapper's directory must sit beside `bin/`:

```sh
# from the repository root
mkdir -p onecpu
printf '#!/bin/sh\nGOMAXPROCS=1 GOMEMLIMIT=430MiB exec %s/bin/flip "$@"\n' "$PWD" > onecpu/flip
chmod +x onecpu/flip
cd e2e
go run ./tools/load -bin "$PWD/../onecpu/flip" \
  -wiki /path/to/corpus -market-db /path/to/market.db -out load-scale.md
```

Remove `onecpu/` afterward. On a fast multi-core Mac the wrapper reproduces
neither production's CPU speed nor its memory pressure, since nothing swaps.
Use the container below.

- The first cycle against a seeded `market.db` builds the hourly rollup for
  all 168 hours, so its Prefilter stage is several times slower than later
  cycles. The report's `market pass` lines show the time per stage.
- The local journal backs up in under a second, while the host's takes much
  longer. To overlap a production-sized backup, have the `-bin` wrapper back
  up a schema-current journal of the host's size when it is called as
  `journal backup`. The harness runs backups at
  `deploy/systemd/flip-backup.service`'s `nice`/`ionice` priority and refuses
  unit settings it cannot reproduce.

#### In a container shaped like the host

`tools/perfhost` runs the harness in a Docker container shaped like the
droplet. Only `flip web` and the scorer run inside its `host` cgroup: CPU 0
throttled to production's speed, 720 MiB of memory, 2 GiB of swap, and the
units' CPU weights and `GOMEMLIMIT`s. The harness and its fake Wiki run on the
other CPUs. Each Test Account starts with 10 earlier runs' Offer history
(`-age`), as production's reused Test Accounts do, and the deployment serves
production's four tiers (`tools/perfhost/operator-config.yaml`).

Set it up once, from the main checkout:

```sh
brew install colima docker
colima start --cpu 4 --memory 6 --disk 40 --vm-type vz
colima ssh -- sudo sh -c 'fallocate -l 4G /swapfile && chmod 600 /swapfile && mkswap /swapfile && swapon /swapfile'
(cd e2e && go run ./tools/capture -from-cache ../.cache -out ../data/perf-wiki)
e2e/tools/perfhost/calibrate.sh
```

- The swap file doesn't survive `colima stop`, so rerun the `swapon` line
  after a restart. `cg.sh` refuses to start without swap.
- The corpus holds every item the last local scoring run fetched into
  `.cache`. Rebuild it whenever `data/market.db` is refreshed.
- `calibrate.sh` prints the `HOST_CPU_MAX` that matches production on this
  machine. The default, 17 % of an Apple M4 core, put the endpoints' p95s
  within about 25 % of production's 2026-11-06 run. The scorer's stage times
  put production's vCPU at about 22 %; the lower limit stands in for Caddy,
  which shares production's vCPU and isn't modelled.
- Under a fractional CPU limit alone, macOS moves the vCPU to an efficiency
  core and the same work costs about 3x the CPU. `cg.sh` keeps the vCPU busy
  with an idle-priority spinner.

Then measure `main` and the change one after the other, in the same session:

```sh
caffeinate -i e2e/tools/perfhost/run.sh main
caffeinate -i e2e/tools/perfhost/run.sh .   # this checkout, uncommitted changes included
```

Each run takes about 45 minutes. It writes `~/flip-perf/<name>/`:

- `report.md`: the harness's report.
- `cpu.pprof`: `flip web`'s CPU over the soak (`go tool pprof -top`).
- `samples.txt` and `sar.txt`: the cgroups' memory and CPU every 10 s.
- `server.log`: the slow-request lines, among others.
- `load.log` and `build.txt`: what ran.

The harness, `tools/perfhost` and the pprof hook come from the checkout
`run.sh` runs from, so every revision sees the same load. Extra arguments go to
the harness, for example `-soak 15m`. `-smoke` checks only the plumbing: its
20 s scheduler interval is shorter than a production-scale cycle at
production's speed, so its advice requests fail with 503.

Repeat runs of one build differ by about ±10 %, so compare only runs from the
same session. Keep the Mac awake and on power, since a sleep spoils the run.
Anything else busy on the Mac slows the vCPU too. CI on the self-hosted runner
(`.github/workflows/pr-ci.yml`) once made a run's p95s ten times worse. So
`run.sh` first times the calibration workload, and refuses to start when
production's speed would need a limit 25 % off `HOST_CPU_MAX`. A CI job can
still start mid-run, so pause the runner while measuring.

#### Iterating on one endpoint

`BenchmarkPluginRequests` in `internal/tradelog/web` times each Plugin request
through the whole handler, for a Character with the same 10 runs of history.
It takes seconds and needs no Docker. Use it to find and check a fix, then
confirm the budget in the container:

```sh
go test -run '^$' -bench PluginRequests -count 6 ./internal/tradelog/web > new.txt
go run golang.org/x/perf/cmd/benchstat@latest old.txt new.txt
```

Add an endpoint as another case in its table.

### Against the production host

`-url` loads a running host instead. It writes Recommendations, Decisions and
Offer evidence to the Test Accounts' Portfolios, runs a real published backup,
and spends real Wiki fetches, so run it deliberately:

```sh
cd e2e
export FLIP_LOAD_ADMIN_EMAIL=you@example.com FLIP_LOAD_ADMIN_PASSWORD='…'
go run ./tools/load -url https://qfaplugin.online -ssh root@HOST -out load-production.md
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
  traffic is invisible.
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
  HostName flip.zachjustice.dev  # pinned SSH destination stays separate from the public URL
  User root
  BatchMode yes
  ControlMaster auto
  ControlPath ~/.ssh/cm-%C
  ControlPersist 3h
```

Everything, including file copies, goes through `ssh flipprod`, so one
`Bash(ssh flipprod *)` allow rule in `.claude/settings.local.json` covers an
agent-driven run. That rule is root on production; keep it out of the shared
settings.

First check that production runs the commit you mean to measure: the last
deploy succeeded (`gh run list --workflow deploy.yml --limit 3`) and
`ssh flipprod 'readlink -f /opt/flip'` names that commit, or a later one whose
changes the server doesn't ship. A refused deploy leaves the host on the
previous release. Then build the harness from the same commit as the script,
and stage it:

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
against the host before 45 minutes go into the full run:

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

Copy the results back with `ssh flipprod 'cd /root/flip-load && tar -c *.md*' | tar -x -C DIR`
before anything is removed: the `.md`, `.log`, `.time` and `.mem` files. Then
collect the host evidence the report leaves out, for the run's window in UTC:

```sh
ssh flipprod 'bash -s -- "2026-12-15 15:23:30" "2026-12-15 16:09:30"' < tools/load/production/evidence.sh
```

It reads only, and prints journal write-lock holds over a second, server log
lines the report doesn't parse, deploys and OOM kills in the window, and
`sar`'s CPU, paging, memory and I/O. A deploy during the run is part of what
the run measured.

Last, clean up and check that the host is back as it was:

```sh
ssh flipprod 'tmux kill-session -t flipload; rm -rf /root/flip-load'
ssh flipprod 'systemctl is-active flip-web flip-scorer flip-backup.timer; curl -s -o /dev/null -w "%{http_code}\n" https://qfaplugin.online/health'
ssh flipprod 'ps -eo pid,etime,args | grep -E "[f]lip-load|[l]oad-production" || echo clean'
ssh -O exit flipprod
```

`/root/flip-load` holds the credentials. The process check catches monitors
left following the run's files, which outlive the directory.
