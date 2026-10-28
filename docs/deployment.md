# Production deployment

Run one Linux amd64 host with Caddy and one `flip web` per journal, using the
units in [`deploy/systemd/`](../deploy/systemd/). Caddy serves ports 80/443 and
proxies HTTPS to `127.0.0.1:8443`. Set `FLIP_WEB_TRUSTED_PROXIES=127.0.0.1`
and keep other applications off this host: local processes can forge forwarded
client addresses. Restarts and host failures interrupt service.

Keep encrypted backups off-host ([journal backup](journal-backup.md)). Recovery
uses the latest successful backup; `market.db` is rebuilt by the collector.

## Host setup

Run host commands as root in Bash, from a checkout of the release commit.
Replace `HOST` with the public hostname and `COMMIT` with the release commit.
Point DNS at the host and allow inbound TCP 80/443 and operator SSH access.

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

   Renew certificates before expiry. Verify a replacement upstream certificate
   as above and restart `flip-web.service` to load it. When replacing the CA,
   reissue the upstream certificate and update Caddy's trusted CA file too,
   then reload Caddy.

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
   during [recovery](#recovery), restore the key and ledger instead:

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
   systemctl enable --now flip-web.service caddy.service flip-collect.timer flip-backup.timer
   systemctl start flip-backup.service    # the first backup, and the first ping
   curl -fsS https://HOST/health
   ```

   Allow up to three minutes for startup and the first market snapshot, then
   require public `/health` to answer 200. Monitor that URL for availability.
   Complete password recovery with an operator-controlled Account: receive
   the email, follow its link and sign in. `/health` does not check mail.

8. Configure the deploy key and [production environment](#configure-ssh-and-the-production-environment).

## Pushed deploys

Run the [Deploy workflow](../.github/workflows/deploy.yml) from `main`:

```sh
gh workflow run deploy.yml --ref main
```

It requires a self-hosted macOS ARM64 runner with the repository's runner
labels. It builds Linux amd64 `flip` and the website, then runs
[`deploy-release.sh`](../deploy/deploy-release.sh) on the host as root.
The host unit is `flip-deploy-RUN-ATTEMPT`, using the Actions run ID and attempt:

```sh
journalctl -u flip-deploy-RUN-ATTEMPT --output=cat --no-pager
```

Cancellation or a lost runner connection does not stop a unit that has
started. Check its journal and public `/health` before retrying.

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

`/opt/flip` links to `/opt/flip-releases/COMMIT/`, containing `bin/flip`,
`web/dist` and `deploy/`. A deploy validates the pinned Caddy version,
Caddyfile and units, takes a publishing backup, swaps the release, installs
changed units/Caddyfile, and restarts `flip-web`. Environment files are never
changed. It waits up to three minutes for `/health` through local Caddy;
[failed deploys](#failed-deploys) may roll back. Successful deploys retain only
the serving release and its predecessor, recorded in `.previous-release`.

### Configure SSH and the production environment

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

## Planned maintenance

- Add new required settings to `/etc/flip/web.env` or `/etc/caddy/caddy.env`
  before deploying the release that needs them.
- Install the Caddy version pinned in `deploy/validate-caddy.sh` before
  deploying a release that changes the pin. Run `deploy/validate-caddy.sh`
  before merging Caddyfile changes.
- After a deploy changes `caddy.service`, restart Caddy manually: systemd's
  daemon reload does not apply service changes to a running process.
- A deploy restarts `flip-web`; advice and `/health` recover after startup
  and the first market snapshot.

## Failed deploys

Read the deploy unit's journal before changing the host. A failed job may
already have restored service:

| Failure | Result and action |
| --- | --- |
| Validation or backup | Release symlink and web service unchanged; fix the reported prerequisite and retry. |
| Install, restart or health check; schema unchanged | Attempts one rollback to the previous release, including its units and Caddyfile. The job still fails; deploy a fix. |
| Rollback files/reload or health check fails | Inspect the reported file and service outcomes; repair the host before relying on `/health` alone. |
| Schema changed or unreadable | Leaves the new release selected; deploy a fix or restore the journal below. |
| No previous release, or services cannot be stopped | Cannot roll back; inspect the host and fix the reported failure. |

A stale `/run/flip-deploy.lock` requires checking the last deploy journal and
`/opt/flip` target before removing it; never remove a live deploy's lock.

If a retry reports an ambiguous predecessor, find the known previous release
in the deploy journal, then record it as root before retrying:

```sh
printf '%s\n' PREVIOUS > /opt/flip/.previous-release
```

`PREVIOUS` must name a distinct directory under `/opt/flip-releases`, not a
path or symlink. Do not infer it from commit ordering or modification time.

### Repair a failing backup

The deploy uses the installed backup binary, so a fix in the incoming release
cannot repair it. Build a trusted repair at the installed journal's schema:
`journal backup` requires an exact schema match. Do not upgrade the journal to bypass the backup gate.

Install that repair binary outside the release directories, then temporarily
override only `flip-backup.service`'s `ExecStart` with a drop-in under
`/run/systemd/system/flip-backup.service.d/`. Clear `ExecStart` before replacing
it and preserve the installed command's arguments, user, environment and
heartbeat. Run `systemctl daemon-reload`, then retry the deploy. After the new
release is healthy, remove that specific drop-in, reload systemd, and run
`systemctl start flip-backup.service` again to prove the serving binary backs
up the upgraded journal. Remove the repair binary after that succeeds.

### Restore after a schema upgrade

The previous binary may refuse an upgraded journal. Restoring an older
journal discards subsequent writes. First stop services and timers as root:

```sh
systemctl stop flip-collect.timer flip-backup.timer
systemctl stop flip-web.service flip-collect.service flip-backup.service
```

Use the pre-upgrade copy named in the failure message,
`/var/lib/flip/data/journal.db.vOLD-pre-vNEW-TIMESTAMP`. If the deletion ledger
gained a receipt since the deploy started, use the deploy's publishing backup
instead: complete steps 1–3 of
[Restoring a journal backup](account-deletion.md#restoring-a-journal-backup)
at the previous release's commit, with the newest backup supplying receipts.
Copy the checked journal to the host as `/root/journal.db.restored`. Keep
services stopped; replace `RESTORED_JOURNAL` below with that path or the
pre-upgrade copy's absolute path:

```sh
cd /var/lib/flip/data
# Keep the upgraded journal's WAL out of the restored copy.
for f in journal.db journal.db-wal journal.db-shm; do
  [ -e "$f" ] && mv "$f" "$f.failed-deploy"
done
install -o flip -g flip -m 600 RESTORED_JOURNAL journal.db
```

Run the manual release rollback below before restarting any service. After
health recovers, remove the `.failed-deploy` files, pre-upgrade copy and any
staged restored journal: these plaintext copies may contain deleted Accounts.

### Manual release rollback

Run as root in Bash, only when the journal matches the previous binary's
schema (restore it first if needed). Set `PREVIOUS` to the recorded predecessor
from the deploy log or `.previous-release`. In `removed_enabled_timers`, list
each timer whose "TIMER was STATE and enabled before removal" line appears
in the failed deploy's log; these need re-enabling.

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

## Recovery

To replace a lost host:

1. Provision a fresh host and run [Host setup](#host-setup) steps 1–5 with
   the same settings, keys and recipients file. Skip the new-installation
   `deletion-ledger init` command in step 5. Keep `flip-backup.timer` disabled.
2. On the trusted machine, download and check the newest backup with
   `flip accounts restore-check`
   (steps 1–3 of [Restoring a journal backup](account-deletion.md#restoring-a-journal-backup)),
   using the backup itself as the receipts source. Use the same release commit
   for restore-check and the host. Keep the temporary `identity.txt` and
   `web.env` files through step 5.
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
5. On the trusted machine, check the new backup with the same settings.
   Its own ledger supplies receipts:

   ```sh
   (set -a; . ~/flip-restore/web.env; set +a
    bin/flip accounts restore-check --backup after-recovery.age \
      --identity ~/flip-restore/identity.txt --destination ~/flip-restore/after-recovery.db)
   ```

   Confirm that `Receipts:` matches the count in steps 2 and 4 and that
   `Checks passed:` appears. Then enable the hourly timer on the host:

   ```sh
   systemctl enable --now flip-backup.timer
   ```

   Remove the checked journals, temporary identity and settings, and decrypted
   ledger from the trusted machine:

   ```sh
   rm ~/flip-restore/journal.db ~/flip-restore/after-recovery.db \
     ~/flip-restore/identity.txt ~/flip-restore/web.env ~/flip-restore/ledger.json
   ```

Every Account signs in again and every Plugin reconnects: restore-check
retires credentials. The collector rebuilds `market.db`.
