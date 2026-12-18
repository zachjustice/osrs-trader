# Private Btrfs snapshots for Docker workers · #808

**Reject adoption as tested.** A warm snapshot saved about half a second per shell and won all 30 comparisons. A three-worker sequence saved 1.42 s. Preparing each new base costs 0.93 s, leaving about half a second on the first sequence before cleanup. That gain is too small to justify a privileged VM helper, a writable mount and the quota recovery problem below. Keep the current transfer pending independent review.

| Endpoint | Control median | Snapshot median | Saved | Control p90 | Snapshot p90 | Saved | Faster pairs |
|---|---:|---:|---:|---:|---:|---:|---:|
| Shell, all workers | 900 | 379 | 521 (57.9%) | 906 | 398 | 507 (56.0%) | 30/30 |
| Shell, base only | 900 | 394 | 506 (56.2%) | 904 | 409 | 495 (54.8%) | 10/10 |
| Go test | 1611 | 1082 | 529 (32.8%) | 1621 | 1097 | 524 (32.3%) | 10/10 |
| Web typecheck | 6003 | 5599 | 404 (6.7%) | 6047 | 5687 | 360 (6.0%) | 10/10 |
| Three workers | 8508 | 7091 | 1417 (16.7%) | 8552 | 7175 | 1377 (16.1%) | 10/10 |

[Individual measurements](btrfs.csv) include the excluded warmups as pair 0. Times are milliseconds. Savings compare medians and nearest-rank p90s separately against control. The sequence sums the three endpoints within each pair. The CSV splits time to ready into VM snapshot, Git packaging, tar creation, Docker start, preparation and shell call. Extract, npm cache copy, Git import through ref update and reset are parts of preparation. Ready and checked are cumulative. Memory peak comes from the container cgroup. The tmpfs column excludes the snapshot.

All 60 measured workers and six warmups passed without timeouts or OOMs. Host CPU averaged 81% idle across 37 five-second samples (minimum 78%). Median Git import and ref setup fell from 446 to 5 ms. Snapshot creation including VM control took 18 ms. Reset rose from 107 to 137 ms. Median peak memory for web workers rose from 961 to 1,106 MiB. These results cover a warm VM and a small change to one repository revision.

## Safety checks

- Both workers in a concurrent pair started clean. One changed AGENTS.md, committed, moved origin/main and wrote local config, hook and cache markers. The other retained the expected files and refs, had no markers or Git alternates and could still stage a file. A fresh snapshot also passed. The template remained read-only. These checks cover the exercised operations only.
- A divergent branch produced unmerged entries and the expected MERGE_HEAD. After resolution the second parent matched the base. The worker's collected patch matched control byte for byte for that merge and a normal edit. Moving origin/main to an uncached commit or hiding the template triggered the full transfer and identical patches. Publication stayed outside the worker.
- With a 1 GiB quota, a worker hit “Disk quota exceeded” after writing 960 MiB. Killing the container left an orphan snapshot. A supervised sweep removed it, but Btrfs reported inconsistent quota accounting. A filesystem sync and quota rescan restored consistent reporting. After cleanup only the template remained, with 65.66 MiB used in Btrfs. The sparse backing file still occupied 1.6 GiB in the VM.
- Before reconsidering, verify quota health before admitting workers, fall back to the full transfer during recovery and test automatic cleanup while other jobs are running. The trial used a dedicated idle VM for recovery.

## What ran

A disposable single-branch clone used base `62ea060578877ce074033af663bf107d5bb0fa36` and synthetic head `6f7fa98038ef07cfbdc98d97bc7d116c5a0b2162` (one added file, `probe808`, containing `fixture` and a newline). The shell-only worker used the base. Separate Go and web workers used the changed head. Each variant ran shell, Go and web in that order. After one excluded warmup per workload, control went first in odd pairs and snapshots went first in even pairs.

The [benchmark](../../../.github/scripts/benchmark-worker.mjs) ran as `node bench.mjs work control.json snapshot.json` with two scratch drivers. Its old import match needed `workerExit` added alongside `invoke`. The checked-in benchmark now supports both client versions. Both synthetic clients returned the observed status directly. No provider calls, credentials, publication or CI. The monotonic timer included Git packaging, snapshot management over SSH, transfer, Docker startup, preparation and the real shell tool. The first response required the expected HEAD and origin/main, readable AGENTS.md and a successful scratch write and removal in /tmp/work. Checks continued the same timer through `go test -count=1 -json ./internal/taxes` or `cd web && npm ci --offline && npm run typecheck`. The Go build cache seed stayed enabled in both. Teardown and resource sampling followed the endpoint.

### Snapshot procedure

1. Start a disposable VM with `colima start -p trial808 --cpu 2 --memory 4 --disk 20 --mount none --activate=false`. Build the current agent.Dockerfile from the same manifests as agent-setup.sh. Install btrfs-progs in the VM. Format a sparse 6 GiB loop device, mount with nosuid and nodev, enable quotas and create an empty subvolume owned by UID 10001.
2. Send `git bundle create base.bundle refs/remotes/origin/main` output to an offline seed container. Initialize a standalone repository on ticket/793, unbundle, set origin/main and reset to the pinned base. Check HEAD and clean status. Mark the subvolume read-only and name it by base SHA.
3. Before each candidate bundle, use the VM's SSH connection to snapshot the matching read-only base under a random driver-generated name. Set a 1 GiB referenced quota before starting Docker. Bind only this private snapshot at /tmp/work. Keep the normal offline, unprivileged worker options and private tmpfs. No host checkout, Clove, shared Git directory or writable dependency cache.
4. Omit the bundle for the same commit. Otherwise send `git bundle create repo.bundle HEAD ^<base>` (441 bytes here). Check template HEAD in the container, skip init, import any delta, then run the usual ref update and hard reset. Control used the current full bundle. The task tar fell from 22,906,880 to 20,480 bytes.
5. Remove the container and delete its snapshot by trusted name. On a quiescent restart, sweep abandoned worker subvolumes, wait for deletion and clear stale quota groups. Never run host Git in a used snapshot.

### Setup costs

On Apple arm64 the empty VM took 19.26 s to start. A cold image build took 59.00 s (546,940,878 bytes). Cached Docker info, image inspection and worker-runtime.mjs took 185 ms. These costs apply to both variants. Snapshots added 10.79 s for package setup, 224 ms for the pool and 930 ms to package, transfer, verify and seal the 22,886,717-byte base bundle. The template referenced about 64 MiB. A web snapshot reached roughly 274 MiB including shared data.

Host Git 2.50.1, Node 25.9.0, Colima 0.10.3, Docker CLI 29.10.1 and engine 29.5.2. Linux 6.8.0-117-generic, btrfs-progs 6.6.3, guest Git 2.39.5, Node 22.24.0, npm 10.9.9 and Go 1.26.12. Both used image `sha256:7ab113e326b37329890a803f7d685530f0eeaa2abb8bc0d41585537de9f78163`, 2 CPUs, a 4 GiB VM, 4 GiB container limit and 3 GiB /tmp tmpfs.
