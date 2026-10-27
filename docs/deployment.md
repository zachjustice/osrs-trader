# Production deployment: one host, Caddy in front

The supported production topology is one Linux host running Caddy and one
`flip web` as systemd services, with the market collector and the publishing
journal backup on systemd timers. Every file it needs is under
[`deploy/`](../deploy/):

| File | Installed as |
| --- | --- |
| `Caddyfile` | `/etc/caddy/Caddyfile` |
| `env/caddy.env.example` | `/etc/caddy/caddy.env` |
| `env/web.env.example` | `/etc/flip/web.env` |
| `env/backup.env.example` | `/etc/flip/backup.env` |
| `systemd/*.service`, `systemd/*.timer` | `/etc/systemd/system/` |
| `validate-caddy.sh` | not installed; pins and checks the Caddy release |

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
   install -d -m 755 /etc/flip /etc/caddy /opt/flip
   ```

   The operator runbooks also need `python3`, `sqlite3` and `lsof`; install
   any the image lacks.

2. **Caddy**, at the release `deploy/validate-caddy.sh` pins, verified
   against the checksum pinned there, installed as `/usr/local/bin/caddy`.

3. **flip**, built from the release commit on a trusted machine: copy
   `bin/flip` to `/opt/flip/bin/flip` and `web/dist` to `/opt/flip/web/dist`.
   `flip web` finds the page shells beside its binary.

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

## Planned maintenance

Deploying a new binary restarts `flip web`, a few seconds of downtime:
replace `/opt/flip`, then `systemctl restart flip-web`. Run
`systemctl start flip-backup.service` first, so the newest backup predates
any schema upgrade the new binary makes. Change the Caddyfile only after
`deploy/validate-caddy.sh` passes, then `systemctl reload caddy`.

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
