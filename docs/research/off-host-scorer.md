# Moving the market scorer off the web host

Research for [#505](https://github.com/zachjustice/quality-flipping-algorithm/issues/505).
[ADR 0021](../adr/0021-score-the-market-outside-flip-web.md) put the scheduler
cycle in its own process, `flip scorer`, on the web host. This note works out
what moving that process to a second host would take, and recommends a host, a
transport and a signing scheme. Nothing here is built.

Every provider page was read on **2026-11-04**; the access date is not repeated
on each link. Prices exclude VAT. Repository facts link the file or issue that
holds them.

## Recommendation

**Move the scorer, but not yet.** Do it in the order of the follow-up tickets
below, and only after the measurements in ticket A confirm the estimates here.

- **Host: a second DigitalOcean Basic droplet** (Regular CPU, 1 vCPU, 1 GiB,
  25 GiB SSD, 1,000 GiB transfer, $6/month) in the web host's region. It runs
  the same linux/amd64 binary, uses the provider and billing the operator already
  has, and costs $72 a year. Hetzner's CX23 (2 vCPU, 4 GB, €5.99) gives more for
  the money but was listed as not available on the day I checked, and only in
  the EU. Oracle's Always Free A1 costs nothing, but Oracle can reclaim it,
  capacity is not guaranteed, and it needs an arm64 build. That is too much
  risk for something that sits in front of every Recommendation.
- **Transport: pull from Cloudflare R2.** The scorer overwrites one object,
  `generations/current`, every cycle. On the web host a new fetcher unit polls
  that object every 15 s with a conditional GET. It verifies each new
  generation and writes it into the existing `FLIP_GENERATION_DIR` through
  `snapshot.PublishGeneration`. `flip web`'s loader, warm restart and `/health`
  stay exactly as they are, and the public server gains no route. The cost
  stays inside R2's free tier with plenty of room (see [question 3](#3-transport)).
- **Signing: Ed25519 (Go's `crypto/ed25519`) over the whole compressed file**,
  with a key id. The private key lives only on the scorer host and in the
  password manager. The web host keeps a public-keys file that may list two
  keys during a rotation. The fetcher refuses a generation whose number is not
  above its high-water mark, and one whose score time is in the future.

**Why move.** On one 1 GiB host, the scorer and `flip web` together fail the
512 MiB memory gate at every publish: 594 MiB, with the scorer at 319 MiB
([#506](https://github.com/zachjustice/quality-flipping-algorithm/issues/506#issuecomment-6565877277)).
During a cycle, requests also still run slower: 458.5 ms p95, against at most
about 357 ms for the soak overall. A second host takes away the scorer's whole
memory peak, its CPU and `market.db`'s page cache, and gives `flip web` the
host to itself. That costs $6 a month plus one-off work: signing, transport,
a second deploy target and one more monitor.

**When to stay on one host instead.** Staying is reasonable if #506's
follow-up gets the install-time peak under 512 MiB (for example by having the
scorer release its heap before `flip web` installs, or by staggering the two),
and the in-cycle p95 gap no longer matters. A move then buys headroom rather
than fixing a failure. Whether that happens is ticket A's call, made by a
person with the production numbers in hand.

## What the scorer needs, re-derived

The ticket's figures come from the
[2026-10-31 load report](https://github.com/zachjustice/quality-flipping-algorithm/issues/463#issuecomment-6538992806),
when the cycle still ran inside `flip web`. The scorer now runs on its own
([#506, 2026-11-01](https://github.com/zachjustice/quality-flipping-algorithm/issues/506#issuecomment-6565877277)),
so its needs can be measured directly.

| Need | Ticket's summary | Re-derived |
| --- | --- | --- |
| CPU | 50–55 s of one vCPU per 300 s | Cycles took 49.9–54.9 s of **wall time** on 2026-10-31, one 76.4 s cycle during resilience, and 49.1–69.6 s on 2026-11-01. Unloaded they took 42–48 s. Wall time includes the timeseries fetch (3.3–12.9 s per cycle), which mostly waits on the network. CPU time is therefore at most about 45 s per 300 s, about 15% of one vCPU, in one burst a minute long. CPU seconds per cycle were never recorded; ticket A records them. |
| Memory | a peak a little under 400 MiB | 400.1 MiB was **`flip web`'s** whole peak on 2026-10-31, including about 150 MiB of request serving. The cycle added 135–230 MiB to it. Measured alone, the scorer peaks at **322 MiB** resident plus swapped and falls to about 95 MiB before the next cycle. Its unit sets `GOMEMLIMIT=320MiB` ([unit](../../deploy/systemd/flip-scorer.service)). A host for the scorer, the collector and the OS needs about 512 MiB, so 1 GiB is enough. |
| Disk | `market.db`, about 10 MB/day, no retention | A local `market.db` holding 81 days of `/5m` windows (2026-08-05 to 2026-10-25, 38.5 M rows) is 808 MB, which is 10 MB a day. Three years would be about 11 GB. |
| Wiki calls | three bulk calls, about 2,080 timeseries GETs, the collector's `/5m` | The 1,024–1,043 admitted items × two timesteps ≈ 2,080 per cycle, about 600,000 a day. |
| Freshness | install within 600 s | `Store` refuses a tier whose score time is more than `MaxAgeIntervals` (2) × 300 s old ([store.go](../../internal/snapshot/store.go)). |
| **New: outbound transfer** | — | One generation per 300 s is 8,640 a month. At 27.4 MiB uncompressed that is about 248 GB a month, and about 130 GB compressed ([question 4](#4-generation-size)). The web host's ingress is free on DigitalOcean. |

## 1. Hosting

### Oracle Cloud Always Free, Ampere A1

Sources: [Always Free resources](https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier_topic-Always_Free_Resources.htm),
[Free Tier overview](https://docs.oracle.com/en-us/iaas/Content/FreeTier/freetier.htm),
[Oracle Cloud Free Tier](https://www.oracle.com/cloud/free/) (accessed
2026-11-04).

- **Limits.** "All tenancies get the first 1,500 OCPU hours and 9,000 GB hours
  per month for free for VM instances using the VM.Standard.A1.Flex shape …
  For Always Free tenancies, this is equivalent to 2 OCPUs and 12 GB of memory."
  Up to 200 GB of block storage (minimum boot volume 47 GB) and 10 TB a month
  of outbound data. "You can provision Always Free Autonomous AI Databases and
  compute instances only in the home region."
- **Idle reclamation.** "Idle Always Free compute instances may be reclaimed
  by Oracle." An instance counts as idle if, over 7 days, "CPU utilization for
  the 95th percentile is less than 20%", "Network utilization is less than
  20%" and "Memory utilization is less than 20% (applies to A1 shapes only)".
  The scorer would use about 400 MiB of 12 GB (3%) and little network, so only
  the CPU test keeps it alive. One busy minute in five would probably keep the
  95th percentile above 20%, but that depends on how Oracle samples, which the
  page does not say. Neither page says whether a Pay As You Go upgrade exempts
  an instance from reclamation.
- **Capacity.** An "out of host capacity" error "indicates a temporary lack of
  Always Free shapes in your home region". Oracle suggests another
  availability domain, waiting, or upgrading to Pay As You Go. Capacity is not
  guaranteed at signup, and it is not guaranteed again when a rebuild needs a
  new instance.
- **Account termination.** At the end of the trial, "your account remains
  active. There is no interruption to the availability of the Always Free
  Resources". Over-provisioned A1 instances, however, "are disabled and then
  deleted after 30 days, unless you upgrade". Oracle's public Free Tier page
  also says that an account left idle for 30 days or more may be deemed
  abandoned and become eligible for suspension or termination; failure to keep
  the required contact and billing information accurate and valid, creating or
  attempting to create multiple free accounts, or failure to comply with the
  Cloud Services Agreement may also result in suspension or termination. This
  is an account-level availability risk independent of instance reclamation.
- **Cost:** $0, or Pay As You Go with the free allowance still applied.
- **Meets the needs?** On paper, comfortably: 2 OCPUs, 12 GB.
- **What fails first:** the account and the capacity, not the machine. A
  reclaimed or suspended instance means a scorer rebuild with no capacity
  guarantee, while Recommendations stay unavailable.

### Hetzner Cloud

Sources: [Cost-Optimized](https://www.hetzner.com/cloud/cost-optimized/),
[Regular Performance](https://www.hetzner.com/cloud/regular-performance/).

| Plan | vCPU | Arch | RAM | Disk | Traffic | €/month | Locations |
| --- | --- | --- | --- | --- | --- | --- | --- |
| CX23 (Cost-Optimized) | 2 | Intel/AMD | 4 GB | 40 GB | 20 TB | 5.99 | eu-central (FSN, NBG, HEL) |
| CAX11 (Cost-Optimized) | 2 | Ampere (arm64) | 4 GB | 40 GB | 20 TB | 6.49 | eu-central |
| CPX02 (Regular) | 1 | AMD | 1 GB | 20 GB | 20 TB (EU) / 0.5 TB (AP) | 6.49 | eu-central, ap-southeast |
| CPX11 (Regular, US) | 2 | AMD | 2 GB | 40 GB | 1 TB | 17.99 | us-east (ASH), us-west (HIL) |

- On the access date the Cost-Optimized page marked CX23 and CAX11 "not
  available". The page explains that its older hardware means "the number of
  available servers is limited." Prices are shown "incl. IPv4". Extra EU
  traffic costs €1.00 per TB.
- **Meets the needs?** CX23 and CAX11 do, with room to spare. CPX02 fits the
  memory need with no headroom for growth. US servers cost three times as much.
- **What fails first:** being able to buy one. The cheap plans are rationed,
  EU only, and need a new provider account. After that, the 40 GB disk at 10 MB
  a day, in about ten years.

### DigitalOcean (the current provider)

Sources: [Droplet pricing](https://www.digitalocean.com/pricing/droplets),
[bandwidth billing](https://docs.digitalocean.com/platform/billing/bandwidth/),
[VPC](https://docs.digitalocean.com/products/networking/vpc/).

- Basic Regular CPU: 512 MiB / 1 vCPU / 500 GiB transfer / 10 GiB for $4; **1 GiB
  / 1 vCPU / 1,000 GiB / 25 GiB for $6**; 2 GiB / 1 vCPU for $12. Basic droplets
  are "ideal for bursty applications that can handle variable levels of CPU",
  which fits one busy minute in five.
- Transfer "is pooled cumulatively across all Droplets at the team level", and
  overage costs "$0.01 per GiB". Inbound is free. VPC traffic "doesn't count
  against bandwidth usage".
- The production host is already a DigitalOcean droplet (`DO-Regular`, x86_64,
  in the [load report](https://github.com/zachjustice/quality-flipping-algorithm/issues/463#issuecomment-6538992806)).
  The scorer would use the same image, tooling, region and build.
- **Meets the needs?** The $6 plan does: about 512 MiB used of 1 GiB, about
  15% of a vCPU, 25 GiB of disk (about six years at 10 MB a day). Its 1,000 GiB
  of transfer covers the generation uploads (about 130 GB compressed) several
  times over. The $4 plan's 512 MiB does not.
- **What fails first:** memory headroom. A cycle that grows (more items,
  series built from `market.db`) passes 1 GiB before anything else runs out.
  Moving up to 2 GiB costs $12.

### arm64

Releases build `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` on the self-hosted macOS
ARM64 runner ([deploy.yml](../../.github/workflows/deploy.yml)). Oracle A1 or
Hetzner CAX would need a second, linux/arm64 artifact:

- The build itself is trivial. `modernc.org/sqlite` is pure Go and lists
  linux/arm64 as supported ([pkg.go.dev](https://pkg.go.dev/modernc.org/sqlite)),
  so `GOARCH=arm64` is enough. The deploy needs a second artifact and to know
  which host gets which.
- Floating point can differ between architectures. The Go spec says "an
  implementation may combine multiple floating-point operations into a single
  fused operation … and produce a result that differs"
  ([spec](https://go.dev/ref/spec#Arithmetic_operators)). Go fuses
  multiply-add on arm64, but not on baseline amd64. An arm64 scorer could then
  produce Snapshots that differ in the last bits from what `flip web` computes
  on amd64 for an on-demand Quote, or from `flip explain` on an amd64 machine.
  CI already runs the suite on darwin/arm64 (every job in
  [pr-ci.yml](../../.github/workflows/pr-ci.yml) runs on the macOS ARM64
  runner), so arm64 itself is tested. What would be new is mixing
  architectures in production. An amd64 scorer host avoids the question.

## 2. Wiki API from a second IP

From the wiki's [Real-time Prices](https://oldschool.runescape.wiki/w/RuneScape:Real-time_Prices) page:

- User agent: "Please set a descriptive User-Agent! This is the only thing we
  ask! If you're using automated tooling to scrape the wiki's APIs, please set
  a User-Agent that describes what you're using it for, and if you're willing,
  some sort of contact info (like an email or Discord)." It goes on: "We
  currently pre-emptively block the following user-agents, and may add more:
  python-requests, Python-urllib, Apache-HttpClient, RestSharp, Java/{version},
  curl/{version}".
- Rate: "We do not explicitly ratelimit any of the endpoints, and we do our
  best to cache the responses at multiple levels. However, we reserve the right
  to limit access to anyone, if their usage is so frequent that it threatens
  the stability of the entire API."
- Bulk vs per-item: "There's almost no scenario where you should be using the
  `id` parameter to loop over every item. If you need to get all 3700 item
  prices, don't hit us with 3700 API requests – just don't use the `id`
  parameter."
- Pipelines: "If you're planning to use this for some sort of real-time
  pipeline, please come talk to us in the #api-discussion channel on our
  Discord."

What a second IP changes:

- **Total traffic does not change.** The scorer and the collector move their
  calls to the new IP. `flip web` keeps only on-demand Quote timeseries calls.
  The wiki sees the same volume, split over two addresses.
- **The user agent must go with them.** `config.UserAgent` defaults to
  `quality-flipping-algorithm/1.0 - contact: …` ([config.go](../../internal/config/config.go)),
  and the market processes read their own `config.yaml`. The new host must not
  fall back to a blocked default. `flip`'s client sets the configured agent on
  every request ([wiki.go](../../internal/wiki/wiki.go)).
- **The per-item loop is the real exposure, with or without a move.** About
  2,080 `id=` timeseries GETs per cycle is what the guidance asks people not to
  do. It covers about a quarter of the listed items rather than all of them,
  but at a real-time pipeline's cadence. Building series from `market.db`
  (a separate idea, out of scope here) is the fix. Moving makes the traffic
  easier to tell apart, not larger. Talking to the wiki first ([ticket
  B](#b-human-tell-the-osrs-wiki)) is the cheap insurance: a block on the
  scorer's IP makes every Recommendation unavailable.

## 3. Transport

### Pull from Cloudflare R2

Sources: [R2 pricing](https://developers.cloudflare.com/r2/pricing/),
[R2 limits](https://developers.cloudflare.com/r2/platform/limits/),
[API tokens](https://developers.cloudflare.com/r2/api/tokens/),
[lifecycles](https://developers.cloudflare.com/r2/buckets/object-lifecycles/).

The free tier is "Storage: 10 GB-month / month, Class A Operations: 1 million
requests / month, Class B Operations: 10 million requests / month, Egress (data
transfer to Internet): Free". PutObject and ListObjects are Class A;
GetObject and HeadObject are Class B; DeleteObject is free. Paid rates are
$4.50 per million Class A, $0.36 per million Class B and $0.015 per GB-month.

Costed for a 30-day month: one object, `generations/current`, overwritten each
cycle, and one fetcher per `flip web`:

| Poll interval | Class A (PUT) | Class B (GET, mostly 304) | Storage | Egress | Cost |
| --- | --- | --- | --- | --- | --- |
| 15 s (recommended) | 8,640 (0.9% of free) | 172,800 + 8,640 = 181,440 (1.8%) | 1 object, ≤ 29 MB, about 0.03 GB-month | about 130 GB, free | $0 |
| 5 s | 8,640 | 527,040 (5.3%) | same | same | $0 |
| 1 s | 8,640 | 2,600,640 (26%) | same | same | $0 |

- Overwriting one key keeps storage at one object. Keeping every generation
  under a unique key would leave about 288 objects a day. Lifecycle rules work
  in whole days, and objects go "typically … within 24 hours" after they
  expire, so about 4–8 GB would sit in the bucket at any time, compressed.
  That is close to the 10 GB free storage, and more if backups use the same
  account. Overwriting is cheaper and simpler.
- R2 allows "1 per second" concurrent writes to one key, against one write
  per 300 s here. The largest single PUT is 5 GiB.
- If backups already publish to R2 on the same account, they add about 3.3 GB
  (48 hourly and 30 daily artifacts of about 42 MB) and about 50 Class A
  operations a day. Together they still fit the free tier. Which provider the
  backups use is a production fact: [ticket C](#c-human-provider-terms-and-the-web-hosts-region).

**Latency.** A Snapshot is stale once its score time is 600 s old, and the
next one is scored 300 s after it. Each generation therefore has about
300 s, minus the time from score to publish (a cycle's tail, under 70 s so
far), to be installed before its predecessor ages out: a budget of about
230 s. The pull path spends gzip and Ed25519 on 28 MB (seconds at most), the
upload, up to 15 s waiting for the next poll, the download, and the existing
install (under 1 s, [generations.go](../../internal/tradelog/web/generations.go)).
That comes to about 20–30 s, roughly a tenth of the budget. Ticket A measures
the compression and upload.

**Attack surface.** The public server gains nothing: the fetcher only makes
outbound requests. The web host holds an **Object Read only** token scoped to
the bucket, which can read only public market data. The scorer host holds an
**Object Read & Write** token. That token can also overwrite and delete, and
R2 cannot scope it more narrowly by prefix or by client IP. What the token
can do no longer matters for integrity, because every generation is signed: a
leaked write token lets someone delete or replace `current`, which only makes
Recommendations go stale. An unsigned or replayed generation is refused (see
[question 5](#5-integrity)).

**Fit with the off-host store seam.** The backup publisher
([journal-backup.md](../journal-backup.md#5-publish-off-host)) sends only a
conditional create (`If-None-Match: *`). Its host credential is meant to create
objects only, though on R2 that is already a convention rather than something
the provider enforces. Generations need different properties: only the newest
matters, history is worthless, and rollback is stopped by the fetcher's
monotonic number rather than by the store refusing overwrites. So:

- Reuse the seam's SigV4 request signing and configuration pattern, with a
  separate set of variables (`FLIP_GENERATION_S3_*`) and a separate bucket.
- Add one unconditional PUT for the scorer, and one conditional GET
  (`If-None-Match: <etag>`) for the fetcher. The backup path stays
  create-only, and its rule that "`flip` itself has no way to read the bucket"
  holds for the backup bucket; the generation bucket is a different
  credential and bucket.
- Generations need no encryption. Backups are encrypted with age because the
  journal is private; generations are public market data.

### Push to a new route on `flip web`

- **Latency** is the best possible: one upload, installed on receipt.
- **Attack surface.** It is a new authenticated write route on the public
  server, which ADR 0021 avoided by keeping file ownership as the boundary.
  It has to authenticate before reading a 28 MB body, or anyone can make
  `flip web` buffer large uploads. That means a bearer token or mTLS in front
  of the signature check, a body cap, and a rate limit. It also puts the
  install-time memory spike (#506) on the request path.
- **Coupling.** A push that lands while `flip web` is restarting is lost, so
  the scorer needs retries. The deployment runs "one `flip web` per journal",
  so the scorer would need to know every receiver. A warm restart still needs
  the generation on disk, so the route would write into
  `FLIP_GENERATION_DIR` anyway.
- **Seam fit.** None. It is new server code, unlike the existing S3 client.

A variant, if both droplets share a DigitalOcean VPC, is for the web host to
pull straight from the scorer over the private network: no third party and no
cost. It ties the design to one provider and region, and puts a listener on
the scorer host. Keep it as the fallback if R2 is ruled out.

**Verdict: pull from R2.** It needs no route, costs $0, works from any host,
and reuses existing code. Its latency is a small part of the budget.

## 4. Generation size

**Estimate from the contents in ADR 0021.** The format
([file.go](../../internal/snapshot/file.go)) stores each float as 8 raw IEEE-754
bytes, each bool as one byte, and integers and lengths as varints. A
`HourMeasurement` is four floats and a bool, 33 bytes.

| Part | Count | Bytes |
| --- | --- | --- |
| `Listed`: every listed item's Prefilter measurement over up to 168 h | 4,674 items × ≤ 168 h × 33 B | ≤ 25.9 MB, less where items have hours missing |
| Admitted measurements, written once and shared by every tier (`MeasurementsOf`) | about 1,030 × ≤ 168 × 33 B | ≤ 5.7 MB |
| Evaluations, four tiers × about 1,030 items, with quotes and checks | about 4,100 | a few MB |
| Names, ids, header, checksum | | < 0.2 MB |
| **Total** | | **about 26–32 MB** |

**Measured:** production's `current` was **28,684,418 bytes (27.4 MiB)** on
2026-11-01 ([#506](https://github.com/zachjustice/quality-flipping-algorithm/issues/506#issuecomment-6565877277)).
The estimate holds.

**Compression, estimated locally.** I rebuilt only the `Listed` part, the
largest, from a local `market.db` (the 168 h ending 2026-10-25). I priced hours
by `/5m` VWAP rather than the production quantiles, encoded 4,456 items and
543,066 hours as `file.go` would, and compressed the 18.1 MB result:

| Codec | Bytes | Ratio |
| --- | --- | --- |
| none | 18,067,012 | 1.00 |
| gzip -6 | 9,454,526 | 0.52 |
| gzip -9 | 9,328,870 | 0.52 |
| zstd -3 | 9,465,020 | 0.52 |
| zstd -19 | 8,786,222 | 0.49 |
| xz -6 | 8,587,284 | 0.48 |

Ratios, spreads and margins are close to incompressible as float bits.
Volumes stored as integral floats and empty hours compress well. Splitting
the bytes into planes made it worse (gzip 0.54). So expect about **14–15 MB per
generation with gzip** (Go's standard library, no new dependency). zstd or xz
save another 1–2 MB at the cost of a dependency or CPU time, which isn't worth
it.

One possible saving: if an admitted item's tier measurement is the same as its
`Listed` entry, the format could point at `Listed` rather than store it again,
dropping up to 5.7 MB (about 20%) before compression. Ticket A checks whether
they are identical.

**What to measure on production** ([ticket A](#a-human-measure-on-the-production-host)):
`wc -c` of `current`, then `gzip -6 -c current | wc -c` and `zstd -3 -c current | wc -c`
with `time`, on several generations across a day, because item counts and
missing hours vary. Also time an Ed25519 sign and verify of the compressed
file.

## 5. Integrity

**Scheme.** Append a signature trailer to the compressed generation:

```text
gzip(generation file as written today)   the existing header still names the format version
key id      8 bytes   first 8 bytes of SHA-256(public key)
signature   64 bytes  Ed25519 over: "flipgen-sig-v1\x00" || key id || the gzip bytes
```

Go's `crypto/ed25519` is in the standard library. The domain-separation prefix
stops a signature made for anything else from being accepted here. The fetcher
checks the trailer **before** it decompresses or decodes anything, so an
unauthenticated byte never reaches the decoder.

**Keys.**

- **Private key**: on the scorer host only, in
  `/etc/flip-market/generation-signing.key`, mode 600 and owned by
  `flip-market`. It is passed to the unit with systemd `LoadCredential=` so the
  key file isn't readable from the scorer's working directory. Create it on a
  trusted machine and keep a copy in the password manager beside `web.env`, so
  a scorer-host rebuild needs no change on the web host. Never put it in R2,
  CI, or the repository.
- **Public keys**: `/etc/flip/generation-keys.txt` on the web host, one
  `KEYID ed25519-public-key` per line, `#` comments allowed. This follows the
  backup's recipients file and, like it, should refuse a line that holds a
  private key. Public keys are not secret, so the file could ship in the
  release's `deploy/` directory instead. Keeping it in `/etc/flip` means a
  rotation needs no deploy.
- **Rotation without a flag day** (as for the backup identity in
  [journal-backup.md](../journal-backup.md#4-rotate-the-identity)):
  1. Add the new public key below the old one.
  2. Switch the scorer to the new private key.
  3. Once a generation signed with the new key has been installed, remove the
     old public key.

  If the private key may have leaked, remove its public key at once and accept
  that Recommendations are unavailable until the new key signs a cycle (five
  minutes at most).

**Replay and rollback.**

- **Generation numbers.** The fetcher writes through `PublishGeneration`,
  which already refuses a number at or below the directory's `published`
  high-water mark and persists that mark across restarts. `Store` drops a
  not-newer generation in memory as well. So neither a replay of `current`
  nor an attacker restoring an old copy is installed.
- **Numbers across scorer rebuilds.** A rebuilt scorer host starts with no
  `published` file and would restart at 1, which the web host then refuses
  forever. Raise the floor so the next number is
  `max(last + 1, score time in Unix ms)`. That stays monotonic while clocks
  move forward, and a rebuild needs no copied state. Alternatively, have the
  scorer read the number of the remote `current` at startup.
- **Score time.** Staleness compares the scorer's score time with the web
  host's clock. Across two hosts this needs NTP on both, and the fetcher should
  refuse a generation scored more than 60 s in the future. Without that, a
  signed but future-dated generation, from a stolen key or a scorer clock gone
  wrong, would stay "fresh" past the 600 s rule. A replay of an old
  generation that is still newer by number is already ruled out above. A
  correctly signed old generation is refused as stale once its score time is
  600 s old.

**What a bad generation could do to players' gold.**

- **Tampered.** A Snapshot's evaluations are the Recommendations: which item,
  the buy and sell prices, and how many. A forged one could steer every paid
  player to buy an item at an inflated price, in quantities up to their buy
  limit and capital, or to sell below market. Whoever controls the
  generation can sell into that demand. That is direct, many-player gold loss
  with a profit motive behind it. Forged `Listed` measurements would also
  skew on-demand Quotes. This is why ADR 0021 requires signing before any
  off-host move.
- **Replayed or rolled back.** Prices up to ten minutes old, at most, under
  the staleness rule. On a fast-moving item that is a bad price rather than a
  catastrophe. The number check stops even that.
- **Forged "failed" or "partial" generation, or a deleted object.**
  Availability only: Recommendations answer unavailable, and nobody loses gold.
  Signing covers the failed and partial outcomes too, so that a stolen R2
  token can only stop generations, not report a false failure.

**Public data, so integrity without confidentiality.** Nothing changes in the
scheme above. What changes is what we can leave out:

- no encryption, unlike the age-encrypted backups;
- the web host's R2 token may be read-only and low-value;
- the public keys can be published freely;
- TLS to R2 is welcome but is not the integrity boundary.

An HMAC would also provide integrity, but every verifier would then hold the
signing secret. A compromised web host could forge generations for any other
`flip web` process. Asymmetric signatures keep the web host secret-free for
this purpose.

## 6. Operations

**Deploying a second host from CI.** [deploy.yml](../../.github/workflows/deploy.yml)
deploys one host through the `production` environment's `DEPLOY_HOST`,
`DEPLOY_HOST_KEY` and `DEPLOY_SSH_KEY`. `deploy-release.sh` restarts every
non-oneshot `flip-*` unit the release ships.

- **Targets.** Add a second job, or a matrix entry, for the scorer host, with
  its own environment (`production-scorer`) holding its own host, pinned key
  and deploy key. It shares the `production-deploy` concurrency group so the
  two never interleave. The same release tarball works for both because the
  architecture is the same, which is one more reason for an amd64 host.
- **Roles.** Each host needs to know which units it runs: the scorer host runs
  `flip-scorer` and `flip-collect`, and the web host runs `flip-web`, Caddy,
  backup and the new fetcher. A role file in `/etc/flip` read by
  `deploy-release.sh` would do it. `shipped-changes.sh` compares per host, so a
  web-only change can skip the scorer.
- **Order and format changes.** A deploy that changes the generation layout
  digest changes the format. The old `flip web` refuses a new-format file and
  keeps serving its installed generation until that goes stale (600 s from its
  score time). So deploy the **scorer host first and the web host
  immediately after**, inside that window. A rollback is the reverse and has
  the same window. A failed web deploy, or one more than about five minutes
  later, leaves Recommendations unavailable until it completes. That matches
  the one-host deploy's behaviour today ("the first deploy of the scorer waits
  for its first cycle").
- **Health checks.** Today's deploy waits for `/health` through local Caddy.
  The scorer host has no `/health`. Its deploy should wait for a successful
  publish, which it can see as a new `published` number or as the fetcher's
  install on the web host.

**Monitoring beyond `/health`.** `/health` answers 503 once generations stop,
but it cannot say why.

- **Scorer heartbeat**: a dead-man's switch (healthchecks.io, as for backups)
  pinged after each successful R2 upload, with a 10-minute grace period. If it
  is quiet while `/health` is 503, the scorer or its host is the cause; if it
  pings while `/health` is 503, look at the transport or the web host.
- **Refused signatures alert at once**: a fetcher log line on a bad signature,
  unknown key id or not-newer number. Those mean tampering or a broken
  rotation, not ordinary staleness.
- **Scorer host resources**: disk (`market.db` has no retention), memory and
  swap during cycles, and CPU steal on the shared vCPU.
- **Wiki responses**: 403 or 429 counts from the scorer's IP. A block would
  look like failed cycles.

**Failure modes.**

| Failure | Effect | Recovery |
| --- | --- | --- |
| Scorer host down | No new generations. Recommendations keep answering from the last one until 600 s after its score time, then answer `stale`. Every other route is unaffected. Same as a stopped scorer today. | The heartbeat alerts. Restart or rebuild the host; the number floor and the key copy mean the web host needs no change. |
| Partition between scorer and R2, or web and R2 | Same as above from the players' view. | The heartbeat tells the two sides apart. Nothing to repair once the network heals. |
| Partition between scorer and wiki | The cycle fails and publishes a failed generation, so Recommendations answer unavailable at once, as today. | Self-healing. Check the wiki's error responses for a block. |
| R2 outage | Stale after ≤ 600 s for as long as it lasts. | None automatic. If outages recur, the VPC pull above is the fallback. |
| Bad signature or key mismatch | Fetcher refuses, the last good generation ages out, the alert fires. | Fix the rotation, or treat it as an incident. |
| Clock skew | Generations look older or newer than they are. | NTP on both hosts, and the 60 s future bound. |

**Rebuilding `market.db` on a new host.**

- **Copy first.** Production's `market.db` is about 10 MB a day since
  collection began, so in the hundreds of MB. A consistent copy (`sqlite3
  market.db ".backup copy.db"`, or `VACUUM INTO`) sent over SSH takes minutes.
  It keeps every window, so the cutover Snapshot matches the old one.
- **Backfill if there is no copy.** `flip collect --backfill-hours 168` fetches
  each missing `/5m` window one bulk call at a time, in sequence
  ([collect.go](../../cmd/flip/collect.go)). 168 h is 2,016 windows. At 0.5–1 s
  per call that is about 17–34 minutes, and the first cycle then builds the
  168 h rollup (25.4 s on 2026-10-31). These are bulk calls, which the wiki's
  guidance doesn't object to. The wiki page does not say how far back `/5m`
  history goes. The local database holds windows back to 2026-08-05, which
  suggests at least about 80 days, but I haven't checked that. Ticket A times a
  real backfill.
- **Never publish from a thin `market.db`.** With fewer than 24 hours of
  history, items take the Prefilter's single-snapshot path. The scorer would
  publish a valid but different Snapshot. A new scorer must reach 168 h of
  history before its generations replace the old host's.

## 7. Rejected options, rechecked

All four still fail. The reasons are the same as before, now with sources.

- **AWS Lambda** ([quotas](https://docs.aws.amazon.com/lambda/latest/dg/gettingstarted-limits.html)).
  "Lambda is designed for short-lived compute tasks that do not retain or rely
  upon state between invocations". `/tmp` is 512–10,240 MB per execution
  environment and does not persist. The function timeout is 900 s, and "at
  1,769 MB, a function has the equivalent of one vCPU". A 1-minute cycle fits
  the timeout. `market.db` and the collector's every-five-minutes writes do
  not: they would need EFS or a download of hundreds of MB on every
  invocation. Lambda MicroVMs cap execution at 8 hours, so they are not a
  long-running host either.
- **Google Cloud Run** ([jobs](https://docs.cloud.google.com/run/docs/create-jobs),
  [container contract](https://docs.cloud.google.com/run/docs/container-contract)).
  Jobs may now run up to 168 hours. However, the filesystem "is an in-memory
  file system, so writing to it uses the instance's memory", and "data written
  to the file system doesn't persist when the instance stops". Mounting NFS
  from inside the container is unsupported. `market.db` would live in RAM and
  be lost each week.
- **Cloudflare Workers** ([limits](https://developers.cloudflare.com/workers/platform/limits/)).
  Cron Triggers get "30 seconds" of CPU for intervals under an hour on the paid
  plan (10 ms on free), and 128 MB of memory per isolate. A cycle needs about
  45 s of CPU and 322 MiB. There is no local disk for SQLite.
- **GitHub Actions cron** ([events](https://docs.github.com/en/actions/reference/workflows-and-actions/events-that-trigger-workflows)).
  "The shortest interval you can run scheduled workflows is once every 5
  minutes." The `schedule` event "can be delayed during periods of high loads
  … High load times include the start of every hour", and "some queued jobs
  may be dropped." A dropped or late run leaves Recommendations unavailable.
  Nothing persists `market.db` between runs. The repository's runners are
  self-hosted, so this would be the operator's Mac scoring production, which is
  worse than a $6 droplet.

## Amendments ADR 0021 would need

Record the move in a new ADR, "Score the market on its own host", that
supersedes 0021's **Same host first** bullet, rather than editing an accepted
ADR. Add a pointer in 0021. The new ADR changes:

1. **Integrity boundary.** "On one host, file ownership is the integrity
   boundary" becomes: an Ed25519 signature, checked by the web host's fetcher
   before it writes into the generation directory. File ownership remains the
   boundary from there to `flip web`.
2. **Generation numbers** "increase across restarts of either process" and
   also across rebuilds of the scorer host, floored at the score time in
   milliseconds.
3. **The file names its format version** and also carries a key id and
   signature. It is gzip-compressed on the wire.
4. **Freshness spans two clocks.** NTP on both hosts, and a generation scored
   more than 60 s in the future is refused.
5. **Consequences.** "The host's memory need doesn't shrink" and "`market.db`
   stays in the host's page cache" stop holding on the web host. The memory
   gate counts `flip web` alone there, and the scorer host gets its own
   budget. "Two units to run everywhere" becomes three units in production
   (`flip scorer`, `flip web` and the fetcher). e2e, `tools/qa` and the load
   test may keep the local-directory path.
6. **Considered options.** "Serverless or scheduled CI" stays rejected, with
   the sources in question 7.

## Draft follow-up tickets

Written out, not created. Each is marked for an agent or a human. A and B come
first; D–G depend on the go-ahead from A and on C.

### A. [human] Measure on the production host

Anything that needs production data or host access.

- Size of `current` across a day, compressed with `gzip -6` and `zstd -3`, with
  timings, and an Ed25519 sign and verify of the compressed file on the host.
- Whether admitted tier measurements are identical to their `Listed` entries
  (the possible 20% saving).
- CPU seconds per cycle: `systemctl show flip-scorer -p CPUUsageNSec` before
  and after several cycles.
- Production `market.db` size and its oldest window.
- How long `flip collect --backfill-hours 168` takes against an empty database
  in a scratch directory (bulk calls only).
- After #506's install-peak follow-up, decide whether to move at all, using
  the "When to stay" test above.

### B. [human] Tell the OSRS Wiki

Post in `#api-discussion` on the wiki's Discord. Describe the pipeline, about
2,080 per-item timeseries GETs per five minutes, the user agent and contact,
and the coming second IP. Ask whether they would rather we build series from
the collector's `/5m` data. Record the answer on this ticket.

### C. [human] Provider terms and the web host's region

- Record the droplet's region.
- Read DigitalOcean's current terms for a second droplet.
- Record whether journal backups publish to R2 or elsewhere, since the free
  tier is shared per account.
- If Oracle is still considered, record the selected account's plan, its home
  region, and how its activity will be monitored so it does not reach the
  30-day idle-account threshold. Check whether that account's Pay As You Go
  status exempts its instances from idle reclamation.
- Create nothing yet.

### D. [agent] Sign generations

- Add the Ed25519 trailer, key id and domain separation from question 5.
- Add a public-keys file (refuses private keys, allows two keys during
  rotation) and a 60 s future bound on score time.
- Floor generation numbers at the score time in ms.
- gzip on the wire.
- Write the ADR described above.
- Unit tests: tampered byte, unknown key, rotation overlap, not-newer
  number, future score time, rebuilt-scorer numbering. The local one-host path
  stays unsigned or signs with a local key; the ADR decides which.

### E. [agent] R2 transport and the fetcher

- `flip scorer` uploads each signed generation to `generations/current` when
  `FLIP_GENERATION_S3_*` is set, reusing the backup's SigV4 client.
- A new `flip generation-fetch` unit on the web host polls every 15 s with
  `If-None-Match`, verifies, and writes through `PublishGeneration` into
  `FLIP_GENERATION_DIR`.
- e2e coverage against a fake S3 endpoint: a new generation is installed, a
  tampered one is refused and Recommendations go stale, and a replayed one is
  refused.
- Update `docs/deployment.md`.

### F. [agent] Deploy and monitor a second host

- A scorer-host role in `deploy-release.sh` and a `production-scorer`
  environment in `deploy.yml`, deploying the scorer host first, then the web
  host, in the same concurrency group.
- `shipped-changes.sh` per role.
- Wait for a publish instead of `/health` on the scorer host.
- A scorer heartbeat URL pinged after each upload.
- An alert-worthy log line for refused signatures.
- Host setup and recovery docs for the scorer host, including the
  `market.db` copy procedure.
- Rehearse in the SSH test harness.

### G. [human] Provision and cut over

- Create the droplet in the web host's region, the R2 bucket and its two
  tokens, the signing key (with a copy in the password manager), the
  `production-scorer` environment secrets and the heartbeat check.
- Copy `market.db`.
- Run the remote scorer in shadow: it publishes to R2 while the web host keeps
  its local scorer, and the fetcher writes into a scratch directory. Compare a
  day of generations.
- Switch the fetcher to the live directory, stop the local scorer and
  collector, and run the #463 load test with the memory gate on `flip web`
  alone.
