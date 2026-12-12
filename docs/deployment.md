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
          flip scorer ──▶ /var/lib/flip-generations/<deploy>/current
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

The 1 GiB host (2 GiB swap) holds `flip web` and the scorer, each under its
own soft `GOMEMLIMIT` set in its unit. The load test's memory gate is 512 MiB,
resident plus swapped, summed over both.

- `flip web`, 430 MiB: about 140 MiB serving, plus headroom for simultaneous
  sign-ins, whose 64 MiB Argon2id buffers are garbage once the hash returns.
  Near the limit, the runtime reclaims them sooner. `web.env` can override
  the value, because `EnvironmentFile` wins over `Environment`.
- The scorer, 320 MiB: one cycle's working heap.
- Memory beyond the limits is live request state. Unbounded concurrency on
  one vCPU once grew it until the kernel OOM-killed `flip web` (#464). The
  request cap in [architecture](architecture.md) ("Serving requests") bounds it.

Open (#506): the sum passes the gate between cycles, at about 440 MiB, but
not for 10–20 s after each publish, peaking at 594 MiB. At that moment
`flip web` is installing the new generation while the scorer still holds its
cycle's heap.

## Scheduler cycle

`flip-scorer.service` runs the cycle at startup and every five minutes. It
runs as `flip-market`, beside the collector, because a cycle writes
`market.db`'s hourly rollup. `flip web` loads the newest generation from
`FLIP_GENERATION_DIR` before it serves, then installs each replacement within
a second. An unreadable generation logs `flip web: refused generation file`
and installs nothing. The installed generation then ages out, and `/health`
reports a stopped scorer.

The units' `CPUWeight` comments explain how the CPU is shared. On the host,
at `CPUWeight=50`, cycles under a saturating 25-Account load took 49–70 s of
the 300 s interval (#506).

When a cycle runs long, read its `flip scorer: market pass` line in
`flip-scorer.service`'s journal, which times each stage. A cycle costs CPU,
memory and disk, never the journal. Past misses came from disk contention
between swap and SQLite temporary files (#456).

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
transport while it is healthy. Every connection, including the comparison's
read, uses the pinned host key, the dedicated deploy identity and the
[key exchange policy](#hybrid-ssh-key-exchange) from
[`ssh-policy.sh`](../deploy/ssh-policy.sh), with the runner's SSH configuration
excluded. This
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
with only the host's systemd commands simulated; it also covers the key
exchange policy and preflight against a hybrid and a classical-only host. Run it with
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
enabled, while an installed one keeps its enablement. The scorer restarts
first. `flip-web` restarts only once the release's binary, run as `flip scorer
ready` with the release's `flip-web` user, working directory and
`FLIP_GENERATION_DIR`, reports a generation it would serve; the deploy waits up
to three minutes for one and otherwise rolls back
([What a deploy guarantees to requests](#what-a-deploy-guarantees-to-requests)).
A deploy that already stopped `flip-web` to move `market.db` restarts it
without that wait. It leaves env files untouched and waits
up to three minutes for readiness through local Caddy. A failed restart rolls
back like a failed health check; a rollback stops and disables any service the
previous release does not ship before restarting that release's services, so
a rollback to a release without the scorer stops it and leaves that
release's `flip web` scoring in-process, as it did before. A rollback to a
release that runs the scorer as `flip` moves `market.db` back to
`/var/lib/flip/data` as `flip`'s before it restarts that release, and removes
the declarations; the market user and its directories stay, unused.
Successful deploys retain the serving release and its predecessor, recorded in
`.previous-release`. They remove generation directories belonging to retired
releases and to earlier attempts at redeploying the serving commit.

## What a deploy guarantees to requests

A deploy that passes its health check fails no request: none gets a 5xx or a
connection error because of it, and none is cut off.

- **No restart gap.** `systemctl restart flip-web` stops the old process before
  the new one listens. Caddy retries a refused upstream connection every
  250 ms for up to 60 s (`lb_try_duration` in the
  [Caddyfile](../deploy/Caddyfile)), so a request that arrives in the gap
  waits and is answered by the new process instead of getting a 502. A
  refused connection reached no handler, so the retry is safe for any method.
- **Every accepted request is answered.** On SIGTERM `flip web` stops
  accepting connections and answers every request it has accepted, whether
  it is still waiting for a work slot or already running, before it exits.
  Each handler completes within the 20 s response deadline or receives a
  complete `503 server_busy` answer; no partial response is sent. The web
  server's 45 s write deadline bounds socket writes. Shutdown drains for up to
  50 s; `TimeoutStopSec=60s` leaves room to close the journal. Caddy retries
  a refused connection for up to 60 s and allows 150 s for upload, retry and
  the complete answer.
- **Answers from a usable generation at once.** The restarted `flip web` has a
  fresh, scored generation in a format it reads, so Recommendations and
  Quotes answer from it immediately, including when the release changes the
  generation directory or format. Each deploy attempt publishes into its own
  generation directory; until the new scorer publishes a servable generation,
  the old `flip web` keeps reading its original directory.

A request that arrives during the restart takes longer: it waits for the old
process to drain and the new one to start, usually well under a second.

Not covered: a deploy that moves `market.db` stops `flip-web` with every other
service, so requests in that window wait up to 60 s in Caddy and then get a
502, and the restarted `flip web` serves whatever generation it finds. A failed deploy's
rollback stops every service before it reads the journal's schema version. A
manual `systemctl restart caddy.service`, Caddy upgrades and host maintenance
interrupt service.

## Planned maintenance

- Add required settings to `/etc/flip/web.env` or `/etc/caddy/caddy.env` before
  deploying the release that needs them.
- Install the Caddy version pinned in `deploy/validate-caddy.sh` before
  deploying a changed pin ([Changing the Caddy pin](#changing-the-caddy-pin)).
  Run that script before merging Caddyfile changes.
- After a deploy changes `caddy.service`, restart Caddy manually; systemd's
  daemon reload does not apply changes to a running service.
- A manual `systemctl restart flip-web` fails no request either, and
  answers from the last generation once it starts. A scorer restart
  interrupts nothing until its last generation is two intervals old, and runs
  a cycle at once. Require `/health` to recover before declaring maintenance
  done.

### Changing the Caddy pin

A deploy refuses a release whose pin differs from the installed Caddy and
leaves the host unchanged, and merging deploys. So the host runs the new
Caddy, with the current Caddyfile, before the pin change merges:

1. On the host, as root, check out the pull request's head commit and fetch
   the pinned release; `--bin` verifies it against the pinned SHA-512.
2. Validate the installed Caddyfile with the new binary, the way a deploy
   does, then install it and restart. A reload keeps the old binary running;
   the restart interrupts service for a few seconds.

   ```sh
   (
     set -e
     caddy="${CADDY_BIN:-/usr/local/bin/caddy}"
     caddyfile="${CADDYFILE:-/etc/caddy/Caddyfile}"
     caddyenv="${CADDY_ENV:-/etc/caddy/caddy.env}"
     new="$(deploy/validate-caddy.sh --bin)"
     scratch="$(mktemp -d)"
     trap 'rm -rf "$scratch"' EXIT

     set -a; . "$caddyenv"; set +a
     FLIP_ACCESS_LOG="$scratch/access.log" HOME="$scratch" XDG_DATA_HOME="$scratch" XDG_CONFIG_HOME="$scratch" \
       "$new" validate --config "$caddyfile" --adapter caddyfile
     cp -p "$caddy" "$caddy.previous"
     install -m 755 "$new" "$caddy"
     systemctl restart caddy.service
     "$caddy" version
     curl -fsS --retry 10 --retry-all-errors --retry-delay 2 --max-time 10 https://HOST/health
   )
   ```

3. Merge. The deploy validates the release's Caddyfile with the installed
   binary and reloads Caddy if the Caddyfile changed.

If the health check fails, put `/usr/local/bin/caddy.previous` back and
restart Caddy before merging anything. A pin change that merged first fails
its deploy before the backup; install the new Caddy as above and run the
Deploy workflow again from `main`.

### Replacing the public certificate

The Caddyfile requests a P-384 leaf (`key_type`). Caddy keeps serving a
certificate already in its storage until renewal, whatever its key type, so a
P-256 certificate issued before the change stays until it is replaced. After
the deploy that changed `key_type` (check with step 1), move the stored
certificate aside and restart Caddy, which then obtains a P-384 one. HTTPS
fails until the CA issues it, usually seconds. A reload is not enough: the
running process keeps the old certificate in memory.

1. See the served leaf's key with the
   [verifier](#verifying-the-public-certificate); its `leaf` line names it.

2. Replace it. Storage is the caddy user's `~/.local/share/caddy`; the
   directory under `certificates/` names the issuer.

   ```sh
   certs=/var/lib/caddy/.local/share/caddy/certificates
   ls -d "$certs"/*/HOST
   aside="/var/lib/caddy/replaced-$(date +%Y%m%d%H%M%S)"
   install -d -o caddy -g caddy -m 700 "$aside"
   for dir in "$certs"/*/HOST; do mv "$dir" "$aside/$(basename "$(dirname "$dir")")"; done
   systemctl restart caddy.service
   curl -fsS --retry 10 --retry-all-errors --retry-delay 3 --max-time 10 https://HOST/health
   ```

3. [Verify the public certificate](#verifying-the-public-certificate) and
   smoke-test sign-in and RuneLite linking. Delete `$aside` once the verifier
   passes.

If issuance fails (`journalctl -u caddy.service` names the ACME error), stop
Caddy, move each saved directory back to `$certs/ISSUER/HOST` and start it;
the old certificate then serves until the cause is fixed. Each replacement
counts against the CA's duplicate-certificate rate limit (Let's Encrypt allows
five a week), so do not repeat it in a loop.

### Verifying the public certificate

Run this after every certificate replacement or Caddy pin change, from the
operator's machine (a `go build -o bin/flip ./cmd/flip` checkout) or on the
host as `/opt/flip/bin/flip`. It makes one TLS 1.3 handshake, sends no
request and needs no Account credentials. Always name the host: nothing
defaults it.

```sh
bin/flip verify-https --host HOST
```

It prints what was served, then passes only when the chain is trusted for
`HOST` by the system's roots, the leaf is ECDSA P-384, and key exchange
negotiated `X25519MLKEM768`:

```
protocol  TLS 1.3
group     X25519MLKEM768
leaf      ECDSA P-384
...
chain     trusted for HOST
OK: HOST serves a trusted ECDSA P-384 leaf over TLS 1.3 with X25519MLKEM768
```

Any other result exits non-zero and lists every unmet requirement:

| Failure | Meaning | Fix |
| --- | --- | --- |
| `leaf key is ECDSA P-256, want ECDSA P-384` | The certificate issued before `key_type` changed still serves | [Replace it](#replacing-the-public-certificate) |
| `negotiated X25519, want X25519MLKEM768` | Caddy offers no hybrid group: a `curves` option or an old Caddy | Remove `curves`; check `caddy version` against the pin |
| `certificate is not trusted for HOST` | Wrong name, an unfinished issuance (Caddy's internal CA), or an expired chain | Check the name, then `journalctl -u caddy.service` |
| `TLS 1.3 handshake with …` | Nothing answers, or the peer refuses TLS 1.3 | Check `systemctl status caddy.service` and the firewall |

`--connect ADDRESS:443` checks one server directly while `HOST` names the
certificate, and `--ca-file` replaces the system roots, for a staging CA.

A passing verifier proves the handshake, not the clients. Then, with an
operator-controlled Account:

1. **Browser sign-in.** In a new private window open `https://HOST/login`. The
   address bar must show no certificate warning. Sign in, open a personal page
   such as History, then sign out. Chrome's DevTools Security panel should
   show TLS 1.3, `X25519MLKEM768` and ECDSA.
2. **RuneLite linking.** With the Plugin's **Server address** set to
   `https://HOST`, press **Connect**, approve in the browser and confirm the
   Sidebar reads personal data and a new entry appears under Linked devices
   (`/account/devices`). Close and reopen RuneLite: it reconnects without
   approval. Then revoke that Linked device and confirm the Plugin shows
   **Reconnect required**. RuneLite's JVM trusts the public CA itself, so a
   failure here, when the browser passes, points at the JVM's trust store
   ([diagnosis](local-https-runelite.md#6-verify-and-diagnose)).

Any other failure after a passing verifier is not the certificate's; check
`journalctl -u flip-web.service`.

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

   The hop's key agreement and its authentication are separate. Caddy and
   `flip web` both offer Go's default TLS 1.3 groups, so the loopback
   connection's keys come from hybrid `X25519MLKEM768`; neither side may
   narrow its groups (no `tls_curves` on the transport). Authentication stays
   classical: the RSA private CA below and the RSA signature `flip web` makes
   in each handshake. Hybrid key agreement protects recorded traffic from a
   future quantum attacker; it does not make the upstream's identity
   quantum-resistant. If Caddy cannot verify that identity (another issuer,
   or a certificate not valid for `localhost`), it retries the handshake for
   `lb_try_duration`, 60 s, then answers 502, and logs the `x509` error.
   `TestCaddyVerifiesFlipWebOverHybridTLS` in `e2e/` checks both properties
   against the pinned Caddy.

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

### Hybrid SSH key exchange

Deploy connections negotiate their session keys under `DEPLOY_SSH_KEX`, a
`production` environment variable read by
[`ssh-policy.sh`](../deploy/ssh-policy.sh):

- unset or `preferred`: OpenSSH's own order, which offers the hybrid
  post-quantum exchanges (`mlkem768x25519-sha256`, then
  `sntrup761x25519-sha512`) first and still accepts a classical one;
- `required`: only the hybrids, so a classical-only peer fails the connection,
  before authentication and upload, with `no matching key exchange method found`.

Verify readiness on the actual machines before requiring it
([OpenSSH post-quantum guidance](https://www.openssh.org/pq.html)):

1. On the host, as root, the server must offer a hybrid:

   ```sh
   ssh -V    # OpenSSH 9.9 or later for mlkem768x25519-sha256
   sshd -T | grep '^kexalgorithms'
   ```

2. On the runner, with the deploy's own credentials and pinned host key:

   ```sh
   gh workflow run ssh-preflight.yml --ref main
   gh run watch --exit-status    # choose the SSH preflight run
   ```

   The log must end `ok   deploy@HOST negotiated hybrid key exchange ...`.

3. From each operator client, through its usual configuration:

   ```sh
   deploy/ssh-kex-preflight.sh root@HOST
   ```

   [`ssh-kex-preflight.sh`](../deploy/ssh-kex-preflight.sh) offers only the
   hybrids, authenticates, runs `true` and names the negotiated exchange. A
   classical-only peer fails with its offer and what to change; a host key that
   does not match the pin fails as before.

4. Require it, then deploy and watch the comparison and Deploy steps succeed:

   ```sh
   gh variable set DEPLOY_SSH_KEX --env production --body required
   ```

   `gh variable delete DEPLOY_SSH_KEX --env production` returns to `preferred`.
   On each operator client, first list the exchanges its installed OpenSSH
   supports:

   ```sh
   ssh -Q kex
   ```

   In that client's `Host` block, set `KexAlgorithms` to only the hybrid names
   from that output (one or more of `mlkem768x25519-sha256`,
   `sntrup761x25519-sha512`, and `sntrup761x25519-sha512@openssh.com`), then
   rerun `deploy/ssh-kex-preflight.sh root@HOST`. Do not copy an unsupported
   name: OpenSSH rejects the entire `KexAlgorithms` directive in that case.

A hybrid exchange protects recorded sessions from later decryption. It does
not change authentication: the pinned host key (`DEPLOY_HOST_KEY`), the deploy
identity (`DEPLOY_SSH_KEY`) and operator keys remain Ed25519 signatures.
Replacing them with post-quantum signatures is a separate migration, rotating
the host key, both secrets and `authorized_keys` once OpenSSH on the runner,
host and operator clients supports such a signature algorithm.
