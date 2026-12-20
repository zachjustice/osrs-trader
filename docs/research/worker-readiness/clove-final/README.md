# Clove opt-in worker comparison · #811

**Decision: reject enabling Clove.** The fully guarded path through the
reviewed runner saved a median 135 ms per three-worker sequence before
teardown, within the observed variation. Including the measured cleanup
cost, the sequence was 3.690 s slower (47.1%) and lost every pair. There is
no finite setup break-even at this measured operating cost. Keep the
existing explicit opt-in path available for experiments and leave the
standard worker as the default. The original-versus-retained standard
comparison in the [combined report](../final/README.md) remains the final
retained configuration.

This compares the actual merged #810 driver at
`1ee2d53f1e8efe909f2f74f41696dd13c98d803f` on both paths. The earlier #808
Clove prototype predates the guarded runner and lazy web installation.
The [prototype measurements](../clove.md) do not represent the present
guarded admission, private Git, quota and cleanup costs.

## Measurement protocol

Use the same pinned image on both paths, built from trusted manifests:
`sha256:10bb45613aeff4043510149492909551ed3ee7994078e688250ba10276a6f417`.
The chosen trusted base is `169f83622703627689f865886d1b7614ee53a10e` and the
disposable synthetic implementation HEAD is
`8a9cfaa8d39641b27fc5dba7ced54255438433c6` (an empty commit). A fresh Clove
seed is pinned to that base and image.

One excluded warmup per variant precedes ten paired rounds. Alternate
variant order each round. Every sequence uses three different fresh workers:

- Implementation starts at the base and runs
  `go test -count=1 -json ./internal/taxes`.
- Review starts at the synthetic implementation HEAD and performs only
  the real shell probe.
- Fix starts at that same HEAD and runs the web typecheck. The standard
  worker explicitly uses `agent-web-install` first. Clove checks for
  preinstalled node_modules and typechecks directly.

The benchmark starts the host monotonic timer before Git packaging. The
real worker shell verifies the exact HEAD and base, reads AGENTS.md and
writes/removes a scratch file in /tmp/work. Include all preparation and
dependency work through the first successful check. All candidate rows
assert actual Clove preparation so a fallback is never counted as Clove.
The timed harness uses synthetic review-mode provider responses to isolate
startup and first-check costs. Separate real implementation/review/fix
publication fixtures below exercise commits, patch collection and approval.

The same [benchmark](../../../../.github/scripts/benchmark-worker.mjs) is run
from a temporary trusted driver copy with the
[cleanup instrumentation](cleanup-timing.patch) applied to that copy.
Two host monotonic marks measure the real stop/remove call in the worker's
finally block; the synthetic response carries those marks after cleanup.
This changes instrumentation only. Sequence totals sum the two completed
check endpoints and the review shell endpoint. The table also sums the
three cleanup intervals, excluding stats probe, process exit, publication,
live model and CI time.

## Results

All 66 attempts (60 measured and six warmups) passed, every candidate used
actual Clove, and no timeout or OOM occurred. The 45 five-second host CPU
samples averaged 75.0% idle, minimum 53.4%. No other supervised experiment
ran during timing.

| Endpoint (ms) | Standard median | Clove median | Saved (%) | Standard p90 | Clove p90 | Faster pairs |
|---|---:|---:|---:|---:|---:|---:|
| Shell (all 30) | 942.385 | 928.816 | +13.568 (+1.4%) | 1091.762 | 1022.305 | 21/30 |
| Implementation shell | 946.588 | 860.283 | +86.305 (+9.1%) | 1054.317 | 957.857 | 10/10 |
| Review shell | 932.696 | 939.624 | -6.928 (-0.7%) | 1097.790 | 992.660 | 6/10 |
| Fix shell | 949.406 | 997.211 | -47.805 (-5.0%) | 1038.038 | 1071.857 | 5/10 |
| Implementation + Go | 1726.678 | 1634.156 | +92.522 (+5.4%) | 1873.627 | 1835.587 | 10/10 |
| Fix + web | 5024.288 | 5008.165 | +16.123 (+0.3%) | 5684.091 | 5563.894 | 5/10 |
| Cleanup (all 30) | 46.545 | 1311.169 | -1264.624 (-2717.0%) | 60.439 | 1373.607 | 0/30 |
| Sequence without cleanup | 7688.632 | 7553.934 | +134.699 (+1.8%) | 8630.107 | 8421.786 | 7/10 |
| Sequence cleanup | 139.154 | 3951.174 | -3812.020 (-2739.4%) | 150.237 | 4015.630 | 0/10 |
| Sequence including cleanup | 7827.528 | 11517.673 | -3690.144 (-47.1%) | 8780.344 | 12397.307 | 0/10 |

Paired sequence savings before cleanup had a median of 138 ms and ranged
from a 132 ms loss to a 761 ms gain. Implementation shell and Go checks
won all ten pairs, but the review and fix readiness and web gains did
not repeat consistently. The pooled shell median improved only 14 ms.
Cleanup cost increased by about 1.265 s per attempt.

The median payload fell from 22,978,560 to 30,720 bytes. The bundle and
archive phases saved time (116 to 32 ms and 11 to 5 ms), transfer fell from
51 to under 1 ms, import/ref setup from 455 to 3 ms and checkout from 111
to 4 ms. The guest registration, admission and container startup phase
increased from 59 to 563 ms. Tool startup was 90 to 96 ms. Each phase has a separate median; their sum differs from the median sequence.

Peak memory across all workloads fell from about 379 to 285 MB. Private
tmpfs use fell from 192,208 to 3,272 KiB. The Clove checkout and its
dependencies live on the VM's Btrfs pool, so tmpfs usage alone does not
represent an overall disk saving.

See the [individual timing rows](timings.csv) including warmups, the
[unaltered benchmark JSONL](timing.jsonl), and [host CPU samples](cpu.csv).

## Setup, refresh and disk cost

The same disposable Colima VM from the #810 validation was handed off with
no active workers. It has 2 CPUs, 4 GiB RAM, a 20 GiB disk and no Mac mounts.
Docker reports 4,094,386,176 RAM bytes. Host and guest versions are recorded
in [environment.txt](environment.txt): Apple arm64, Git 2.54.0, Node 25.9.0,
Colima 0.10.3, Docker CLI 29.10.1/engine 29.5.2, Clove 0.1.59, btrfs-progs
6.6.3, guest Git 2.39.5, Node 22.24.0, npm 10.9.9 and Go 1.26.12. All
workers have 2 CPU, 4 GiB and 3 GiB private tmpfs limits.

The initial #810 VM boot took approximately 21 s. Its common cold Docker
image creation and tool installation were not separately timed. The image
was already built for both variants, and the common retained image build
was measured at 41.755 s in the earlier [combined experiment](../final/README.md);
this is contextual evidence from a different run, not a #811 measurement.
The cached worker-runtime isolation probe took 0.117 s on this image.
Docker inspect reported 597,611,967 bytes; Docker system df reported 2.60 GB,
shared by both paths.

| Clove-only operation | Elapsed |
|---|---:|
| Fresh seed preparation with VM, tools and image ready | 2.870 s |
| Refresh by discarding the prior seed | 0.313 s |
| Prepare the moved trusted base | 2.480 s |
| Complete refresh | 2.793 s |
| Final lab discard | 0.266 s |

At the 138 ms median paired saving before cleanup, even the hypothetical
break-even is 21 sequences, or 63 attempts, for fresh preparation or
refresh. The measured increase in teardown cost means no actual break-even.

The dedicated sparse 6 GiB Btrfs pool reserved two 2 GiB worker allowances.
Its actual used space was 264.54 MiB with the fresh seed, 278.73 MiB after
all timed workers were removed and 330.03 MiB with two correctness-test
workers active. Btrfs allocated 2.35 GiB of pool capacity in each observation.
Golden referenced/exclusive quota was 256.05 MiB; the two live workers
referenced 12.78 and 12.76 MiB of quota-accounted writes with 2 GiB limits.
After timing, no worker subvolumes remained.

The lab's guest du total was 880,012 KiB after setup and 1,375,500 KiB
after timing. This includes seed and mounted storage and may double-count
reflinked files. The sparse pool backing file had 6,442,450,944 apparent
bytes and 1,951,536 allocated 512-byte blocks (953 MiB) when sampled after
timing and early verification. This is separate from the shared Docker image
and worker tmpfs. Detailed snapshots are in [resources.txt](resources.txt).

## Correctness and disposable epic

The [verification harness](verify.mjs) ran actual restricted synthetic
providers through the merged worker and publisher, using a disposable local
Git clone and approvals stored only in a separate trusted driver copy.
It completed the following checks:

- Standard and Clove each ran real implementation, structured review and
  fix phases. The publisher paused before each approval, host HEAD stayed
  unchanged, and the approved receipt imported only the expected patch.
  Both implementation and fix patches were byte-identical across paths.
- Changing either web manifest separately forced a fresh offline install
  before provider work, verified through the private npm-cache marker and
  successful typecheck. A manifest with a lifecycle script fell back to
  the standard worker, where the marker was absent until the provider's
  explicit offline install executed that script. An invalid manifest also
  fell back. A missing lab gave a preparation and cleanup warning and ran
  the standard worker; no lab existed to clean up.
- While one actual Clove worker remained live, deliberately lowering only
  its quota forced another attempt to use the standard worker. Restoring
  the quota allowed a second Clove worker. Their edited dependencies,
  branches and Git configuration stayed private.
- Killed the first worker's host driver, stopped its exact abandoned
  labeled container (the documented expiry would otherwise bound it),
  and admitted a new Clove worker. The admission reaped the abandoned
  reservation while the peer remained live and usable. The new worker saw
  neither peer's edits. The second completed successfully and two
  subsequent reaps succeeded with no containers remaining. This checks
  driver restart recovery without deleting live work.
- Created an actual diverged ticket and moved trusted base. Standard
  resolved the merge and collected a patch with the expected second
  parent. The stale seed took the standard fallback and produced the
  identical patch. Discarding the old seed and preparing the moved base
  also produced that same patch through actual Clove; a fresh worker
  retained clean dependencies and checkout.

See [verification.txt](verification.txt) and [refresh.json](refresh.json)
for the observed results. The nonzero remote test statuses in the log
are expected marker polling and the check for the removed reservation,
not worker failures.

The reviewed #810 integration had also passed the real #809 isolation,
quota and interrupted cleanup regression lab, including an interrupted
provisioning and delayed privileged cleanup while another worker was
live. The retained standard image and driver passed the six publisher and
six disposable epic tests in the [combined baseline comparison](../final/README.md).
No real provider, remote publication or production ticket ran in #811.

Both #811 labs were discarded, their directories confirmed absent,
the dedicated engine confirmed to have no remaining containers, and the
temporary Colima profile and data were deleted.

## Reproduction

The following uses a disposable no-mount profile named coord810 and the
merged trusted driver. The experimental scripts read the image ID and
lab path from files created below. Set `root` to a trusted repository
checkout containing the merged #810 commit, and `report` to this report
directory before creating the disposable fixture. Install Clove from
its trusted version 0.1.59 Linux arm64 release archive (set `clove_archive`
to the local archive). No provider account or GitHub publication is needed.

```bash
set -euo pipefail
dir=$(mktemp -d)
cd "$dir"
colima start --profile coord810 --cpu 2 --memory 4 --disk 20 --mount none \
  --activate=false --ssh-config=false --port-forwarder none
export DOCKER_CONTEXT=colima-coord810
colima ssh --profile coord810 -- sudo apt-get update
colima ssh --profile coord810 -- sudo apt-get install -y btrfs-progs
tar xzf "$clove_archive" -O clove-v0.1.59-aarch64-unknown-linux-gnu/clove \
  | colima ssh --profile coord810 -- sudo tee /usr/local/bin/clove >/dev/null
colima ssh --profile coord810 -- sudo chmod 0755 /usr/local/bin/clove
mkdir -p driver context/web context/e2e
git -C "$root" archive 1ee2d53f1e8efe909f2f74f41696dd13c98d803f .github/scripts \
  | tar -x -C driver
(cd driver && patch -p1 < "$report/cleanup-timing.patch")
git clone -q --no-local --no-tags --single-branch "$root" work
git -C work checkout -q --detach 169f83622703627689f865886d1b7614ee53a10e
git -C work update-ref refs/remotes/origin/main HEAD
git -C work -c user.name=fixture -c user.email=worker@example.invalid \
  commit -q --allow-empty -m 'synthetic implementation head'
cp work/go.{mod,sum} context/
cp work/e2e/go.{mod,sum} context/e2e/
cp work/web/package{,-lock}.json context/web/
cp driver/.github/scripts/agent.Dockerfile context/Dockerfile
docker build --iidfile image.id context
(cd work && time node ../driver/.github/scripts/clove/prepare-worker.mjs \
  coord810 "$(cat ../image.id)" > ../lab.txt)
for name in control clove; do
  node -e '
    const [name,driver,image,lab] = process.argv.slice(1)
    const tasks={first:"go test -count=1 -json ./internal/taxes",review:"",
      changed:"cd web && "+(name==="control"?"agent-web-install && ":"test -d node_modules && ")+"npm run typecheck"}
    const spec={name,driver,image,context:"colima-coord810",tasks}
    if(name==="clove")spec.clove={profile:"coord810",directory:lab}
    console.log(JSON.stringify(spec))
  ' "$name" "$PWD/driver" "$(cat image.id)" "$(cat lab.txt)" > "$name.json"
done
node driver/.github/scripts/benchmark-worker.mjs work control.json clove.json > timing.jsonl
node -e '
  const rows=require("fs").readFileSync("timing.jsonl","utf8").trim().split("\n").map(JSON.parse)
  if(rows.length!==66 || rows.some(r=>r.failure || r.prepared!==(r.variant==="clove")))
    process.exit(1)
'
node "$report/verify.mjs" "$PWD"
# The verifier discards both its original and refreshed labs.
test -z "$(docker ps -aq)"
colima delete --profile coord810 --force --data
```

Delete only the dedicated profile created for this experiment.
