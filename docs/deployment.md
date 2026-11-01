# Production deployment

Run one Linux amd64 host with Caddy, one `flip web` per journal and one
`flip scorer` beside it: rate limits and caches are process-local. The scorer
scores the market and publishes each generation to a file; `flip web`
installs it and scores nothing itself
([ADR 0021](adr/0021-score-the-market-outside-flip-web.md)). Maintenance and
host failure interrupt service.

```text
client ──HTTPS :443──▶ Caddy ──HTTPS 127.0.0.1:8443──▶ flip web
         HTTP :80 ──▶ Caddy: redirect to HTTPS               ▲ installs
                                                             │
          flip scorer ──▶ /var/lib/flip-generations/current
```

`flip scorer` and `flip collect` run as the `flip-market` user, apart from
`flip web`'s `flip`, so the operating system keeps Account data out of the
scoring code ([Host setup](#host-setup) lists what each user can reach).

Set `FLIP_WEB_TRUSTED_PROXIES=127.0.0.1`. Local processes can forge forwarded
addresses, so keep other applications off this host. Proxy rules live in the
[Caddyfile](../deploy/Caddyfile).

Backups run hourly; host loss discards writes after the latest published
snapshot ([journal backup](journal-backup.md)). The collector rebuilds
`market.db`. Monitor public `/health` for journal, scheduler and market readiness,
and the backup heartbeat for publication failures. A stopped or starved scorer
needs no monitor of its own: its last generation goes stale and `/health`
answers 503 two intervals (ten minutes) after it was scored.

## Memory

Each process has its own soft Go heap limit, and the host's 1 GiB holds both.
`flip-scorer.service` sets `GOMEMLIMIT=320MiB`: in the 2026-10-31 soak the
cycle, then inside `flip web`, added roughly 135–230 MiB to its resident
memory (150–165 MiB between cycles, 299–383 MiB inside them). Moving the
cycle out leaves `flip web` a heap sized for requests but frees nothing on
the host, so a memory gate counts both processes: `tools/load` samples both
units' memory, or both local processes', and gates their sum. The figures below
predate the split and measure `flip web` with the cycle inside it.

`flip-web.service` sets `GOMEMLIMIT=430MiB`, a soft limit on the Go runtime's
memory. The host has 1 GiB and the load rehearsal's memory gate is 512 MiB.
Each sign-in's Argon2id hash allocates a 64 MiB buffer that is garbage once the
hash returns. Without a limit the runtime keeps the heap those buffers inflated
until a later collection and returns it only gradually: the 2026-10-27
production smoke run measured 544 MiB just after setup, against about 142 MiB
under load.

The value is that load figure, about 140 MiB, plus headroom for four
simultaneous sign-ins, about 290 MiB. As the runtime nears the limit it
collects sooner, so a burst's buffers are reclaimed instead of lingering.
The limit is soft: if live memory ever exceeds it, the collector caps its own
CPU use and the process grows past it rather than failing. Password-hash
concurrency and cost are separate security decisions; this limit does not
change them. `web.env` can override the value, since systemd lets
`EnvironmentFile` settings win over `Environment`.

A local smoke rehearsal on macOS (24 GiB) on 2026-10-28 measured, with
resident memory of the `flip web` process. Run both commands from `e2e` to
reproduce the comparison; the second applies the same runtime limit as the
production service:

```sh
e2e/setup.sh
cd e2e
env -u GOMEMLIMIT FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -smoke -out load-smoke-unlimited.md
GOMEMLIMIT=430MiB FLIP_BIN="$PWD/../bin/flip" go run ./tools/load -smoke -out load-smoke-limited.md
```

| Run | Setup peak | Load peak | Soak first -> last |
|---|---|---|---|
| No limit | 281.5 MiB | 460.8 MiB | 440.5 -> 454.9 MiB |
| `GOMEMLIMIT=430MiB` | 281.7 MiB | 443.2 MiB | 433.8 -> 436.9 MiB |

Both stay under 512 MiB locally, where the smoke run's three Accounts sign in
without the production burst. Confirm the production setup peak with the next
`-url` rehearsal against the host.

The 2026-10-29 production rehearsal reached 512 MiB in the rate-limit-resilience
phase while thousands of requests queued on the journal write lock. With
Recommendations scored before that lock (#452) and fresh last-seen touches
skipping it (#453), a local 25-Account `-profile resilience` run with
`GOMEMLIMIT=430MiB` on the same macOS host answered resilience at 171 ms p95 and
formed no queue. Its sampled resident peak was 498.5 MiB, but macOS did not
report swapped memory, so that run could not establish the 512 MiB combined
limit. `footprint -p <pid>` measured 95–110 MB through resilience, but does not
replace the resident-plus-swapped measure.

A second local 25-Account run used an Ubuntu 26.04 ARM64 VM (4 CPUs, 7.7 GiB
memory, no configured swap) and the same `GOMEMLIMIT=430MiB` resilience profile.
The load sampler read both `VmRSS` and `VmSwap` from `/proc/<pid>/status`. Setup
peaked at 453.4 MiB resident plus 0.0 MiB swapped. The peak after load began was
467.8 MiB resident plus 0.0 MiB swapped, still from the sign-ins. Linux RSS
then fell to about 91 MiB before the resilience phase; its resilience and
recovery peak was 125.4 MiB resident plus 0.0 MiB swapped. The combined-memory
gate passed. This establishes the limit for that local VM run; the production
host has different hardware and still needs its own rehearsal. The run's
separate Recommendation 429 gate failed on one refusal within the allowance.
The full report is in the PR body.

The 2026-10-30 production rehearsal then failed that gate on the host itself
at 686.0 MiB (512.3 MiB resident + 173.7 MiB swapped). Memory beyond
`GOMEMLIMIT` was live: every request in progress held its goroutine,
connection buffers and Snapshot copy. Because `database/sql` kept only two idle
connections, each request beyond the second also opened its own SQLite
connection. That connection reparsed the schema and kept a page cache in
memory outside the Go heap. On one vCPU, requests arrived faster than they
finished, so the number in progress grew until Caddy canceled them. A local
Ubuntu 26.04 VM shaped like the host (1 vCPU, 882 MiB, swap, `GOMAXPROCS=1
GOMEMLIMIT=430MiB`, the harness sharing it) reproduced this with the
production-sized corpus. A minute into resilience it held 3,583 goroutines,
about 2,000 open SQLite connections and 900 MiB resident plus swapped, and
the kernel then OOM-killed `flip web` (#464).

`flip web` now runs at most eight requests at once and refuses the excess
with `503 server_busy` (docs/architecture.md, "Serving requests"). The journal
keeps 16 idle connections for reuse. The same VM run then peaked at 280.0 MiB
(191.5 MiB resident + 88.5 MiB swapped) during a scheduler cycle, and held
145–170 MiB through the rest of resilience and recovery. It refused nothing
and answered no 5xx. Its recovery p95 was 370 ms against the 250 ms gate; the
warm-up p95 before any resilience traffic was already 407 ms on that VM. The
next `-url` rehearsal confirms the production host.

## Scheduler cycle

`flip-scorer.service` runs the cycle at startup and every five minutes,
outside `flip web`. It runs as `flip-market` in `/var/lib/flip-market`,
beside the collector, because a cycle writes `market.db`'s hourly rollup as
well as reading it. Both units name
`FLIP_GENERATION_DIR=/var/lib/flip-generations`; `flip web` loads the
newest generation there before it serves and installs each replacement within
a second. A generation it cannot read (an unknown format version, a truncated
or corrupt file) installs nothing and is logged as `flip web: refused
generation file`; the installed one then ages out, so `/health` reports it
like a stopped scorer.

The scorer's `CPUWeight=50`, half `flip-web`'s default, puts requests first
while still giving a 55 s cycle a third of a saturated vCPU, about 165 s of
the 300 s interval; the unit's comment holds the arithmetic. `Nice=19` would
starve it under sustained load, and a cycle that misses its interval makes
every Recommendation unavailable. The setting turns on systemd's CPU
controller, under which services share the vCPU by weight and `Nice` orders
only processes within one, so `flip-backup.service` yields to `flip web` by
`CPUWeight=1` as well as `Nice=19`. The load test's cycle gate settles both
weights on the host (#506).

Every cycle logs one `flip scorer: market pass` line naming how long
each stage took: bulk fetch, Prefilter history, Prefilter, timeseries fetch,
series, and scoring at each tier, then `flip scorer: published generation N`.
`tools/load` reports those lines from `flip-scorer.service`'s journal. Read them
first when a cycle runs long.

A cycle's own cost is CPU, memory and disk, never the journal. With a
production-sized market (about 1,060 admitted items and 3.65M `five_minute`
rows in the 168-hour Prefilter window), a 25-Account resilience run on one P
slowed every stage evenly, by about 1.45x. On the 1 GiB host the rest of a
long cycle is memory and disk. The cycle allocates about 6 GiB, and on a
swapping host each collection under `GOMEMLIMIT` touches swapped heap. The
Prefilter history read must not make SQLite sort the window. An item-ordered
read against the `(ts, item_id)` key spilled about 117 MB of sorted runs to
temporary files every cycle. During the 2026-10-29 rehearsal those files
shared the disk with 193 MiB of swap, and the cycle took 5m0.7s while the
vCPU was 48% idle (#456). `e2e/README.md` describes how to rerun the local
measurement.

Prefilter history reads complete hours from `market.db`'s `hourly` rollup.
Only the partial hours at the window's ends come from `five_minute`. Each
cycle reads about a twelfth of the raw window, so the stage no longer depends
on 80 MB of `five_minute` pages staying in page cache (#465). The first cycle
on a `market.db` without the rollup rolls up all 168 hours at about the old
read's cost. Later cycles roll up only the hour that has just closed, plus
any hour `flip collect` has written into since. The rollup adds roughly a
tenth of `five_minute`'s growth to the file.

## Pushed deploys

**Merging to `main` deploys to production**, with live Stripe and real
Accounts. That includes the unattended merges `ticket-afk.sh` makes. A push to
`main` runs the [Deploy workflow](../.github/workflows/deploy.yml), which:

1. Runs the whole [PR CI](../.github/workflows/pr-ci.yml) suite against the
   merged commit. Every job runs, whatever paths changed: the filters compare
   with the previous push and GitHub keeps only the newest pending run, so a
   filtered run could skip a change nobody tested. PR CI on pull requests keeps
   its path filters. One failing job means no deploy.
2. Reads the commit the host is running (where `/opt/flip` points) and runs
   [`shipped-changes.sh`](../deploy/shipped-changes.sh). When no server or
   website source, Go module file, Caddyfile, Caddy pin, unit or user and
   directory declaration differs from that commit (tests and notes do not
   count), the run ends before any backup or restart.
3. Otherwise builds, uploads and deploys as below.

The comparison is with the deployed commit, not the previous push, so a run
GitHub dropped while it was pending never leaves a change undeployed: when a
second merge lands during the first's deploy, the surviving run deploys both.
Deploys never overlap, and a newer push never cancels one in progress; it waits
in the `production-deploy` queue. After a deploy that fails without rolling
back, the symlink stays on the failed commit, so the next push compares with
that commit: repair the host by hand first (see [failed deploys](#failed-deploys)).

The manual run stays available, and always deploys the commit it is given
without CI or the comparison:

```sh
gh workflow run deploy.yml --ref main
```

The self-hosted macOS ARM64 runner builds the release and runs
[`deploy-release.sh`](../deploy/deploy-release.sh) as a transient root unit.
Cancellation or a lost connection leaves that unit running. Before retrying,
check public `/health` and its log, using the Actions run ID and attempt:

```sh
journalctl -u flip-deploy-RUN-ATTEMPT --output=cat --no-pager
```

Each attempt owns one SSH master in a private, short directory under `/tmp`
so its control socket fits macOS's path limit. Directory creation, SCP upload,
deployment, recovery probes, log collection and remote cleanup reuse that
transport while it is healthy. Every connection uses the pinned host key and
dedicated deploy identity, with the runner's SSH configuration excluded. This
reduces new connections against the host's per-address SSH rate budget, which
operator sessions also consume.

After a disconnect, the next SSH call reconnects to observe the same
`flip-deploy-RUN-ATTEMPT` unit; it never submits another deployment. Recovery
waits for the unit, including a pending `systemd-run` that could still create
it. Uploads stay on the host while it may need them. Once recovery establishes
that the unit has stopped or cannot start, runner cleanup may remove them.
For a lost session, the last `deploy: ` log line must be `deploy: finished`
for the workflow to report success. On ordinary exit, cleanup first applies
these upload rules, then closes the SSH master before deleting its local key,
known-hosts file and socket directory. A dead master does not block local
cleanup; an abandoned idle master expires after 60 seconds.

The SSH rehearsal uses real SSH and SCP against a disposable loopback sshd,
with only the host's systemd commands simulated. Run it with
`python3 deploy/deploy-workflow-ssh.test.py`; it needs Python 3 and OpenSSH's
server and clients, available on the macOS runner. The separate
`bash deploy/deploy-workflow.test.sh` covers disconnects before unit creation
and delayed starts without waiting for a real deployment.
`bash deploy/shipped-changes.test.sh` covers which changes count as shipping.

`/opt/flip` links to `/opt/flip-releases/COMMIT/`, containing `bin/flip`,
`web/dist` and `deploy/`. Deployment validates Caddy and the units, takes an
off-host backup and switches releases. It then installs the release's
`sysusers.d` and `tmpfiles.d` declarations into `/etc` and applies them, which
creates the market user and corrects its directories' modes and owners; both
are idempotent, so every deploy applies them before it installs a unit.
`market.db` lives at `data/market.db` under the collector unit's
`WorkingDirectory`, owned by its `User` and `Group`. When the release's
collector runs somewhere other than the installed one, the deploy stops the
timers and every `flip` service, moves `market.db` with its `-wal` and `-shm`
files if present, gives them the new owner, and only then installs the units,
so no timer can start an empty `market.db` in the new place. It stops the
services even if the old database is absent before the stop, since the
collector may create it before exiting. If both paths contain a database, or
the destination has a WAL or shared-memory file, the deploy requires manual
reconciliation before moving anything. The first deploy of the market
user moves it from `/var/lib/flip/data` to `/var/lib/flip-market/data`; later
deploys find it in place and move nothing. The cutover's scorer publishes into
an empty generation directory, so its health check waits for the first cycle.
Next the deploy installs changed config and restarts
every long-running service the release ships: its `flip-*` units that are not
`Type=oneshot`, today `flip-scorer` and `flip-web`; a service new to the host is also
enabled, while an installed one keeps its enablement. A restarted `flip web`
answers from the last generation as soon as it starts, while that generation
is fresh; the first deploy of the scorer waits for its first cycle. It leaves env files untouched and waits
up to three minutes for readiness through local Caddy. A failed restart rolls
back like a failed health check; a rollback stops and disables any service the
previous release does not ship before restarting that release's services, so
a rollback to a release without the scorer stops it and leaves that
release's `flip web` scoring in-process, as it did before. A rollback to a
release that runs the scorer as `flip` moves `market.db` back to
`/var/lib/flip/data` as `flip`'s before it restarts that release, and removes
the declarations; the market user and its directories stay, unused.
Successful deploys retain the serving release and its predecessor, recorded in
`.previous-release`.

## Planned maintenance

- Add required settings to `/etc/flip/web.env` or `/etc/caddy/caddy.env` before
  deploying the release that needs them.
- Install the Caddy version pinned in `deploy/validate-caddy.sh` before
  deploying a changed pin. Run that script before merging Caddyfile changes.
- After a deploy changes `caddy.service`, restart Caddy manually; systemd's
  daemon reload does not apply changes to a running service.
- A web restart answers from the last generation once it starts. A scorer
  restart interrupts nothing until its last generation is two intervals old,
  and runs a cycle at once. Require `/health` to recover before declaring
  maintenance done.

## Failed deploys

[Decision table and repairs](deployment-recovery.md#failed-deploys): backup
failures, schema restore and manual rollback.

## Recovery

Use [host recovery](deployment-recovery.md#replace-a-lost-host) after host loss.

## Host setup

Run host commands as root in Bash with `set -e`, from a checkout of the release
commit. Replace `HOST` with the public hostname and `COMMIT` with the release commit.
Allow inbound TCP 80/443 and operator SSH access. Point DNS at the host
before starting Caddy.

1. **Accounts and directories.** `flip` runs `flip web` and the backup;
   `flip-market` runs the scorer and the collector. The market user's
   declarations, the same files every deploy applies, create it and its
   directories:

   ```sh
   useradd --system --home /var/lib/flip --shell /usr/sbin/nologin flip
   useradd --system --home /var/lib/caddy --shell /usr/sbin/nologin caddy
   install -d -o flip -g flip -m 700 /var/lib/flip /var/lib/flip/data /var/lib/flip/deletions
   install -d -o caddy -g caddy -m 750 /var/lib/caddy /var/log/caddy
   install -d -m 755 /etc/flip /etc/caddy /opt/flip-releases
   install -D -m 644 deploy/sysusers.d/flip-market.conf /etc/sysusers.d/flip-market.conf
   install -D -m 644 deploy/tmpfiles.d/flip-market.conf /etc/tmpfiles.d/flip-market.conf
   systemd-sysusers /etc/sysusers.d/flip-market.conf
   systemd-tmpfiles --create /etc/tmpfiles.d/flip-market.conf
   ```

   | Path | Owner, mode | Holds |
   | --- | --- | --- |
   | `/var/lib/flip` | `flip`, 700 | `journal.db`, its pre-upgrade copies, the Deletion receipt ledger, `flip web`'s wiki cache |
   | `/var/lib/flip-market` | `flip-market`, 700 | `data/market.db` and the market processes' wiki cache, `.cache` |
   | `/var/lib/flip-generations` | `flip-market:flip`, 2750 | the scorer's generations |

   The market user cannot enter `/var/lib/flip`, and `flip` cannot enter
   `/var/lib/flip-market`. The setgid generation directory gives each
   generation the `flip` group, and the scorer's `UMask=0027` makes it
   group-readable, so `flip web` reads generations but cannot write, replace or
   remove one. The units repeat both boundaries with `InaccessiblePaths`.
   The market processes read `config.yaml` from `/var/lib/flip-market`, if
   one exists, and `flip web` from `/var/lib/flip`.

   Install Bash, curl, OpenSSL, `python3`, `sqlite3` and `lsof` if absent.

2. **Caddy.** On the host, install the verified, pinned binary:

   ```sh
   install -m 755 "$(deploy/validate-caddy.sh --bin)" /usr/local/bin/caddy
   ```

3. **flip.** Build the release on a trusted machine:

   ```sh
   GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -o bin/flip ./cmd/flip
   (cd web && npm ci && npm run build)
   ```

   Copy `bin/flip`, `web/dist` and `deploy/` into `/opt/flip-releases/COMMIT/`,
   preserving those paths, then `ln -s /opt/flip-releases/COMMIT /opt/flip`.
   Subsequent releases use [pushed deploys](#pushed-deploys).

4. **The loopback certificate.** On the trusted machine, create a private CA
   and use it to sign the upstream certificate for `localhost`, the name
   Caddy verifies. Keep the CA private key there.

   ```sh
   umask 077
   openssl genrsa -out ca.key 4096
   openssl req -x509 -new -key ca.key -sha256 -days 825 -subj "/CN=flip upstream CA" \
     -addext "basicConstraints=critical,CA:TRUE" -addext "keyUsage=critical,keyCertSign,cRLSign" -out ca.pem
   openssl genrsa -out upstream.key 2048
   openssl req -new -key upstream.key -subj "/CN=localhost" -out upstream.csr
   printf 'basicConstraints=CA:FALSE\nkeyUsage=digitalSignature,keyEncipherment\nextendedKeyUsage=serverAuth\nsubjectAltName=DNS:localhost\n' > ext.cnf
   openssl x509 -req -in upstream.csr -CA ca.pem -CAkey ca.key -CAcreateserial -days 397 -sha256 -extfile ext.cnf -out upstream.pem
   ```

   Transfer only `upstream.pem`, `upstream.key` and the public `ca.pem` over a
   private channel to the new host. As root on the host, from the directory
   holding those three transferred files:

   ```sh
   install -d -o flip -g flip -m 700 /etc/flip/tls
   install -o flip -g flip -m 600 upstream.pem upstream.key /etc/flip/tls/
   install -o root -g caddy -m 644 ca.pem /etc/caddy/flip-upstream-ca.pem
   openssl verify -CAfile /etc/caddy/flip-upstream-ca.pem -verify_hostname localhost \
     -purpose sslserver /etc/flip/tls/upstream.pem
   rm upstream.pem upstream.key ca.pem
   ```

   Track both certificate expiries. Verify a replacement upstream certificate
   as above and restart `flip-web.service` to load it. When replacing the CA,
   reissue the upstream certificate and update Caddy's trusted CA file too,
   then reload Caddy and check public `/health`.

5. **Secrets and settings.** Install and fill in the templates:

   ```sh
   install -m 644 deploy/env/caddy.env.example /etc/caddy/caddy.env
   install -m 600 deploy/env/web.env.example /etc/flip/web.env
   install -m 600 deploy/env/backup.env.example /etc/flip/backup.env
   ```

   Keep `web.env`, `backup.env` and the refresh recovery key in the password
   manager. Configure the off-host bucket, credentials and public recipients
   file ([journal backup](journal-backup.md), sections 1 and 5). For a new
   installation, create the refresh recovery key:

   ```sh
   install -o flip -g flip -m 600 /dev/null /etc/flip/recovery.keys
   echo "1 $(openssl rand -hex 32)" > /etc/flip/recovery.keys
   ```

   Initialize the Deletion receipt ledger for a new installation only;
   during [host recovery](deployment-recovery.md#replace-a-lost-host), restore
   the key and ledger instead:

   ```sh
   runuser -u flip -- /opt/flip/bin/flip accounts deletion-ledger init --ledger /var/lib/flip/deletions/ledger.json
   ```

   Configure `FLIP_MAIL_*` for Account email routes; they answer 503 without
   it. See [deployment configuration](architecture.md#deployment-configuration)
   for mail, billing and error-reporting settings.

6. **The backup monitor.** Create a dead-man's-switch check (for example on
   healthchecks.io) expecting a ping every hour with a grace period of about
   30 minutes, alerting you off-host. Set `FLIP_BACKUP_HEARTBEAT_URL` in
   `backup.env` to its ping URL; only successful backups ping it.

7. **Start.**

   ```sh
   cp deploy/Caddyfile /etc/caddy/Caddyfile
   cp deploy/systemd/* /etc/systemd/system/
   systemctl daemon-reload
   systemctl enable --now flip-scorer.service flip-web.service caddy.service flip-collect.timer flip-backup.timer
   systemctl start flip-backup.service    # the first backup, and the first ping
   curl -fsS --retry 35 --retry-all-errors --retry-delay 5 --retry-max-time 180 --max-time 10 https://HOST/health
   ```

   Require the readiness check to succeed; on timeout, inspect the service logs.
   Complete password recovery with an operator-controlled Account: receive
   the email, follow its link and sign in. `/health` does not check mail.

8. Configure [deploy access](#configure-ssh-and-the-production-environment).

## Configure SSH and the production environment

**The `deploy` user.** The deploy key is root-equivalent: whoever can run
`systemd-run` as root can run any command as root. Generate it on a trusted
machine, upload it to the production secrets, then delete the local key files:

```sh
ssh-keygen -t ed25519 -N '' -C flip-deploy -f flip-deploy
```

As root on the host, with `flip-deploy.pub` copied over:

```sh
useradd --create-home --shell /bin/sh deploy
usermod -aG systemd-journal deploy    # reads the deploy unit's log
install -d -o deploy -g deploy -m 700 /home/deploy/.ssh
# restrict: no port, agent or X11 forwarding and no terminal.
echo "restrict $(cat flip-deploy.pub)" > /home/deploy/.ssh/authorized_keys
chown deploy:deploy /home/deploy/.ssh/authorized_keys
chmod 600 /home/deploy/.ssh/authorized_keys
echo "deploy ALL=(root) NOPASSWD: $(command -v systemd-run)" > /etc/sudoers.d/flip-deploy
chmod 440 /etc/sudoers.d/flip-deploy
visudo -cf /etc/sudoers.d/flip-deploy
rm flip-deploy.pub
cut -d' ' -f1,2 /etc/ssh/ssh_host_ed25519_key.pub    # the pinned host key
```

**The `production` environment.** In the repository's settings, create the
`production` environment, limit its deployment branches to `main`, and set
three secrets, then delete the local key files:

| Secret | Value |
| --- | --- |
| `DEPLOY_SSH_KEY` | the private key, `flip-deploy` |
| `DEPLOY_HOST` | the name or address the runner connects to |
| `DEPLOY_HOST_KEY` | the host key line printed above, read on the host itself |

After rebuilding the host, read its new key on the host and update
`DEPLOY_HOST_KEY`. Rotate the deploy key by replacing `authorized_keys` and
`DEPLOY_SSH_KEY` with a new pair.
