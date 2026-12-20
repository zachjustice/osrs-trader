# Clove worktrees with preinstalled web dependencies

**Keep Git writes private.** Across ten matched rounds, the private setup beat the current worker on all 30 shell probes and every Go and web check. Sharing writable Git metadata saved another 4 ms at the median shell and 33 ms over three workers. Shared Git won only six of ten sequences and lost at p90. The extra benefit does not justify giving workers write access to common Git state.

Times in milliseconds, measured from before packaging through a successful response.

| Endpoint | Current | Clove private Git | Clove shared Git | Private saved | Shared saved |
|---|---:|---:|---:|---:|---:|
| Shell median | 902 | 252 | 248 | 650 (72.1%) | 655 (72.5%) |
| Shell p90 | 949 | 267 | 257 | 682 (71.9%) | 692 (72.9%) |
| Go test median | 1604 | 946 | 949 | 659 (41.0%) | 656 (40.9%) |
| Go test p90 | 1619 | 956 | 963 | 663 (41.0%) | 656 (40.5%) |
| Web typecheck median | 5999 | 4120 | 4091 | 1879 (31.3%) | 1908 (31.8%) |
| Web typecheck p90 | 6132 | 4169 | 4279 | 1963 (32.0%) | 1853 (30.2%) |
| Three workers median | 8510 | 5305 | 5273 | 3204 (37.7%) | 3237 (38.0%) |
| Three workers p90 | 8630 | 5425 | 5523 | 3205 (37.1%) | 3107 (36.0%) |

Host CPU averaged 79% idle (minimum 62%, 47 five-second samples).

## What reached another worker

A worker edited AGENTS.md, added a marker in node_modules, committed, created a branch and set a local Git config key. A concurrent worker and a fresh worker started after removal both kept clean files and their own HEAD in both setups. With shared Git, both saw the branch and config change. With private Git, neither saw either change. Both setups produced the same patch hash for the edit.

The private worker also matched control patches for a normal edit and a resolved merge conflict, including a check of the second merge parent. An uncached base fell back to the full transfer. Separate changes to each web manifest forced a fresh offline install and passed typecheck.

## Costs and limits

- With the VM, pool and tools ready, packaging the base, transferring it, checking it out and copying the read-only object store took 0.83 s in a separate replay. Staging npm packages took 1.36 s and Clove reported 116 ms for checkout and 405 ms for the warm step. These components total about 2.7 s before other initialization. The golden image referenced about 249 MiB. The common cold Docker build took 43.44 s.
- The private setup spent a median 27 ms creating a worktree over SSH. Git import and ref setup fell from 447 to 6 ms and reset fell from 106 to 5 ms. Web workers also skipped installation. Compare the 3.20 s warm sequence saving against the cost of refreshing a base and how often it can be reused.
- Clove reported a nonempty directory during removal on an initial warmup, during round four and once more during the resumed run. Only a background size record remained in each affected directory. The first two errors stopped the harness. The warmup and round four were rerun in full. For the remaining runs the harness set aside a lone size record only after checking that the clone and Git registration were gone. All 99 retained workers completed with no OOMs.
- This experiment used detached HEAD, one small change and a disposable VM. It did not test live providers, automatic crash recovery, per-worker disk limits or protection against hostile cleanup inputs. A production design still needs independent review.

## What changed

The control used the existing worker with a full Git bundle and offline npm install. Both Clove variants started from the same prepared checkout and 267 installed npm packages. Docker mounted a fresh copy-on-write worktree at /tmp/work. Each worker received either no Git bundle for the pinned base or a 441-byte bundle for a one-file change. Its input tar was 20,480 bytes versus 22,906,880 for control.

- **Shared Git** mounted the VM repository's writable .git directory at the path in Clove's worktree pointer. Clove created a separate working tree and index per worker.
- **Private Git** saved that pointer outside Docker, initialized a private .git with a copy of Clove's index and mounted a separate 23 MiB base object store read-only. Git used it through objects/info/alternates. Writes went to the private repository. The driver restored the pointer for Clove cleanup after the container exited.

Both candidates ran `clove new --detach --no-setup --no-fetch` pinned to the base over SSH. The trusted setup installed packages once in the same offline image. Clove's warm step checked the web manifests and copied node_modules into its golden checkout. Before typechecking, a byte change in either package.json or package-lock.json triggered `npm ci --offline`. All variants still copied the npm cache and seeded Go on first use. The comparison measures the combined change. It cannot separate the impact of Clove from preinstallation or reuse of the Git index.

## How to read the timings

The [individual measurements](clove.csv) follow the [snapshot trial](btrfs.md) with the same base, synthetic head, real shell probe and check commands. All variants used a disposable Colima VM with 2 CPUs, 4 GiB RAM, no Mac mounts and a 6 GiB Btrfs pool. Clove 0.1.59 ran as UID 10001 in the VM. The Docker image was `sha256:fd864e68bf42bb53188ce3571d9b04747a586cff6cc8ef674b97f6e727868fd0`. No live providers, publication or changes to the runner.

Ten rounds followed one excluded warmup (round 0). Odd rounds ran control, private and shared. Even rounds reversed that order. Each variant started three fresh containers for shell only, Go and web. The shell row pools all three probes. The sequence sums the shell-only endpoint and the two completed checks per round. Times include SSH and Clove setup per attempt and exclude teardown. The CSV records phase durations and cumulative ready and checked times. Savings compare medians or nearest-rank p90s, rounded after subtraction.
