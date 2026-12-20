# Combined retained worker readiness · #793

**Decision: keep both changes.** Across ten paired sequences, median elapsed
time fell from 12.293 to 7.424 s, a saving of 4.869 s (39.6%) or 1.623 s
per attempt averaged over this workload. All ten sequences won. The p90 fell
from 14.172 to 8.754 s.

Compare the original bundle-transfer worker with the combined lazy Go
compilation cache (#795, PR #803) and deferred web dependency preparation
(#794, PR #815). The earlier Go-only comparison is in the
[initial report](../README.md); #794 measured its incremental contribution
with the same Go preparation in both variants.

The original trusted input is
`42a2307fdcf6d59638878f256aafc0b66d4cb289`, with an empty synthetic commit
`96c68f26b56a14d1494cf95a20e5b71a85efabee` as the changed HEAD.
The original driver and Dockerfile use that same revision. The retained
driver uses `4b480443fbdeb44454e24fd32c2806378ead491a`, the reviewed #815
head merged into main at `169f8362`. Both images were built from the same
original trusted manifests. No application sources enter the networked
image build.

## Protocol

Run ten alternating paired sequences following one excluded warmup for each
variant. Each sequence starts three separate fresh workers through the real
worker and shell tool, using the synthetic provider in the existing
`benchmark-worker.mjs`:

- Implementation starts at the original base and runs
  `go test -count=1 -json ./internal/taxes`.
- Review starts at that base and completes the real writable shell probe.
- Fix starts at the synthetic changed HEAD, installs web dependencies and
  runs `npm run typecheck`. Control uses `npm ci --offline`, retained uses
  `agent-web-install`.

The timer starts before Git packaging. The shell probe verifies both commit
identities, reads AGENTS.md and writes/removes a scratch file in /tmp/work.
The Go and web endpoint times include all deferred dependency preparation.
Sequence time is the sum of the two check endpoints and the review shell
readiness endpoint, excluding teardown, model latency, publication and CI.
The retained non-web workloads additionally assert that npm cache and
node_modules are absent. The retained web workload checks that no cache copy
was necessary for the matching snapshot installation.

The supervised Docker engine runs in a dedicated Colima profile with 2 CPUs,
4 GiB and no host mounts. All workers use the same 2 CPU, 4 GiB, 3 GiB tmpfs
limits and read-only images. Host tool versions are Homebrew Git 2.54.0,
Node 25.9.0, Colima 0.10.3, Docker CLI 29.10.1; host Apple arm64.
The guest engine is Docker 29.5.2 and reports 4,094,382,080 bytes RAM and
2 CPUs. Both image probes returned Linux arm64, Git 2.39.5, Node 22.24.0,
npm 10.9.9, Go 1.26.12.

| Image | ID (SHA-256) | Inspect bytes | Build (s) | Cached probe (s) |
|---|---|---:|---:|---:|
| Original | dda1091048dcc64c72dde6b70287ccd98fdef1a3a5d20aa3b591d50f25896ea2 | 522728541 | 32.155 | 0.122 |
| Retained | 3233987ab56d19d038c11d4507762d339a1ef089cf720eb680856a8cd21af441 | 597580299 | 41.755 | 0.137 |

Only the original build downloaded the base image. These single build and
probe observations describe setup cost, not paired speedups. The retained
image adds 74.9 MB of inspect size. Docker system df reported 2.21 GB for
the original and 2.60 GB for retained, with a shared 1.222 GB base, 983.3 MB
and 1.375 GB of unique disk use respectively. These observations exclude
worker tmpfs and Docker VM overhead.

## Reproduction

Use an isolated disposable checkout, a fresh profile whose name is unused,
and the trusted retained benchmark script. The following commands assume
`root` is a trusted repository clone containing both driver revisions.

```bash
set -euo pipefail
dir=$(mktemp -d)
cd "$dir"
colima start --profile coord793final --cpu 2 --memory 4 --disk 16 \
  --mount none --activate=false --ssh-config=false --port-forwarder none
export DOCKER_CONTEXT=colima-coord793final
git clone -q --no-local --no-tags --single-branch "$root" work
git -C work checkout -q --detach 42a2307fdcf6d59638878f256aafc0b66d4cb289
git -C work update-ref refs/remotes/origin/main HEAD
git -C work -c user.name=fixture -c user.email=worker@example.invalid \
  commit -q --allow-empty -m 'synthetic review head'
mkdir -p control retained context/web context/e2e
git -C "$root" archive 42a2307fdcf6d59638878f256aafc0b66d4cb289 .github/scripts | tar -x -C control
git -C "$root" archive 4b480443fbdeb44454e24fd32c2806378ead491a .github/scripts | tar -x -C retained
cp work/go.{mod,sum} context/
cp work/e2e/go.{mod,sum} context/e2e/
cp work/web/package{,-lock}.json context/web/
for variant in control retained; do
  cp "$variant/.github/scripts/agent.Dockerfile" context/Dockerfile
  docker build --iidfile "$variant.id" context
  node "$variant/.github/scripts/worker-runtime.mjs" "$(cat "$variant.id")"
  node -e '
    const [name,driver,image] = process.argv.slice(1)
    const extra = name === "retained"
      ? "test ! -e /tmp/home/.npm-seeded; test ! -e /tmp/home/.npm; test ! -e web/node_modules; "
      : ""
    const install = extra ? "agent-web-install" : "npm ci --offline"
    const tasks = {first:extra+"go test -count=1 -json ./internal/taxes"+(extra?"; test ! -e /tmp/home/.npm":""),
      repeat:extra,
      changed:"cd web; time "+install+"; npm run typecheck"+(extra?"; test ! -e /tmp/home/.npm-seeded":"")}
    console.log(JSON.stringify({name,driver,image,tasks,context:process.env.DOCKER_CONTEXT}))
  ' "$variant" "$PWD/$variant" "$(cat "$variant.id")" > "$variant.json"
done
node retained/.github/scripts/benchmark-worker.mjs work control.json retained.json > final.jsonl
colima delete --profile coord793final --force --data
```

Only delete the temporary profile created for this experiment.

## Results

All 66 attempts (60 measured and 6 excluded warmups) succeeded with no
failures, timeouts or OOMs. Host idle CPU averaged 72.7% across 48 five-second
samples and fell to a minimum of 57.5%.

Median paired savings per sequence were 4.969 s, ranging from 4.489 to
6.548 s. Median paired Go savings were 3.479 s, web savings 1.277 s and
review shell savings 34 ms. Shell readiness across all three tasks improved
slightly; the much larger Go and web gains are repeatable first-check wins.
The retained setup reduced shell-only scratch by 50,132 KiB and peak memory
by about 54 MB, Go scratch by 4,056 KiB and peak memory by about 151 MB, and
web scratch by 50,840 KiB and peak memory by about 30 MB.

The [individual timings](timings.csv) include phase timings, resource usage
and OOM counts. The [host observations](cpu.csv) report idle CPU and load
during measurement. Times in this table and the individual CSV use
milliseconds; scratch is KiB and peak memory is bytes. The benchmark task
names first, repeat and changed correspond respectively to implementation,
review and fix.

| Endpoint | Baseline median | Candidate median | Saved (%) | Baseline p90 | Candidate p90 | Faster pairs |
|---|---:|---:|---:|---:|---:|---:|
| first ready | 941.2 | 884.9 | +56.3 (+6.0%) | 1124.4 | 1053.7 | 9/10 |
| repeat ready | 939.7 | 886.8 | +52.9 (+5.6%) | 1091.2 | 1002.9 | 10/10 |
| changed ready | 922.6 | 886.5 | +36.1 (+3.9%) | 1074.1 | 1024.2 | 8/10 |
| first checked | 5069.4 | 1605.0 | +3464.3 (+68.3%) | 6144.9 | 1876.3 | 10/10 |
| changed checked | 6177.6 | 4942.7 | +1234.9 (+20.0%) | 7137.0 | 5875.1 | 10/10 |
| changed install_ms | 1304.0 | 80.5 | +1223.5 (+93.8%) | 1513.0 | 92.0 | 10/10 |
| repeat copy | 24.8 | 0.0 | +24.8 (+99.9%) | 27.2 | 0.0 | 10/10 |
| repeat scratch | 137392.0 | 87260.0 | +50132.0 (+36.5%) | 137392.0 | 87260.0 | 10/10 |
| first scratch | 195892.0 | 191836.0 | +4056.0 (+2.1%) | 195892.0 | 191836.0 | 10/10 |
| changed scratch | 368192.0 | 317352.0 | +50840.0 (+13.8%) | 368192.0 | 317352.0 | 10/10 |
| repeat peak | 168839168.0 | 114434048.0 | +54405120.0 (+32.2%) | 168960000.0 | 114536448.0 | 10/10 |
| first peak | 479848448.0 | 328712192.0 | +151136256.0 (+31.5%) | 495874048.0 | 332353536.0 | 10/10 |
| changed peak | 1005062144.0 | 975415296.0 | +29646848.0 (+2.9%) | 1013444608.0 | 997003264.0 | 9/10 |

## Isolation and disposable epic

The final retained image passed all six tests in
`.github/scripts/agent-publisher.test.mjs` on the same supervised engine,
including both restricted provider shell fixtures, per-worker Go and npm
cache sentinels, npx and npm workspace fallback, deliberate test failure,
supervised review/research/conflict resolution and publication approval.
All six disposable epic tests in `.github/scripts/afk-epic.test.mjs` passed
against the identical retained driver after #794, including an interrupted
mixed epic and review/repair cycles. These use synthetic fixtures and local
Git origins.

The temporary engine and its data were removed after the checks. No
production ticket runs took place. This comparison covers the retained
standard worker configuration. The Clove opt-in path is evaluated separately
under #810 and #811.
