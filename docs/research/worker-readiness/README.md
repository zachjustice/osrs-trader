# Docker worker readiness · #793

The [final retained configuration comparison](final/README.md) reruns the
original control against the combined Go and deferred web setup changes,
after the #794 follow-up. The initial trials and Go-only comparison follow.

The [#811 Clove opt-in comparison](clove-final/README.md) found small
readiness gains but a 47.1% sequence regression including teardown. The
standard worker remains the default and the final retained configuration.

[Private Btrfs snapshot trial (#808)](btrfs.md) · [Clove with preinstalled dependencies](clove.md)

Keep the lazy Go compilation cache. The other candidates failed to show a repeatable win without a readiness trade-off. All 374 timed and warmup attempts passed, with zero worker timeouts and OOMs. A setup attempt reached the Docker socket before the engine was ready. The cold build below started after a successful info probe.

## Retained configuration

Ten further paired sequences compared the original worker to the Go seed alone. Each sequence used a fresh implementation worker through the Go test, a fresh review worker through the shell probe and a fresh fix worker through web typecheck. These are synthetic workloads in review mode, with an empty commit changing the fix HEAD. Totals sum the measured endpoints within each round, excluding teardown, model time, publication and CI.

Median sequence savings were **17.10 s** or 5.70 s per attempt averaged over this mix. Budget about **12.5 s per Go check** on this fixture. A shell-only gain is uncertain. The seed runs after the shell probe and the three-shell sum improved in only half the pairs. The web improvement in the final comparison also did not appear consistently in the first run.

All six publisher and isolation tests passed with the retained Docker image, including both synthetic providers, private-cache sentinels and deliberate test failure. All six disposable epic tests passed with their stub worker. The Git candidate separately passed the six publisher tests. Both temporary VMs and their data were removed. The default profile remained at 2 CPUs and 2 GiB. No production jobs ran.

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 3.179 → 2.908 | +0.271 (+8.5%) | 3.801 → 3.470 | +0.331 (+8.7%) | 20/30 |
| Implementation shell | 3.079 → 3.008 | +0.071 (+2.3%) | 3.801 → 3.935 | -0.134 (-3.5%) | 5/10 |
| Review shell | 3.185 → 2.908 | +0.277 (+8.7%) | 3.528 → 3.470 | +0.058 (+1.7%) | 8/10 |
| Fix shell | 3.131 → 2.666 | +0.465 (+14.9%) | 3.672 → 3.144 | +0.527 (+14.4%) | 7/10 |
| Three shells | 9.168 → 8.154 | +1.014 (+11.1%) | 10.795 → 10.914 | -0.119 (-1.1%) | 5/10 |
| Sequence | 43.777 → 26.679 | +17.098 (+39.1%) | 50.525 → 34.407 | +16.118 (+31.9%) | 10/10 |
| Implementation Go | 17.927 → 5.451 | +12.476 (+69.6%) | 22.653 → 7.031 | +15.622 (+69.0%) | 10/10 |
| Review probe | 3.185 → 2.908 | +0.277 (+8.7%) | 3.528 → 3.470 | +0.058 (+1.7%) | 8/10 |
| Fix web | 22.613 → 19.287 | +3.326 (+14.7%) | 26.568 → 22.915 | +3.653 (+13.8%) | 8/10 |

## Method

The input was a disposable single-branch clone of 42a2307fdcf6d59638878f256aafc0b66d4cb289 plus synthetic empty commit d781779f2b50a4c8ced3222fb8a361c7d5833b5f. The benchmark copies trusted driver scripts into temporary storage, substitutes a synthetic provider and adds timing probes. A host monotonic timer runs from immediately before Git packaging through the first successful real agent-shell.mjs response in /tmp/work. The probe checks HEAD and origin/main, reads AGENTS.md and writes and removes a scratch file. Each check then uses another shell call in that worker. Web and Go checks use separate fresh workers. No live providers, host checkout mounts, shared writable worker caches or publication.

Run order reversed every round after one excluded warmup per variant and workload. The first ten rounds shared one control per workload, with variants ordered control, Git, web, Go, memory in odd rounds. The repeat used Git, control, memory, web. The final used control and Go. Comparisons match workload and round. Shell rows pool all matched attempts for that comparison. Tables report control → candidate and savings relative to control, with nearest-rank p90. Unrelated CPU-intensive host work varied over the runs. Small changes within this variation are inconclusive.

- Web ran `cd web && npm ci --offline && npm run typecheck`. The web trial alone replaced the install with extraction of the prebuilt tar after byte comparisons of package.json and package-lock.json, falling back to offline installation on mismatch.
- Go ran `go test -count=1 -json ./internal/taxes`. Load ran both checks concurrently and required both to succeed.
- Git first and repeat used the base, then changed used the synthetic HEAD. Subsequent checks also used that HEAD. All three sequence probes shared only the private driver temporary directory. The candidate bundled origin/main once, verified cached bytes and ref on reuse and added a HEAD bundle excluding base when needed.

### Host and images

Apple arm64, host Git 2.54.0 and Node 25.9.0, Colima 0.10.3, Docker CLI 29.10.1 and engine 29.5.2. Guest Git 2.39.5, Node 22.24.0, npm 10.9.9 and Go 1.26.12. All workers used the normal limits including 2 CPUs, 4 GiB cgroup and 3 GiB tmpfs. The control VM used 2 GiB. Both variants for memory used identical image bytes.

| Variant | Image ID (SHA-256) | Docker inspect bytes | Build | Cached probe |
|---|---|---:|---:|---:|
| Control, Git, memory | f27c01796175a7e8b92619ff7c073664b2ef30f1f8109c6f765831628c15d50c | 522736671 | 369.33 s | 1.624 s |
| Web | 6a0626b09c5b3b390359c35850c789478424bad352d213e4ab9210df224893d9 | 573387407 | 93.90 s | 0.346 s |
| Go | 04d4b60e1ef5fc21e8dea1f24d14fe04d63c76ba02e5c74f1a3cecb3720bff08 | 546948564 | 211.74 s | 0.567 s |

Only control included pulling the base. Each candidate rebuilt dependencies on the cached base. Single build times under varying host load are not comparable as speedups. The cached probe includes docker info, image inspect and worker-runtime.mjs, excluding provider sign-in. Docker inspect sizes are not unpacked disk costs.

### Individual measurements

[timings.csv](timings.csv) contains all 340 measured attempts. Times are milliseconds. Ready and checked are cumulative. Bundle, tar packaging, container start, transfer including tar extraction, npm cache copy, unbundle including base ref update, checkout and tool startup are separate intervals. These omit some setup overhead. Transfer and copy use guest Bash timestamps. Bytes measure the padded input tar. Peak is cgroup memory.peak in bytes including the stats probe. Scratch is final /tmp usage in KiB. Test_ms is package execution time from Go JSON, zero for non-Go tasks. Oom counts cgroup kills. In final, first runs Go, repeat probes the shell and changed runs web.

## Experiments

### #794 · Reject preinstalled web dependencies

The later [deferred setup experiment](web-deferred/README.md) removed the
eager cache copy and retained the web snapshot following a fresh comparison.
The original trial is recorded below.

A Linux tar of node_modules built with scripts disabled replaced offline npm ci only on exact manifest and lock matches. Both images still copied the npm cache for fallback. All 226 offline tests passed and sorted file hashes and symlink targets matched a clean install. A second fresh worker saw no edits, ran the changed manifest's preinstall offline, rejected an invalid lock and passed typecheck after restoration.

The typecheck won 19/20 pairs across runs, but shell readiness regressed in both runs. In the repeat the shell was slower in 9/10 pairs. Median npm cache copy on that workload rose from 184 to 461 ms. The web tar took 205,052 KiB in the image. Final web scratch was 366,116 vs 368,216 KiB. The larger image and repeated readiness loss rule this out.

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 3.801 → 4.127 | -0.326 (-8.6%) | 5.461 → 5.886 | -0.426 (-7.8%) | 7/20 |
| web | 26.719 → 21.022 | +5.697 (+21.3%) | 29.679 → 36.737 | -7.059 (-23.8%) | 9/10 |
| go | 19.761 → 20.414 | -0.653 (-3.3%) | 23.088 → 28.784 | -5.696 (-24.7%) | 3/10 |

Repeat with ten new pairs

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 2.815 → 3.335 | -0.520 (-18.5%) | 3.289 → 4.095 | -0.806 (-24.5%) | 1/10 |
| web | 21.364 → 17.159 | +4.205 (+19.7%) | 24.632 → 23.353 | +1.279 (+5.2%) | 10/10 |

### #795 · Keep the lazy Go build cache

The pinned toolchain builds only standard library dependencies with GOPROXY=off. The first Go command copies a 104,316 KiB read-only seed into private tmpfs. Non-Go attempts avoid this copy. Median Go scratch rose from 195,916 to 241,992 KiB and median peak memory from 448 to 464 MiB.

Both independent verification workers had a clean writable cache. Seed plus go env took 1.287 s and 0.279 s. The compiler trace showed the application package and test main compiled. TestGeTax ran. A deliberate failure, modified dependency source, changed module replacement and future Go requirement each produced the expected failure. The test binary itself took a median 20.5 vs 23 ms from Go JSON. Most of the saving came before execution, including compilation, vet and link. The improvement repeated across all ten final Go pairs.

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 3.801 → 3.739 | +0.061 (+1.6%) | 5.461 → 4.400 | +1.061 (+19.4%) | 11/20 |
| web | 26.719 → 27.197 | -0.478 (-1.8%) | 29.679 → 28.835 | +0.843 (+2.8%) | 4/10 |
| go | 19.761 → 7.292 | +12.469 (+63.1%) | 23.088 → 8.832 | +14.256 (+61.7%) | 10/10 |

### #796 · Inconclusive, discard the Git cache

A disposable per-ticket cache stored the base bundle, checked a SHA-256 bound to base and ref, and supplied a separate incremental bundle for a new head. The 128 MiB archive limit stayed in place. About 22 MiB of private host storage saved packaging work, but every measured input tar remained 22,865,920 bytes after padding. For the first run, median packaging on unchanged repeats fell from 193 to 69 ms while transfer and extraction rose from 293 to 359 ms. The repeat experiment won only 5/10 unchanged pairs. Three-shell totals won 7/10 in each run, with p90 gains of only 1.3% and 0.8%. These gains were too small relative to variability to justify another cache.

Disposable Git fixtures compared exact HEAD, base, merge-base, review diff, conflict stages and collected binary patch across absent, reused, changed-head, damaged, moving-base, stale and behind-base cases. They checked for private objects, refs, hooks, credentials, remotes and alternates. The worker received only the bounded archive.

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 3.809 → 3.586 | +0.223 (+5.9%) | 5.461 → 4.937 | +0.523 (+9.6%) | 33/50 |
| first | 4.062 → 3.869 | +0.193 (+4.7%) | 5.179 → 4.985 | +0.194 (+3.7%) | 5/10 |
| repeat | 3.868 → 3.429 | +0.439 (+11.3%) | 4.716 → 3.991 | +0.724 (+15.4%) | 8/10 |
| changed | 3.733 → 3.591 | +0.142 (+3.8%) | 4.396 → 4.362 | +0.034 (+0.8%) | 6/10 |
| Three shells | 11.548 → 11.074 | +0.473 (+4.1%) | 14.290 → 14.103 | +0.187 (+1.3%) | 7/10 |
| web | 26.719 → 26.324 | +0.394 (+1.5%) | 29.679 → 28.944 | +0.735 (+2.5%) | 5/10 |
| go | 19.761 → 20.285 | -0.524 (-2.7%) | 23.088 → 35.122 | -12.033 (-52.1%) | 4/10 |

Repeat with ten new pairs

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 2.905 → 2.802 | +0.104 (+3.6%) | 3.716 → 3.561 | +0.155 (+4.2%) | 21/40 |
| first | 3.346 → 3.008 | +0.338 (+10.1%) | 4.020 → 3.561 | +0.459 (+11.4%) | 6/10 |
| repeat | 2.853 → 2.672 | +0.181 (+6.3%) | 3.997 → 3.316 | +0.681 (+17.0%) | 5/10 |
| changed | 2.830 → 2.636 | +0.194 (+6.8%) | 3.186 → 3.546 | -0.361 (-11.3%) | 6/10 |
| Three shells | 8.987 → 8.183 | +0.804 (+8.9%) | 10.538 → 10.453 | +0.085 (+0.8%) | 7/10 |
| web | 21.364 → 21.285 | +0.079 (+0.4%) | 24.632 → 29.272 | -4.640 (-18.8%) | 5/10 |

### #797 · Reject a larger VM

The default profile remained untouched. Matching disposable Colima profiles ran 2 CPUs with 2 and 6 GiB. Docker saw 2,053,648,384 and 6,197,891,072 bytes. Worker memory.max stayed 4,294,967,296 bytes, cpu.max 200000/100000. VM creation through Colima completion took 259 and 267 s. Copying the same image to the larger VM took 38.6 s. Under simultaneous Go and web checks, max worker peaks were 1,024 and 1,064 MiB. Guest swap was zero, maximum sampled full memory pressure avg10 was 0.18% and 0%, with no OOMs or timeouts. The 24 GiB host recorded 82,752 page swap-ins and 111,023 swap-outs during the first run with both VMs present and unrelated work active. These host totals cannot be attributed to either profile alone.

The repeat reversed the shell gain and reduced the web gain to 2.8% with worse p90. The results do not justify reserving 4 GiB more.

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 3.748 → 3.454 | +0.294 (+7.8%) | 5.461 → 4.375 | +1.086 (+19.9%) | 21/30 |
| web | 26.719 → 23.258 | +3.461 (+13.0%) | 29.679 → 26.355 | +3.324 (+11.2%) | 9/10 |
| go | 19.761 → 19.968 | -0.207 (-1.0%) | 23.088 → 25.658 | -2.570 (-11.1%) | 5/10 |
| load | 41.060 → 39.557 | +1.503 (+3.7%) | 48.303 → 46.589 | +1.714 (+3.5%) | 8/10 |

Repeat with ten new pairs

| Endpoint (s) | Median | Saved | p90 | Saved | Faster pairs |
|---|---|---|---|---|---|
| Shell | 2.815 → 3.041 | -0.225 (-8.0%) | 3.289 → 3.563 | -0.274 (-8.3%) | 2/10 |
| web | 21.364 → 20.759 | +0.605 (+2.8%) | 24.632 → 25.471 | -0.839 (-3.4%) | 6/10 |

## Reproduce the retained comparison

Use trusted checkouts and an already running Linux engine. To match the trials create a separate profile with `colima start --profile afk793a --cpus 2 --memory 2 --disk 16 --mount none --activate=false --ssh-config=false --port-forwarder none`. For the memory trial use afk793b and 6 GiB, then pipe docker save into docker load in the second context. Delete only the profiles you created with `colima delete --profile NAME --force --data` after testing.

From the repository root, build with the same restricted context as agent-setup.sh. This example assumes the current driver includes the retained change. No account login is needed.

```bash
set -euo pipefail
root=$PWD
dir=$(mktemp -d)
cd "$dir"
export DOCKER_CONTEXT=colima-afk793a
git clone -q --no-local --no-tags --single-branch "$root" work
git -C work checkout -q --detach 42a2307fdcf6d59638878f256aafc0b66d4cb289
git -C work update-ref refs/remotes/origin/main HEAD
git -C work -c user.name=fixture -c user.email=worker@example.invalid commit -q --allow-empty -m 'synthetic review head'
mkdir -p ctx/web ctx/e2e
cp work/go.{mod,sum} ctx/
cp work/e2e/go.{mod,sum} ctx/e2e/
cp work/web/package{,-lock}.json ctx/web/
for variant in control go; do
  driver=work
  if [[ $variant == go ]]; then driver=$root; fi
  cp "$driver/.github/scripts/agent.Dockerfile" ctx/Dockerfile
  docker build --iidfile "$variant.id" ctx
  node "$driver/.github/scripts/worker-runtime.mjs" "$(cat "$variant.id")"
  node -e '
    const [name,driver,image] = process.argv.slice(1)
    const tasks = {first:"go test -count=1 -json ./internal/taxes", repeat:"",
      changed:"cd web && npm ci --offline && npm run typecheck"}
    console.log(JSON.stringify({name,driver,image,tasks,context:process.env.DOCKER_CONTEXT}))
  ' "$variant" "$driver" "$(cat "$variant.id")" > "$variant.json"
done
node "$root/.github/scripts/benchmark-worker.mjs" work control.json go.json > final.jsonl
```

Pair zero is warmup. The benchmark switches revisions in the disposable clone. In the JSON task map, first and repeat select origin/main. Other keys use the initial HEAD. The driver path must be trusted and separate from any untrusted input. To review the checks, run the publisher integration suite with AGENT_TEST_IMAGE set to the built image ID in a Docker home using that same context, then run `node --test .github/scripts/afk-epic.test.mjs`. The provider fixture inherits HOME but strips DOCKER_CONTEXT. The epic uses stub providers and a disposable Git origin.
