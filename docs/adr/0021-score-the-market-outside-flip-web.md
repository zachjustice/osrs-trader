---
status: accepted
---

# Score the market in its own process and publish each generation

`flip web` runs the scheduler cycle in the process that answers requests. On
the production host's one vCPU a cycle takes 50–55 s of every 300 s and
allocates about 6 GiB. The Go runtime cannot put requests ahead of it: the
cycle competes for the same processor, and its garbage is collected in the
request heap under the request process's `GOMEMLIMIT`. In the 2026-10-31 soak,
`flip-web` held 150–165 MiB between cycles and peaked at 299–383 MiB inside
them.

A separate long-running `flip` process, with its own systemd unit on the same
host, runs the whole cycle: bulk fetches, Prefilter history from `market.db`,
per-item timeseries, and scoring at every tier. It writes each generation to
one file, replaced atomically. `flip web` installs the newest generation
through `snapshot.Store.Publish` and no longer fetches or scores for the Market
Snapshot.

The seam already exists. `snapshot` cannot import `journal`, a Snapshot is
scored with every Account value cleared (`snapshot.MarketConfig`), `Publish`
installs all tiers as one generation, and a tier more than two intervals old
answers 503 on Recommendations and `/health`. The split changes where a
generation is made, not what it may contain.

- **The generation file is the whole interface.** It holds every tier's
  Snapshot, or the failed or partial outcome `Store` records today, so `flip
  web` answers unavailable for the same reasons it does now. A dead or starved
  scorer needs no new signal: its last generation goes stale and `/health`
  answers 503.
- **On-demand Quotes stop reading `market.db`.** Each generation also carries
  the Prefilter measurement of every listed item, about 4,700, not only the
  roughly 1,000 the Prefilter admits. The cycle already reads all their
  history and discards the measurements the Prefilter rejects. `flip web`
  still fetches one item's timeseries and runs that item's model pass itself,
  but opens no `market.db` handle.
- **The scorer cannot read `journal.db`.** It runs as its own Unix user without
  access to the journal, so the operating system, not only the import graph,
  keeps Account data out of a Snapshot. The collector runs as the same user,
  because a cycle writes `market.db`'s hourly rollup as well as reading it.
- **Generation numbers increase across restarts of either process.** `Store`
  drops a generation that isn't newer than its current one, and the on-demand
  Quote cache is keyed by generation, so a restarted scorer must not reuse a
  number.
- **The file names its format version.** Both processes run one binary, but a
  deploy restarts them separately. `flip web` refuses a generation it cannot
  read and installs nothing from it; a running `flip web` keeps serving the
  generation it already installed until that one ages out.
- **A restart never starts `flip web` without a generation it can serve.** A
  deploy restarts the scorer first and restarts `flip web` only once the
  release's own binary reports, through `flip scorer ready`, that the
  generation in the release's directory is readable, scored for every tier
  and fresh. A release that changes the format or the directory therefore
  waits for the new scorer's first cycle while the old `flip web` serves its
  installed generation; the restarted one answers Recommendations and Quotes
  from the new generation at once. A deploy whose scorer publishes no such
  generation within three minutes rolls back rather than start a `flip web`
  that would answer unavailable (`docs/deployment.md`).
- **Same host first.** Moving the scorer to another host later changes only the
  transport. That move needs signed generations, because a tampered Snapshot
  steers users' gold; on one host, file ownership is the integrity boundary.
  The move, its host and its transport are not decided here.

## Considered options

- **Keep the cycle in `flip web` and make it cheaper.** Building series from
  `market.db` instead of about 2,080 timeseries GETs is worth doing either way,
  but the cycle's CPU and garbage stay in the request process.
- **Lower the cycle's priority inside `flip web`.** Go has no goroutine
  priority. On one vCPU, yielding cooperatively slows the cycle without putting
  requests first.
- **Keep `market.db` reads for on-demand Quotes.** Generations stay smaller,
  but `flip web` keeps a `market.db` handle, so `market.db` and the collector
  stay on the web host and the off-host move is ruled out.
- **Score off-host now.** It brings more CPU, but it adds signing, transport,
  and a second host to deploy and monitor before the seam has run on one host.
- **Serverless or scheduled CI (Lambda, Cloud Run, Workers, GitHub Actions
  cron).** The scorer reads `market.db` from disk and needs about a minute of
  sustained CPU every five minutes, and Actions cron starts late.

## Consequences

- **The host's memory need doesn't shrink.** On one host the cycle's peak
  moves to another process but stays inside the 1 GiB. The memory gate must
  count the scorer's resident and swapped memory with `flip-web`'s. Otherwise
  the load test would pass only because it stops seeing the cycle, which the
  maintainer's 2026-10-31 direction on #486 rules out. `flip web` gains a heap
  sized for requests, and its collections no longer pay for cycle garbage.
- **Freshness bounds the scorer's priority.** The scorer must yield the vCPU to
  requests, yet each cycle must still finish inside its 300 s interval while
  requests saturate the CPU. A cycle that doesn't makes every Recommendation
  unavailable. `Nice=19`, which suits the backup, can starve the scorer under
  sustained load. The load test's cycle gate settles the unit's CPU weight.
- **Restarting `flip web` no longer waits for a cycle.** It loads the newest
  generation at startup. A deploy or crash then answers Recommendations
  immediately, instead of `not_ready` until its first cycle ends (1m11s after
  the 2026-10-31 deploy). A generation older than two intervals is still
  refused. Loading at startup alone does not cover a release that moves or
  reformats generations: on 2026-11-01 two deploys started `flip web` over an
  empty directory and answered 503 for 46–47 s. The deploy's wait for a
  servable generation, above, covers both.
- **`market.db` stays in the host's page cache** until the scorer moves
  off-host; the split alone frees none of it.
- **Generations get larger.** Carrying every listed item's measurement makes
  the file, and the copy `flip web` holds in memory, larger than the admitted
  Snapshot alone. Measure the size before fixing the format.
- **The split doesn't fix the rest of the tail.** The 2026-10-31 soak's p95 was
  309 ms outside cycles and backups and 392 ms during them. The split targets
  that gap and the memory peaks; the remaining tail needs other work (#491).
- **Research commands are unchanged.** `flip explain`, `grade`, `backtest` and
  `calibrate-fill` still fetch and score in-process through the same pipeline.
  Model changes stay auditable through `evaluate.Evaluate` and `flip explain`.
- **Two units to run everywhere.** Deploys restart both. The e2e harness,
  `tools/qa` and the load test start the scorer beside `flip web`.
