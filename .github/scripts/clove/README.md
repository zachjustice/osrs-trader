# Supervised Clove isolation experiment (#809)

Use a disposable directory inside Colima, one lab per VM at a time.
The runner and publisher never call this lab mode. Only synthetic inputs belong
in the lab. Clove's metadata layout and the image are part of the experiment.

Use Linux with Btrfs simple quotas, loop devices, Git, Python 3, Docker,
btrfs-progs and Clove 0.1.59. The VM user needs Docker access and sudo for
mounting, chown and Btrfs administration. Use a local, reviewed Node 22
Bookworm image with Git, Python 3 and libseccomp. From this directory on macOS
with Docker pointed at Colima, run

```sh
lab=$(colima ssh -- mktemp -d /var/tmp/flip809.XXXXXXXX)
tar cf - *.py *.sh | colima ssh -- tar xf - -C "$lab"
image=$(docker image inspect node:22-bookworm --format '{{.Id}}')
colima ssh -- bash -ec "cd '$lab' && bash prepare.sh && IMAGE='$image' bash test.sh"
```

Repeat the test without prepare.sh in the same lab created with these scripts. For interrupted runs, let the ten-minute
worker timeout expire or stop the lab containers, then run
`HOME=$PWD python3 worker.py reap` in the lab. After the final reap,
unmount with `sudo umount "$PWD/seed.clove"` before discarding the lab.
Do not run other Clove commands or its service against this pool during tests.

Each of two slots reserves 64 MiB of worker writes (128 MiB total) in a
dedicated 1 GiB pool. This excludes the prepared generation and filesystem
overhead. The root filesystem is read-only and /tmp is memory-backed.
All worker commands go through guard.py so a worker cannot create a nested
subvolume outside its quota. The Docker host owns the container lifetime.
Each slot gets a unique reservation directory before provisioning. Cleanup
deletes that generation’s subvolume before removing trusted registrations,
then waits for Btrfs to reclaim extents and clears stale quota records. A
privileged deletion delayed past driver death can only target its old
generation. Clove background size measurement is disabled to keep teardown
synchronous. The test delays a privileged deletion until a replacement is
live and verifies that both active workers remain usable.

## Observed on Colima

Linux 6.8.0-117-generic arm64, btrfs-progs 6.6.3, Clove 0.1.59,
Node image `sha256:a9d1a8d55c021ed343f07bf360b214da01a663c00e1ea1ab925e64b296611a31`.
Two workers retained independent package contents, files, commits, refs and
config. A missing limit blocked admission. An 80 MiB write hit EDQUOT while
the peer could still commit. Normal exit, SIGKILL and interruption between
Clove registration and Docker startup all returned to the original quota
inventory after cleanup. The package is a synthetic installed module.
This experiment measures neither startup speed nor real dependency reuse.

## Opt-in ticket runner (#810)

Use a dedicated local Colima profile with no Mac mounts, Clove 0.1.59,
Btrfs simple quotas, Git, Python 3 and Docker. Install `btrfs-progs` in the VM
and make Clove available to the VM user. Reserve at least 2 CPUs, 4 GiB RAM
and enough guest disk for the pinned image plus the sparse 6 GiB pool.
Run the following from the trusted driver checkout after fetching `origin/main`.

```sh
export DOCKER_CONTEXT=colima-example
image=$(bash .github/scripts/agent-setup.sh)
export AGENT_CLOVE_PROFILE=example
export AGENT_CLOVE_DIR=$(node .github/scripts/clove/prepare-worker.mjs "$AGENT_CLOVE_PROFILE" "$image")
./ticket-afk.sh --check
```

Preparation sends a base-only Git bundle to a new private guest directory.
The pinned offline image installs web packages into the golden checkout with
`agent-web-install`. Clove detection is disabled and the prepared checkout
contains no host Git directory. The active Docker context must match the
selected profile. Use the usual ticket runner with these environment variables
for the supervised opt-in trial. The standard worker remains the default.
Research and supervised exchange use the standard path.

The runner verifies the prepared base, image and driver version before each
attempt. It sends only a required incremental bundle and verifies exact refs
before provider work. Web packages are already installed when the manifests
and install inputs match. Changes to those inputs force a clean offline
install when no lifecycle or local install code is required. Otherwise the
fresh standard worker receives a full bundle and the provider can run the
explicit offline install. Other preparation failures also use that fallback.
Provider and collection failures retain the usual retry behavior. A one-shot
guest admission identifies each generation before startup, so cleanup can stop
a worker even if SSH loses the container ID. Unused admissions expire in two
minutes; a canceled admission cannot start a delayed worker.

Two private snapshots reserve at most 2 GiB each in the 6 GiB pool. Every
container exec is guarded against nested Btrfs subvolumes. Use one prepared
pool per runner. After runs finish, discard the seed (including abandoned
snapshots); the command refuses to discard a pool with live workers. A killed
host driver may leave a container until its one-hour timeout. To refresh,
discard the old seed, fetch the new base and run preparation again. Until then,
a stale seed falls back automatically. The guest directory is unique per
preparation, and its name is never reused.

```sh
node .github/scripts/clove/prepare-worker.mjs "$AGENT_CLOVE_PROFILE" --discard "$AGENT_CLOVE_DIR"
unset AGENT_CLOVE_DIR AGENT_CLOVE_PROFILE
```

The local fixture tests (`node --test .github/scripts/clove-worker.test.mjs`)
use real disposable Git repositories and stub Docker transport to exercise
incremental and empty bundles, patches, conflict resolution, individual
manifest changes, failed preparation and cleanup, and guarded execution.

For the real timing harness, add `clove: {"profile":"example",
"directory":"/var/tmp/flip-clove.…"}` to a variant JSON document with
`context: "colima-example"`. The candidate web check can run directly against
its installed dependencies. Use the ordinary install followed by the check in
the control. Verify `prepared: true` in every candidate row so a fallback cannot
be counted as a Clove measurement. The benchmark reports cumulative timings
through the real shell and requested check and excludes teardown.
