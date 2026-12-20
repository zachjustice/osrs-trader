# Deployment recovery

Read the [deploy unit log](deployment.md#pushed-deploys). Run host commands as
root in Bash with `set -e`; keep deployments idle during repairs.

## Failed deploys

A failed job may already have restored service:

| Failure | Result and action |
| --- | --- |
| Validation or backup | Symlink and web service unchanged; fix the prerequisite and retry. |
| Install, restart or health; schema unchanged | Attempts one rollback, including config. Job still fails; deploy a fix. |
| Rollback files/reload or health fails | Repair the reported file/service failures before relying on `/health`. |
| Schema changed or unreadable | Leaves the new release selected; deploy a fix or restore the journal below. |
| No predecessor, or services cannot stop | Cannot roll back; fix the reported failure. |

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

The deploy backs up with the installed binary. Build a trusted repair at the
installed journal's schema: `journal backup` requires an exact schema match.

Install the repair outside the release directories. Temporarily override only `flip-backup.service`'s `ExecStart` with a drop-in under
`/run/systemd/system/flip-backup.service.d/`. Clear `ExecStart` before replacing
it and preserve the installed command's arguments, user, environment and
heartbeat. Run `systemctl daemon-reload`, then retry the deploy. After the new
release is healthy, remove that specific drop-in, reload systemd, and run
`systemctl start flip-backup.service` again to prove the serving binary backs
up the upgraded journal. Remove the repair binary after that succeeds.

### Restore after a schema upgrade

Prefer a fixed release. Restoring an older journal discards subsequent writes
and must retire credentials even when no Account was deleted.

Use restore tools matching the previous schema. If they cannot read the
backup or current ledger or lack password retirement, substitute a backported
binary in step 3 or deploy a forward fix. Preserve the current ledger.

1. As root in Bash, stop every service and timer before preparing the copy:

   ```bash
   (
   set -e
   systemctl stop flip-collect.timer flip-backup.timer
   systemctl stop flip-web.service flip-collect.service flip-backup.service
   )
   ```

   Continue only when both stops succeed, with no deploy or other writer running.
2. Set `RESTORED_JOURNAL` to the pre-upgrade copy named in the failure log,
   `/var/lib/flip/data/journal.db.vOLD-pre-vNEW-TIMESTAMP`. If unavailable,
   complete steps 1–3 of [backup restore](account-deletion.md#restoring-a-journal-backup)
   using the previous release's tools and the newest backup's receipts, then
   transfer the checked journal to the host. Replace `PREVIOUS` and `OLD_SCHEMA`
   below with the recorded predecessor and pre-deploy schema from the log.
3. Prepare an isolated copy and reapply the current ledger. This closes all
   Accounts. A newer journal cannot supply [identity evidence](account-deletion.md#restoring-a-journal-backup)
   to the older binary. Prefer a forward fix when access must be recovered.

   ```bash
   (
   set -e
   cd /var/lib/flip
   install -d -o flip -g flip -m 700 /var/lib/flip/restore
   test ! -e /var/lib/flip/restore/journal.db
   install -o flip -g flip -m 600 "$RESTORED_JOURNAL" /var/lib/flip/restore/journal.db
   set -a; . /etc/flip/web.env; set +a
   runuser -u flip -- /opt/flip-releases/PREVIOUS/bin/flip accounts deletion-ledger apply \
     --ledger /var/lib/flip/deletions/ledger.json --journal /var/lib/flip/restore/journal.db
   test "$(sqlite3 -readonly /var/lib/flip/restore/journal.db 'PRAGMA user_version;')" = OLD_SCHEMA
   test ! -s /var/lib/flip/restore/journal.db-wal
   cd /var/lib/flip/data
   for f in journal.db journal.db-wal journal.db-shm; do
     if [ -e "$f" ]; then mv "$f" "$f.failed-deploy"; fi
   done
   mv /var/lib/flip/restore/journal.db journal.db
   )
   ```

   Require successful cleanup and the expected schema before proceeding. If any
   command fails, keep services stopped and resolve it before promotion/restart.
4. Run [manual release rollback](#manual-release-rollback). Secure the failed
   journal and sidecars until recovery or an explicit decision to discard them.
   Remove the pre-upgrade and staged copies once healthy. These may still
   contain deleted Accounts.

### Manual release rollback

Run as root in Bash, only when the journal matches the previous binary's
schema (restore it first if needed). Replace `PREVIOUS` with the predecessor
from the deploy log or `.previous-release`. In `removed_enabled_timers`, list
each timer whose "TIMER was STATE and enabled before removal" line appears
in the failed deploy's log; these need re-enabling.

```bash
(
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
curl -fsS --retry 35 --retry-all-errors --retry-delay 5 --retry-max-time 180 --max-time 10 https://HOST/health
)
```

## Replace a lost host

Use the same release for the restore tool and replacement host. Without
the current journal, restored Accounts stay closed.

1. Run [Host setup](deployment.md#host-setup) steps 1–5 on a fresh host with the
   same settings, keys and recipients file. Skip the new-installation
   `deletion-ledger init` command in step 5. Keep `flip-backup.timer` disabled.
2. On the trusted machine, download and check the newest backup with
   `flip accounts restore-check`
   (steps 1–3 of [Restoring a journal backup](account-deletion.md#restoring-a-journal-backup)),
   using the backup itself as the receipts source. Skip the linked cleanup
   command: retain `identity.txt` and `web.env` through step 5.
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
   and systemd units as in host setup step 7, then start the web, scorer,
   Caddy and collector services with the backup timer still disabled:

   ```sh
   cp deploy/Caddyfile /etc/caddy/Caddyfile
   cp deploy/systemd/* /etc/systemd/system/
   systemctl daemon-reload
   systemctl enable --now flip-web.service flip-scorer.service caddy.service flip-collect.timer
   curl -fsS --retry 35 --retry-all-errors --retry-delay 5 --retry-max-time 180 --max-time 10 https://HOST/health
   ```

   Require readiness before continuing; inspect the service logs on timeout.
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
