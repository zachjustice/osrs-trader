# Production deployment: one host, Caddy in front

The supported production topology is one Linux host running Caddy and one
`flip web` as systemd services, with the market collector and the publishing
journal backup on systemd timers. Every file it needs is under
[`deploy/`](../deploy/):

| File | Installed as |
| --- | --- |
| `Caddyfile` | `/etc/caddy/Caddyfile`; later changes ship with each [pushed deploy](#pushed-deploys) |
| `env/caddy.env.example` | `/etc/caddy/caddy.env` |
| `env/web.env.example` | `/etc/flip/web.env` |
| `env/backup.env.example` | `/etc/flip/backup.env` |
| `systemd/*.service`, `systemd/*.timer` | `/etc/systemd/system/`; later changes ship with each pushed deploy |
| `validate-caddy.sh` | not installed; pins and checks the Caddy release, and each deploy reads the pin from the release's copy |
| `deploy-release.sh` | not installed; each deploy copies it to the host and runs it once ([Pushed deploys](#pushed-deploys)) |

Other reverse proxies are unsupported operator adaptations: nothing tests
them, and they must reproduce every Caddy property below themselves.

## What this topology is

**One failure domain.** There is no warm standby, no failover and no
high-availability claim. Planned maintenance (an OS upgrade, a reboot, a new
`flip` binary) and host failure both mean downtime for every Account and
every Plugin until the host is back.

**Recovery is from encrypted off-host backups.** The hourly backup
([`journal-backup.md`](journal-backup.md)) bounds the recovery point at one
hour: a lost host loses at most the last hour of writes. The recovery time
objective is at most four hours from deciding to rebuild to serving again,
and the release rehearsal measures it by running [Recovery](#recovery) on a
fresh host. `market.db` is not backed up; the collector rebuilds it.

**One `flip web` per journal.** Each process runs its own market scheduler,
billing reconciler, per-Account rate limiters and on-demand Quote cache. A
second process over the same `journal.db` would fetch the market twice per
tick, reconcile billing twice, and give every Account two independent rate
budgets. Scale this server up, not out.

**The single-server model** this rests on:

- `journal.db` is SQLite in WAL mode: readers never block the writer or each
  other, and `flip journal backup` snapshots it while `flip web` serves.
- SQLite admits one writer at a time. Every connection sets a 5-second busy
  timeout, so a contended write waits its turn rather than failing; writes are
  short transactions, and slow work such as password hashing runs before the
  transaction opens.
- Caches and work queues are bounded and fixed in code, not configuration:
  each rate limiter tracks at most 10,000 keys, the Quote cache keeps at most
  256 results per market generation and runs at most 2 evaluations at once,
  and browser error reports queue at most 64 before dropping.

Measure this model on the release host with the [operator load
rehearsal](../e2e/README.md#operator-load-rehearsal). Its Markdown result
records the host and evaluates the representative and rate-limit-resilience
gates separately; include it verbatim in the release record.

## Request path

```
client ──HTTPS :443──▶ Caddy ──HTTPS 127.0.0.1:8443──▶ flip web
         HTTP :80 ──▶ Caddy: 308 to https://FLIP_HOST
```

Caddy alone listens on 80 and 443. It:

- obtains and renews the certificate for `FLIP_HOST` and redirects HTTP to
  HTTPS; any other host is dropped on HTTP and offered no certificate on
  HTTPS, and a Host that differs from the TLS server name gets 421;
- caps request bodies at 2 MiB, above `flip`'s largest accepted request (an
  Offer upload's 1 MiB), so `flip`'s own per-route limits decide; and sets
  explicit header, body, write, idle, dial and upstream-response timeouts;
- caches nothing and compresses nothing;
- replaces `X-Forwarded-For`, `-Proto` and `-Host` with what it observed and
  strips `Forwarded` and `X-Real-IP`, so a client cannot forge them;
- writes a JSON access log with Plugin authorization handles, PKCE values and
  token-shaped query parameters replaced, and with `Authorization`, `Cookie`,
  `Set-Cookie`, `X-CSRF-Token`, `Stripe-Signature` and `Location` removed.

`flip web` keeps its own TLS on loopback, with a certificate from a private
CA that Caddy trusts, so the server never gains a plain-HTTP mode. It trusts
forwarded headers only from `127.0.0.1` (`FLIP_WEB_TRUSTED_PROXIES`); a local
process on the host can therefore claim any client address, which is why the
host runs nothing else.

`e2e/deploy_caddy_test.go` runs the shipped `Caddyfile` under the pinned
release in front of the compiled server and checks password recovery through
SMTP and sign-in, the redirect, host validation, header replacement and log
redaction. `deploy/validate-caddy.sh`
checks formatting and runs `caddy validate`; CI runs both on its macOS runner.
CI cannot run the Linux release, systemd, real ACME issuance on ports 80 and
443, or the backup heartbeat, so the release rehearsal covers those: run
`systemd-analyze verify` on the units, issue a real certificate, let each
timer fire, and stop a backup to see the monitor alert.

Complete password recovery from the public site with an operator-controlled
Account before release: receive the email, follow its link, and sign in with
the new password. CI's SMTP capture cannot prove the host can reach the real
mail provider, and `/health` does not check email delivery. If the host cannot
reach Postmark on port 587, verify STARTTLS and authentication on its supported
port 2525 before setting `FLIP_MAIL_SMTP_PORT=2525`.

## Proxy trust is explicit

`FLIP_WEB_TRUSTED_PROXIES` has no default. Unset, `flip web` refuses to start
and names it. Set it to:

- `127.0.0.1` behind Caddy on the same host, as here;
- `none` when clients connect directly, as with local RuneLite
  ([`local-https-runelite.md`](local-https-runelite.md)): forwarded headers
  are then ignored from every peer.

## Host setup

As root, on a fresh host. `HOST` is the canonical name, which DNS must
already point at the host.

1. **Accounts and directories.**

   ```sh
   useradd --system --home /var/lib/flip --shell /usr/sbin/nologin flip
   useradd --system --home /var/lib/caddy --shell /usr/sbin/nologin caddy
   install -d -o flip -g flip -m 700 /var/lib/flip /var/lib/flip/data /var/lib/flip/deletions
   install -d -o caddy -g caddy -m 750 /var/lib/caddy /var/log/caddy
   install -d -m 755 /etc/flip /etc/caddy /opt/flip-releases
   ```

   The operator runbooks also need `python3`, `sqlite3` and `lsof`; install
   any the image lacks.

2. **Caddy**, at the release `deploy/validate-caddy.sh` pins, verified
   against the checksum pinned there, installed as `/usr/local/bin/caddy`.

3. **flip**, built from the release commit on a trusted machine for Linux
   amd64. Install the first release by hand in the
   [release layout](#pushed-deploys): copy `bin/flip` to
   `/opt/flip-releases/COMMIT/bin/flip` and `web/dist` to
   `/opt/flip-releases/COMMIT/web/dist`, then
   `ln -s /opt/flip-releases/COMMIT /opt/flip`. `flip web` finds the page
   shells beside its binary. The later steps need this binary before the
   service exists to deploy to; every release after it is a
   [pushed deploy](#pushed-deploys).

4. **The loopback certificate.** On the trusted machine, create a private CA
   and use it to sign the upstream certificate for `localhost`, the name
   Caddy verifies. Keep `ca.key`, `upstream.csr` and `ext.cnf` on that machine.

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

   Renew `upstream.pem` with the same CA before it expires; Caddy needs no
   change. The Caddy e2e test rehearses the upstream TLS connection with a
   separate CA certificate, a signed `localhost` certificate and its key.

5. **Secrets and settings.** Copy each `deploy/env/*.example` into place and
   fill it in. `web.env` and `backup.env` are `root:root 0600`; systemd reads
   them before dropping privileges. Keep a copy of both in the password
   manager: recovery and restore-check need them. Create the refresh recovery
   key and the Deletion receipt ledger as `flip` for a new installation, and
   put the backup recipients file in place
   ([`journal-backup.md`](journal-backup.md) section 1). During recovery,
   restore the ledger in [Recovery](#recovery) instead of initializing an
   empty one:

   ```sh
   install -o flip -g flip -m 600 /dev/null /etc/flip/recovery.keys
   echo "1 $(openssl rand -hex 32)" > /etc/flip/recovery.keys
   ```

   For a new installation only:

   ```sh
   runuser -u flip -- /opt/flip/bin/flip accounts deletion-ledger init --ledger /var/lib/flip/deletions/ledger.json
   ```

   Mail stays optional at startup and mandatory per route
   ([`architecture.md`](architecture.md#deployment-configuration)): without
   `FLIP_MAIL_*`, Account email routes answer 503.

6. **The backup monitor.** Create a dead-man's-switch check (for example on
   healthchecks.io) expecting a ping every hour with a grace period of about
   30 minutes, alerting you somewhere other than this host. Its ping URL is
   `FLIP_BACKUP_HEARTBEAT_URL`. The backup pings only after it succeeds, so a
   failure, a timer that stopped firing, and a dead host all alert.

7. **Start.**

   ```sh
   cp deploy/Caddyfile /etc/caddy/Caddyfile
   cp deploy/systemd/* /etc/systemd/system/
   systemctl daemon-reload
   systemctl enable --now flip-web.service caddy.service flip-collect.timer flip-backup.timer
   systemctl start flip-backup.service    # the first backup, and the first ping
   curl -fsS https://HOST/health
   ```

   Point an uptime monitor at `https://HOST/health`: it answers 503 exactly
   when Recommendations are unavailable.

8. **Pushed deploys**: the `deploy` user and the `production` environment
   below.

## Pushed deploys

The Deploy workflow (`.github/workflows/deploy.yml`) releases the commit of
the ref it is run on. On the self-hosted runner it builds a Linux amd64
`flip` and the website, then, over SSH as `deploy`, copies the release and
[`deploy/deploy-release.sh`](../deploy/deploy-release.sh) into a temporary
directory and runs the script as a transient root unit,
`flip-deploy-RUN-ATTEMPT`. systemd owns that unit, so the deploy finishes
even if the runner sleeps or its connection drops; after a dropped session
the job reconnects, waits for the unit, and judges it by its log. The job
prints the unit's journal and passes or fails with the script's exit
status. Nothing about deploying is installed on the host.

**Release layout.** `/opt/flip` is a symlink to the serving release under
`/opt/flip-releases/COMMIT/`, each holding `bin/flip`, `web/dist` and
`deploy/` (the `Caddyfile`, `validate-caddy.sh` and `systemd/` the release was
built with). Units and runbooks use only `/opt/flip`. A deploy:

1. refuses to start while another holds `/run/flip-deploy.lock`;
2. unpacks the release beside the others;
3. checks the release's configuration, and stops with the host unchanged if
   any check fails: the installed Caddy is the release pinned in
   `validate-caddy.sh` (a mismatch names both versions; upgrading Caddy stays
   a manual step), the `Caddyfile` passes `caddy validate` under the
   installed Caddy and the host's `/etc/caddy/caddy.env`, and the units pass
   `systemd-analyze verify`;
4. runs `systemctl start flip-backup.service` and stops there if it fails,
   so the newest backup always predates any schema upgrade the new binary
   makes;
5. reads the journal's schema version (`PRAGMA user_version` through
   `sqlite3`) and renames a new symlink over `/opt/flip`;
6. installs each unit and the `Caddyfile` that differs from the host's copy,
   removes unit names dropped by the new release, runs
   `systemctl daemon-reload` if the unit file set changed, and
   `systemctl reload caddy` if the `Caddyfile` did, then restarts `flip-web`.
   Unchanged files cause no reload, and env files are never touched. The
   collector and backup timers pick up the new binary on their next run;
7. waits up to three minutes for `https://HOST/health`, with `HOST` taken
   from `FLIP_WEB_ORIGIN` and asked of local Caddy, to answer 200. The
   scheduler ticks at startup, so a 503 that long after a restart is a real
   failure. A failed check rolls back when it is safe; see
   [Failed deploys](#failed-deploys);
8. keeps the serving and previous releases and removes the rest.

Each release records the directory name it replaced in `.previous-release`.
A retry of the serving commit uses this marker to keep the same predecessor,
so a successful retry after a health timeout also prunes older releases.
An empty marker means there was no predecessor.

For a serving release without a marker, a retry infers the predecessor only
when exactly one other release exists; with none, it records an empty marker.
With several other releases, it stops before backup or service changes.
Identify the known previous release from the deploy journal, then record
its directory name as root before retrying:

```sh
printf '%s\n' PREVIOUS > /opt/flip/.previous-release
```

`PREVIOUS` must name a distinct directory under `/opt/flip-releases`, not a
path or symlink. Do not choose it by commit ordering or modification time.

It removes its temporary directory and lock on every exit. A lock whose pid
is gone means a deploy was killed before cleaning up: read its journal,
check what `/opt/flip` points at, then remove `/run/flip-deploy.lock`.

**Settings land before the change that needs them.** A release reads
`/etc/flip/web.env` when `flip-web` starts, and one missing a required key
refuses to start and fails its health check. Add a new required setting to
the host before merging the change that requires it; flip ignores keys it
does not know, so the serving release keeps running with it in place. The
same holds for a `Caddyfile` that uses a new `caddy.env` variable: the
deploy validates it against the host's file and stops if the variable is
missing.

**A changed `caddy.service` is installed, not applied.** The deploy reloads
systemd, which does not restart a running Caddy; after a deploy that changed
`caddy.service`, run `systemctl restart caddy` in a quiet moment. Upgrading
Caddy is likewise manual: install the release `validate-caddy.sh` pins, then
deploy.

### Failed deploys

When the new release does not answer 200 in time, the deploy compares the
journal's schema version with the one it read before the swap. Every
outcome fails the job, so the bad commit stays visible:

| The deploy finds | It does | The operator |
| --- | --- | --- |
| no previous release | nothing more; `/opt/flip` stays on the new release | fixes the host or deploys a fixed commit |
| the schema version unchanged | links the previous release, restores its recorded units and `Caddyfile` (reloading systemd or Caddy for whatever differs), restarts `flip-web` once and checks `/health` again; the job names the rollback. For a predecessor without `deploy/`, the deploy records the host's files there before making changes | deploys a fixed commit |
| file restoration or a reload fails during rollback | still attempts to restart `flip-web` on the previous release and, if it starts, checks `/health`; the job reports both the file and service outcomes | repairs the host files and reloads the affected component before relying on the service |
| the rollback also unhealthy | stops without retrying; `/opt/flip` stays on the previous release | investigates the host: two releases failing points at Caddy, `web.env` or the machine |
| the schema version advanced, or unreadable | restarts `flip-web` on the new release without rolling back: the previous binary may refuse the journal; `/opt/flip` stays on the new release | deploys a fixed commit, or restores the journal as below |

A healthy fix is the shorter path when the failure is understood. Otherwise
put the old release back on a journal from before the upgrade. The failure
message names both versions and the pre-upgrade copy the upgrade wrote,
`/var/lib/flip/data/journal.db.vOLD-pre-vNEW-TIMESTAMP`. That copy holds
everything up to the upgrade; anything the failed release wrote after it is
lost. If the deletion ledger gained a receipt since the deploy started (the
failed release deleted an Account), do not use the copy: restore the backup
the deploy took first, through
[Restoring a journal backup](account-deletion.md#restoring-a-journal-backup),
which reapplies deletions. Otherwise, as root:

```sh
systemctl stop flip-collect.timer flip-backup.timer
systemctl stop flip-web.service flip-collect.service flip-backup.service
cd /var/lib/flip/data
# The upgraded journal's WAL must not be replayed into the restored copy.
for f in journal.db journal.db-wal journal.db-shm; do
  [ -e "$f" ] && mv "$f" "$f.failed-deploy"
done
install -o flip -g flip -m 600 journal.db.vOLD-pre-vNEW-TIMESTAMP journal.db
```

Then run the manual release rollback below. It restores the previous
release's recorded units and `Caddyfile` before starting `flip-web`.

The `.failed-deploy` files and the pre-upgrade copy are plaintext journals;
remove them once the restored host is healthy, as
[Account deletion](account-deletion.md) requires of every such copy.

To go back to the previous release by hand when the journal schema did not
change, run this same procedure as root. `PREVIOUS` is the recorded predecessor
from the deploy log or `.previous-release`. A legacy predecessor's `deploy/`
contains the host snapshot taken before its first release-bound deploy. Timers
start again only where the previous release ships them and they are enabled,
so the procedure also works after the journal restore above has stopped them.
A deploy disables the timers a release removes, so list in
`removed_enabled_timers` each timer whose "TIMER was STATE and enabled before
removal" line appears in the failed deploy's log.

```sh
set -e
failed=$(readlink -f /opt/flip)
previous=/opt/flip-releases/PREVIOUS
test -d "$previous/deploy/systemd" && test -f "$previous/deploy/Caddyfile"
removed_enabled_timers=()
for timer in flip-collect.timer flip-backup.timer; do
  if systemctl is-active --quiet "$timer"; then systemctl stop "$timer"; fi
done
systemctl stop flip-web.service flip-collect.service flip-backup.service
units_changed=0
for file in "$failed"/deploy/systemd/*.service "$failed"/deploy/systemd/*.timer \
            "$previous"/deploy/systemd/*.service "$previous"/deploy/systemd/*.timer; do
  test -f "$file" || continue
  name=${file##*/}
  installed=/etc/systemd/system/$name
  desired=$previous/deploy/systemd/$name
  if test -f "$desired"; then
    if ! cmp -s "$desired" "$installed"; then
      install -m 644 "$desired" "$installed"
      units_changed=1
    fi
  elif test -e "$installed"; then
    rm "$installed"
    units_changed=1
  fi
done
if test "$units_changed" -eq 1; then systemctl daemon-reload; fi
for timer in "${removed_enabled_timers[@]}"; do
  if test -f "$previous/deploy/systemd/$timer"; then systemctl enable "$timer"; fi
done
if ! cmp -s "$previous/deploy/Caddyfile" /etc/caddy/Caddyfile; then
  install -m 644 "$previous/deploy/Caddyfile" /etc/caddy/Caddyfile
  systemctl reload caddy.service
fi
ln -sfn "$previous" /opt/flip
systemctl start flip-web.service
for file in "$previous"/deploy/systemd/*.timer; do
  test -f "$file" || continue
  if systemctl is-enabled --quiet "${file##*/}"; then systemctl start "${file##*/}"; fi
done
curl -fsS https://HOST/health
```

**A host installed before this layout** has a real `/opt/flip` directory,
which a deploy refuses to touch. Move it into the layout once, as root:

```sh
install -d -m 755 /opt/flip-releases
mv /opt/flip /opt/flip-releases/initial && ln -s /opt/flip-releases/initial /opt/flip
```

Check `/health` after the move. The running process keeps its executable open,
and subsequent timer runs resolve the new symlink.

**Repair a failing backup before the first deploy.** The deploy deliberately
runs the installed backup before selecting the new release. A fix in the
incoming binary cannot repair that prerequisite. Build a trusted revision
that includes the fix and still supports the installed journal's schema;
`journal backup` requires its snapshot's schema to match the binary. A newer
binary can therefore refuse the backup even when it could upgrade the journal
on startup. Do not upgrade the journal to get past the backup gate.

Install that repair binary outside the release directories, then temporarily
override only `flip-backup.service`'s `ExecStart` with a drop-in under
`/run/systemd/system/flip-backup.service.d/`. Clear `ExecStart` before replacing
it and preserve the installed command's arguments, user, environment and
heartbeat. Run `systemctl daemon-reload`, then retry the deploy. After the new
release is healthy, remove that specific drop-in, reload systemd, and run
`systemctl start flip-backup.service` again to prove the serving binary backs
up the upgraded journal. Remove the repair binary after that succeeds.

**The `deploy` user.** The deploy key is root-equivalent: whoever can run
`systemd-run` as root can run any command as root. Keep the private key
only in the `production` environment's secrets, never on a laptop or in a
password manager entry used elsewhere. On a trusted machine:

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

The workflow trusts only `DEPLOY_HOST_KEY` and never learns a key on first
connection. A rebuilt host has new host keys: repeat this section and update
`DEPLOY_HOST_KEY`. To rotate the deploy key, generate a new one, replace
`authorized_keys`, and update `DEPLOY_SSH_KEY`.

### Rehearse before enabling automatic deploys

Run these checks in a quiet period: restarting the web service interrupts
requests. The failed-release check waits up to three minutes before rollback;
the restored process then rebuilds its market snapshot before advice and
`/health` recover. Keep an independent root SSH session available
for recovery. A host using `ufw limit ssh` can reject the workflow's connections
when concurrent operator connections spend the same per-address budget. Reuse
one operator connection with SSH's `ControlMaster` and `ControlPersist` rather
than repeatedly opening new connections while the workflow runs.

1. Run `gh workflow run deploy.yml --ref main`. Record the run ID, attempt and
   commit. The host unit is `flip-deploy-RUN-ATTEMPT`; read it with
   `journalctl -u flip-deploy-RUN-ATTEMPT --output=cat --no-pager`. Require a
   successful job, `deploy: finished`, `/opt/flip` pointing at that commit,
   and public `/health` answering 200. Let both timers fire and check their
   journals and `ExecStart` paths to confirm they use the serving binary.
2. Dispatch `main` again. Wait until the host journal says
   `taking the publishing journal backup`, then cancel that Actions run with
   `gh run cancel RUN`. The host must continue through `deploy: finished` and
   answer 200 even though Actions reports the cancellation. Do not cancel
   before the transient unit starts: that tests only runner cancellation.
3. Create a disposable branch from the successfully deployed `main`. In its
   `deploy/systemd/flip-web.service`, append an unknown flag to the
   `flip web` command, leaving the journal schema unchanged. Temporarily add
   that exact branch to the `production` environment's deployment branch
   policies; the normal `main`-only policy otherwise rejects the rehearsal.
   Dispatch Deploy on the branch. Require a failed job whose host journal
   reports the unchanged schema and a healthy rollback to `main`. Check the
   symlink, restored unit and Caddyfile, both active timers, and public health.
4. After the rollback is healthy, delete the disposable branch and its
   environment policy. Confirm the environment permits only `main`. Remove the
   failed release directory after checking it is neither the serving symlink's
   target nor its recorded `.previous-release`; retain those two releases.
   Record the run links and host outcomes in the release record.

To check the backup timer without waiting for the next hour, add a temporary
runtime drop-in to `flip-backup.timer` containing `[Timer]` and
`OnActiveSec=5s`. Reload systemd and restart that timer, then wait for the
triggered backup to finish. Remove only that drop-in, reload systemd and
restart the timer again to restore its hourly schedule.

## Planned maintenance

Deploying a new binary restarts `flip web`; startup and the first market
snapshot must complete before advice and `/health` recover. Run
the Deploy workflow by hand from the Actions tab on `main` (or
`gh workflow run deploy.yml --ref main`); it takes the backup, swaps the
release and checks `/health` as described in
[Pushed deploys](#pushed-deploys). A failed run names its step in the
printed log. A change to the Caddyfile or a unit goes out in that same deploy;
run `deploy/validate-caddy.sh` before merging it, since the deploy refuses a
Caddyfile the installed Caddy rejects.

## Recovery

When the host is lost, rebuild rather than repair:

1. Provision a fresh host and run [Host setup](#host-setup) steps 1–5 with
   the same settings, keys and recipients file. Skip the new-installation
   `deletion-ledger init` command in step 5. Keep `flip-backup.timer` disabled.
2. On the trusted machine, download and check the newest backup with
   `flip accounts restore-check`
   ([Restoring a journal backup](account-deletion.md#restoring-a-journal-backup)),
   using the backup itself as the receipts source. Keep the temporary identity
   file through step 6 rather than removing it immediately after restore-check.
   Decrypt the **newest** artifact's ledger on the trusted machine, with the
   same identity used by restore-check:

   ```sh
   umask 077
   set -o pipefail
   go tool age --decrypt --identity ~/flip-restore/identity.txt newest.age | \
     tar -xzO -f - deletion-ledger.json > ~/flip-restore/ledger.json
   bin/flip accounts deletion-ledger show --ledger ~/flip-restore/ledger.json
   ```

   Compare its receipt count with restore-check's `Receipts:` line. Copy the
   checked `journal.db` and this ledger to the host over a private channel.
   As root on the host, install both before starting either service or timer:

   ```sh
   install -o flip -g flip -m 600 journal.db /var/lib/flip/data/journal.db
   install -o flip -g flip -m 600 ledger.json /var/lib/flip/deletions/ledger.json
   runuser -u flip -- /opt/flip/bin/flip accounts deletion-ledger show --ledger /var/lib/flip/deletions/ledger.json
   rm journal.db ledger.json
   ```

   Confirm the host's receipt count matches the trusted machine's count.
3. Point DNS at the new host if its address changed. Install the Caddyfile
   and systemd units as in host setup step 7, then start the web, Caddy and
   collector services with the backup timer still disabled:

   ```sh
   cp deploy/Caddyfile /etc/caddy/Caddyfile
   cp deploy/systemd/* /etc/systemd/system/
   systemctl daemon-reload
   systemctl enable --now flip-web.service caddy.service flip-collect.timer
   curl -fsS https://HOST/health
   ```

4. Take one new backup with the restored ledger by running
   `systemctl start flip-backup.service`. Check its reported Deletion receipt
   count against step 2. Download that new encrypted artifact to the trusted
   machine as `after-recovery.age`.
5. On the trusted machine, check `after-recovery.age` with `flip accounts
   restore-check` into a new destination. Load the same `FLIP_WEB_ORIGIN` and
   `FLIP_STRIPE_*` settings used in step 2. Its own ledger is the receipts
   source, so omit `--receipts-from`:

   ```sh
   bin/flip accounts restore-check --backup after-recovery.age \
     --identity ~/flip-restore/identity.txt --destination ~/flip-restore/after-recovery.db
   ```

   Confirm that `Receipts:` matches the count in steps 2 and 4 and that
   `Checks passed:` appears. Then enable the hourly timer on the host:

   ```sh
   systemctl enable --now flip-backup.timer
   ```

   Remove the checked copy from the trusted machine:

   ```sh
   rm ~/flip-restore/after-recovery.db
   ```

6. If a retained backup predating a deletion exists, download it as
   `older.age` and rehearse restoring it with receipts from
   `after-recovery.age`. Use a new destination and the same settings as in
   step 5:

   ```sh
   bin/flip accounts restore-check --backup older.age --receipts-from after-recovery.age \
     --identity ~/flip-restore/identity.txt --destination ~/flip-restore/rehearsal.db
   sqlite3 ~/flip-restore/rehearsal.db \
     "SELECT count(*) FROM users WHERE user_id = 'DELETED_ACCOUNT_UUID';"  # must print 0
   rm ~/flip-restore/rehearsal.db
   ```

   Check that restore-check reports reapplying the deletion. If no qualifying
   older backup exists, skip this replay. Remove the temporary identity and
   decrypted ledger after the checks:

   ```sh
   rm ~/flip-restore/identity.txt ~/flip-restore/ledger.json
   ```

   The optional replay checks that later backups retain the receipts needed
   by older restores. Every Account signs in again and every Plugin reconnects,
   because restore-check retires every credential. The collector refills
   `market.db`, and Recommendations return once the first market tick
   publishes.
