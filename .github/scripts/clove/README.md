# Supervised Clove isolation experiment (#809)

Use a disposable directory inside Colima, one lab per VM at a time.
The runner and publisher never call these scripts. Only synthetic inputs belong
here. Clove's metadata layout and the image are part of the experiment.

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
