# Deferred offline web dependency setup · #794

The first two #794 trials eagerly copied the npm cache in every attempt. This
trial compares that behavior with a private node_modules snapshot restored
only on an explicit web install. Both images retain the lazy Go cache
introduced in #803.

## Protocol

The disposable clone, base and HEAD all use
`62ea060578877ce074033af663bf107d5bb0fa36`. The control driver is that commit.
The measured candidate is `5929bda8`. A separate Colima Docker profile with
2 CPUs, 4 GiB and no host mounts runs both variants. Docker reports
4,094,386,176 bytes of guest RAM. Workers use the normal 2 CPU, 4 GiB and
3 GiB private tmpfs limits. Both images are read-only and both workers use the
real shell tool. Only a synthetic provider runs, with no publication.

The host is Apple arm64 with Homebrew Git 2.54.0, Node 25.9.0, Colima 0.10.3
and Docker CLI 29.10.1 (build c48360f51c). The original report sampled Apple Git
2.50.1 from a worktree shell; the supervised benchmark directory resolves Git
2.54.0 through its host PATH. Both guest images use pinned Go
1.26.12 and Node 22.24.0; npm 10.9.9 is confirmed in the image build logs.
The Docker engine and guest Git versions were not captured before deleting
the experiment profile. The earlier #793 report observed Docker engine
29.5.2 and guest Git 2.39.5 with the same pinned base toolchain.

Two batches each have an excluded warmup and ten paired rounds. Reverse the
variant order on every round, and start the second batch in the opposite
order. The task set uses separate fresh workers for shell readiness, Go, and
web. The Go check runs `go test -count=1 -json ./internal/taxes`. The web check
runs `cd web; time npm ci --offline; npm run typecheck` for control, or replaces
the install with `agent-web-install` for the candidate. The benchmark starts
before Git packaging and stops at its real writable shell probe, then at the
completed check. Candidate shell and Go workers assert that neither npm cache
nor node_modules is materialized. The web worker also checks that the
snapshot path did not seed the npm download cache. Host CPU load is sampled at
five-second intervals.

| Image | ID (SHA-256) | Docker inspect bytes | Build (s) |
|---|---|---:|---:|
| Control | 1a0d93ddeb9ab2e3c215749f785efd212ce5229891b30258796645f9dfa27463 | 546941907 | 54.255 |
| Candidate | caddf033448c481cf4876fc297aee27d27c17cb0339124636351cafd6b753c16 | 597628631 | 49.139 |

Only the control build includes downloading the base image. Build times are
single observations, not a paired comparison. The candidate adds about 50.7
MB to the inspected image size.

## Reproduction

Use an unused profile name on a supervised Docker host. The following example
uses a disposable clone of the measured revision, a trusted candidate driver
checkout and a trusted control driver checkout.

```bash
colima start --profile coord794 --cpu 2 --memory 4 --disk 16 --mount none \
  --activate=false --ssh-config=false --port-forwarder none
export DOCKER_CONTEXT=colima-coord794
# Build in a directory separate from the work checkouts.
mkdir -p context/web context/e2e
cp work/go.{mod,sum} context/
cp work/e2e/go.{mod,sum} context/e2e/
cp work/web/package{,-lock}.json context/web/
for variant in control candidate; do
  cp "$variant/.github/scripts/agent.Dockerfile" context/Dockerfile
  time docker build --iidfile "$variant.id" context
done
for variant in control candidate; do
  node -e '
    const [name,driver,image] = process.argv.slice(1)
    const extra = name === "candidate"
      ? "test ! -e /tmp/home/.npm-seeded; test ! -e /tmp/home/.npm; test ! -e web/node_modules; "
      : ""
    const install = name === "candidate" ? "agent-web-install" : "npm ci --offline"
    const tasks = {first:extra,
      go:extra+"go test -count=1 -json ./internal/taxes"+(extra?"; test ! -e /tmp/home/.npm":""),
      web:"cd web; time "+install+"; npm run typecheck"+(extra?"; test ! -e /tmp/home/.npm-seeded":"")}
    console.log(JSON.stringify({name,driver,image,tasks,context:process.env.DOCKER_CONTEXT}))
  ' "$variant" "$PWD/$variant" "$(cat "$variant.id")" > "$variant.json"
done
node candidate/.github/scripts/benchmark-worker.mjs work control.json candidate.json > trial.jsonl
node candidate/.github/scripts/benchmark-worker.mjs work candidate.json control.json > repeat.jsonl
colima delete --profile coord794 --force --data
```

Delete only the disposable profile created for this experiment.

## Correctness

Two independently started workers passed all 226 offline web unit tests
(20 files), repeated typechecks, and comparison of every installed file hash
and symlink target with a clean offline npm ci. The fingerprints were identical,
SHA-256 `14d2cbcc4f33d1055d88a60cdb1015a9ea5ac2928c3a3dd82ae69dc8d1614d70`.
An ordinary npm script preserved an edited dependency. A changed manifest ran
its preinstall script, an invalid lock was rejected, and a project .npmrc with
`omit=dev` forced an offline install without TypeScript. Restoring the original
configuration restored passing typecheck. A fresh worker saw no edits to
either dependency files or cached downloads. The image build executes no
ticket code or lifecycle scripts.

## Results

**Keep deferred web preparation.** The two batches each won all ten web
checks. Combining the shell-ready, uncached Go and web endpoints within each
paired round, median sequence duration fell from 8.838 to 7.571 s (1.267 s,
14.3%). The p90 fell from 10.459 to 8.849 s. The candidate won all 20
sequences, with a median paired saving of 1.340 s.

All 132 attempts (120 measured and 12 warmups) passed with no timeouts or
OOMs. Host idle CPU averaged 71.6% in 81 five-second samples, with a minimum
of 54.7%. CPU availability improved during the second batch. The first
batch's small median shell and Go regressions reversed in the repeat. The
paired shell-readiness median savings were 31 ms for shell-only and 31 ms
for Go, against ranges of -129 to +264 ms and -101 to +325 ms respectively.
Web check paired savings had a median of 1.301 s and range 0.587–2.020 s,
indicating a consistent first-check win beyond the observed shell variation.

The [individual timings](timings.csv) use milliseconds except peak bytes,
scratch KiB, input bytes and OOM count. The [host load observations](cpu.csv)
show host CPU idle percentage and load average. Copy is the
eager cache-copy phase. For the deferred normal path this is zero; install
time includes the snapshot validation and extraction or the baseline offline
npm ci.

Tables use milliseconds for times, KiB for scratch, and bytes for peak memory.

### First batch

| Endpoint | Baseline median | Candidate median | Saved (%) | Baseline p90 | Candidate p90 | Lower candidate pairs |
|---|---:|---:|---:|---:|---:|---:|
| first ready | 936.9 | 1010.9 | -74.0 (-7.9%) | 1175.3 | 1089.3 | 6/10 |
| go ready | 962.0 | 1002.9 | -40.9 (-4.3%) | 1088.1 | 1056.1 | 6/10 |
| web ready | 976.6 | 982.7 | -6.1 (-0.6%) | 1116.3 | 1070.9 | 6/10 |
| go checked | 1703.2 | 1816.3 | -113.1 (-6.6%) | 2028.8 | 1956.6 | 5/10 |
| web checked | 6833.1 | 5445.8 | +1387.3 (+20.3%) | 7515.3 | 5868.0 | 10/10 |
| web install_ms | 1407.5 | 88.0 | +1319.5 (+93.7%) | 1620.0 | 125.0 | 10/10 |
| first copy | 28.5 | 0.0 | +28.5 (+99.9%) | 45.0 | 0.0 | 10/10 |
| first scratch | 137520.0 | 87388.0 | +50132.0 (+36.5%) | 137520.0 | 87388.0 | 10/10 |
| go scratch | 242096.0 | 191964.0 | +50132.0 (+20.7%) | 242096.0 | 191964.0 | 10/10 |
| web scratch | 368320.0 | 317480.0 | +50840.0 (+13.8%) | 368320.0 | 317480.0 | 10/10 |
| first peak | 169238528.0 | 114642944.0 | +54595584.0 (+32.3%) | 182648832.0 | 114839552.0 | 10/10 |
| go peak | 410060800.0 | 326840320.0 | +83220480.0 (+20.3%) | 446840832.0 | 329273344.0 | 10/10 |
| web peak | 1005568000.0 | 969986048.0 | +35581952.0 (+3.5%) | 1019940864.0 | 983818240.0 | 10/10 |
### Repeat batch

| Endpoint | Baseline median | Candidate median | Saved (%) | Baseline p90 | Candidate p90 | Lower candidate pairs |
|---|---:|---:|---:|---:|---:|---:|
| first ready | 934.4 | 881.4 | +53.0 (+5.7%) | 1040.9 | 894.9 | 9/10 |
| go ready | 917.5 | 883.8 | +33.7 (+3.7%) | 1080.8 | 895.4 | 9/10 |
| web ready | 931.8 | 880.6 | +51.3 (+5.5%) | 1100.5 | 982.2 | 10/10 |
| go checked | 1630.4 | 1598.3 | +32.1 (+2.0%) | 1975.3 | 1626.9 | 9/10 |
| web checked | 6137.7 | 4847.3 | +1290.4 (+21.0%) | 6857.6 | 5109.0 | 10/10 |
| web install_ms | 1311.0 | 79.5 | +1231.5 (+93.9%) | 1398.0 | 80.0 | 10/10 |
| first copy | 24.3 | 0.0 | +24.2 (+99.9%) | 27.8 | 0.0 | 10/10 |
| first scratch | 137520.0 | 87388.0 | +50132.0 (+36.5%) | 137520.0 | 87388.0 | 10/10 |
| go scratch | 242096.0 | 191964.0 | +50132.0 (+20.7%) | 242096.0 | 191964.0 | 10/10 |
| web scratch | 368320.0 | 317480.0 | +50840.0 (+13.8%) | 368320.0 | 317480.0 | 10/10 |
| first peak | 169154560.0 | 114788352.0 | +54366208.0 (+32.1%) | 169271296.0 | 114888704.0 | 10/10 |
| go peak | 384569344.0 | 327720960.0 | +56848384.0 (+14.8%) | 392830976.0 | 331255808.0 | 10/10 |
| web peak | 1009383424.0 | 960692224.0 | +48691200.0 (+4.8%) | 1015713792.0 | 981155840.0 | 10/10 |
### Both batches

| Endpoint | Baseline median | Candidate median | Saved (%) | Baseline p90 | Candidate p90 | Lower candidate pairs |
|---|---:|---:|---:|---:|---:|---:|
| first ready | 934.4 | 894.3 | +40.1 (+4.3%) | 1146.3 | 1089.3 | 15/20 |
| go ready | 939.9 | 893.5 | +46.4 (+4.9%) | 1088.1 | 1056.1 | 15/20 |
| web ready | 931.8 | 931.3 | +0.5 (+0.1%) | 1116.3 | 1070.9 | 16/20 |
| go checked | 1697.9 | 1624.8 | +73.2 (+4.3%) | 2028.8 | 1956.6 | 14/20 |
| web checked | 6262.9 | 4993.9 | +1269.0 (+20.3%) | 7294.5 | 5868.0 | 20/20 |
| web install_ms | 1354.0 | 80.0 | +1274.0 (+94.1%) | 1620.0 | 109.0 | 20/20 |
| first copy | 26.0 | 0.0 | +26.0 (+99.9%) | 40.1 | 0.0 | 20/20 |
| first scratch | 137520.0 | 87388.0 | +50132.0 (+36.5%) | 137520.0 | 87388.0 | 20/20 |
| go scratch | 242096.0 | 191964.0 | +50132.0 (+20.7%) | 242096.0 | 191964.0 | 20/20 |
| web scratch | 368320.0 | 317480.0 | +50840.0 (+13.8%) | 368320.0 | 317480.0 | 20/20 |
| first peak | 169181184.0 | 114722816.0 | +54458368.0 (+32.2%) | 169394176.0 | 114888704.0 | 20/20 |
| go peak | 392118272.0 | 327460864.0 | +64657408.0 (+16.5%) | 436281344.0 | 330043392.0 | 20/20 |
| web peak | 1008652288.0 | 966821888.0 | +41830400.0 (+4.1%) | 1019940864.0 | 983818240.0 | 20/20 |

## Reviewed configuration

Independent review identified two compatibility gaps: an ancestor npm
workspace could invalidate the snapshot, and npx could bypass lazy cache
seeding. Commit `be7dcd82` adds conservative fallback for ancestor manifests,
locks and npm configuration, preserves npx's argument handling while lazily
seeding its private cache, and adds regression fixtures. These changes do not
alter the normal tested install path except for checking the ancestor files.
The revised image is
`sha256:0d7635f137c395e59cab70a5da377f6c3e48b92147293fa2ebc966aea773154f`,
597,630,671 inspect bytes. Building took 42.419 s. Cached runtime isolation
probes took 0.235 s for control and 0.113 s for the revised image.

A fresh worker exercised the workspace fallback and ran a cached TypeScript
6.0.3 package through npx without prior cache setup. All six publisher
integration tests passed on the revised image, including both restricted
provider fixtures, private cache sentinels, deliberate Go test failure, normal
patch collection, supervised exchange and conflict resolution.

The [final smoke comparison](final-smoke.csv) repeated three paired rounds
and an excluded warmup, 24 successful attempts. Web check median fell from
6.231 to 4.849 s, with all three candidate workers winning. Shell median was
0.939 to 0.883 s; Go check median was 1.674 to 1.631 s. These small final
timing samples confirm the direction of the original comparison after the
review fixes. No OOMs or failures occurred. The disposable profile was
deleted after verification, with no production ticket runs.
