# Manual Account administration

Run `flip accounts administer` as root on the [production host](deployment.md).
It requires an existing journal at the installed binary’s schema version.
For deletion or restore, see [Account deletion](account-deletion.md).
For Test Accounts, see section 6.

## 1. Find the Account and choose the action

Start `bash` and keep the same shell through section 4.
Choose the UUID, action and a reason of 1–500 characters.
Omit credentials and personal data from the reason.

```sh
set -e
export FLIP_ADMIN_DB=/var/lib/flip/data/journal.db
test -f "$FLIP_ADMIN_DB"
sqlite3 -readonly -header -column "$FLIP_ADMIN_DB" \
  'SELECT user_id, email, display_name, status, role,
          email_verified_at_ms IS NOT NULL AS verified, live_mode
   FROM users ORDER BY created_at_ms, user_id LIMIT 100;'

export FLIP_ADMIN_ACCOUNT='paste-account-uuid-from-the-list'
export FLIP_ADMIN_ACTION=disable
export FLIP_ADMIN_REASON='suspected credential compromise'
```

| `FLIP_ADMIN_ACTION` | Result |
| --- | --- |
| `disable` | Blocks sign-in. Refuses a self-deactivated Account or the last active administrator. Billing continues. |
| `enable` | Returns a disabled Account to `active` with a verified email, or `pending` with an unverified email and a password. Unverified Accounts without passwords stay closed. |
| `revoke` | Ends access. The same password can sign in again if the Account allows it. |
| `cleanup` | Deletes up to 256 eligible parent rows per table. Ignores `FLIP_ADMIN_ACCOUNT`. |

All three Account actions retire Browser and Plugin sessions, approved codes
and unused Account links. Passwords stay unchanged.

Preview the target and check the result before stopping the service.

```bash
admin=(/opt/flip/bin/flip accounts administer "$FLIP_ADMIN_ACTION"
       --journal "$FLIP_ADMIN_DB" --reason "$FLIP_ADMIN_REASON")
target=cleanup
if [[ "$FLIP_ADMIN_ACTION" != cleanup ]]; then
  target=$FLIP_ADMIN_ACCOUNT
  admin+=(--user "$target")
fi
"${admin[@]}"
```

If the preview fails, correct the inputs and repeat section 1.
For audit history only, skip to section 5.

## 2. Stop writers and take a backup

Run this block once per mutation. The collector only writes `market.db` and
can keep running.

```sh
systemctl stop flip-web
lsof -nP "$FLIP_ADMIN_DB" "$FLIP_ADMIN_DB-wal" "$FLIP_ADMIN_DB-shm" 2>/dev/null || true
```

`lsof` must print nothing (`|| true` absorbs its no-match status). A row whose
`ps -p PID -o unit=` is `flip-backup.service` clears within a minute; rerun
`lsof`. For any other row, `kill -TERM PID` and rerun. If a killed PID
returns, run section 4 and stop: another supervisor is reopening the journal.

Create a private backup including committed WAL data.

```bash
umask 077
mkdir -p "$HOME/.local/state/flip-admin"
export FLIP_ADMIN_BACKUP_DIR
FLIP_ADMIN_BACKUP_DIR=$(mktemp -d "$HOME/.local/state/flip-admin/$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
check_flip_journal_idle() {
  python3 - <<'PY'
import os, subprocess
from pathlib import Path

path = Path(os.environ['FLIP_ADMIN_DB']).resolve(strict=True)
state = subprocess.run(['systemctl', 'is-active', 'flip-web.service'],
                       capture_output=True, text=True).stdout.strip()
if state not in ('inactive', 'failed'):
    raise SystemExit(f'flip web is {state}; rerun section 2.')
holders = subprocess.run(['lsof', '-t', str(path), str(path)+'-wal', str(path)+'-shm'],
                         capture_output=True, text=True)
if holders.returncode not in (0, 1) or holders.stdout.strip():
    raise SystemExit('Journal still open or lsof failed; do not mutate it.')
PY
}
check_flip_journal_idle
python3 - <<'PY'
import os, sqlite3
from pathlib import Path

path = Path(os.environ['FLIP_ADMIN_DB']).resolve(strict=True)
backup = Path(os.environ['FLIP_ADMIN_BACKUP_DIR']) / 'journal.db'
with sqlite3.connect(path.as_uri() + '?mode=ro', uri=True) as source:
    with sqlite3.connect(backup) as target:
        source.backup(target)
        if target.execute('PRAGMA integrity_check').fetchall() != [('ok',)]:
            raise SystemExit('Backup integrity failed; do not mutate the journal.')
        if target.execute('PRAGMA foreign_key_check').fetchone() is not None:
            raise SystemExit('Backup foreign keys failed; do not mutate the journal.')
print('Backup:', backup)
PY
```

If stopping or backup fails, run section 4 to restore service availability and
resolve the reported error before attempting another mutation.

## 3. Apply one action

After a successful backup, save a fresh audit UUID before each write.

```bash
check_flip_journal_idle
test -f "$FLIP_ADMIN_BACKUP_DIR/journal.db"
event=$(cat /proc/sys/kernel/random/uuid)
printf '%s\n' "$event" > "$FLIP_ADMIN_BACKUP_DIR/event-id"
"${admin[@]}" --confirm "$target" --event-id "$event"
```

The change and its audit event commit together. Record the printed UUID.
The event records the host user and reason. `actor_user_id` is NULL.

Repeat section 3 for another cleanup batch before restarting. Cleanup removes
events older than 90 days, expired Account links (a signup's own link stays
for its seven-day resend window), expired anonymous Browser
sessions and expired Plugin requests, tokens, recovery results and sessions.
Each batch can remove only the oldest link in a replacement chain.
A request with a live code stays. Expired Plugin sessions lose all their
tokens. Live sessions keep refresh reuse evidence.

## 4. Restart and handle failures

If an earlier error exited Bash, run `bash` and the `FLIP_ADMIN_DB` export at
the start of section 1 before this section.
To recover the backup path, run `ls -dt "$HOME/.local/state/flip-admin/"*/`, then
run `export FLIP_ADMIN_BACKUP_DIR='DIRECTORY'`, replacing `DIRECTORY` with this
attempt's full directory path from that output.

If the terminal closed before printing `Committed`, check the last event
before retrying or restarting. Without an `event-id` file, no write started.
Stop if the lookup fails.

```sh
python3 - <<'PY'
import json, os, sqlite3, subprocess
from pathlib import Path

event_file = Path(os.environ['FLIP_ADMIN_BACKUP_DIR']) / 'event-id'
if not event_file.is_file():
    print('No operation ID was recorded; no SQL transaction started.')
    raise SystemExit(0)
path = Path(os.environ['FLIP_ADMIN_DB']).resolve(strict=True)
holders = subprocess.run(['lsof', '-t', str(path), str(path)+'-wal', str(path)+'-shm'],
                         capture_output=True, text=True)
if holders.returncode not in (0, 1) or holders.stdout.strip():
    raise SystemExit('Journal still open; resolve remaining writers using section 2.')
with sqlite3.connect(path.as_uri() + '?mode=ro', uri=True) as db:
    row = db.execute('SELECT event_id, subject_user_id, event_type, occurred_at_ms '
                     'FROM security_events WHERE event_id=?',
                     (event_file.read_text().strip(),)).fetchone()
    print('COMMITTED ' + json.dumps(row) if row else 'NOT COMMITTED')
PY
```

Run these commands after success or a rolled-back action:

```sh
systemctl start flip-web
curl --fail --silent --show-error --retry 10 --retry-delay 1 \
  --max-time 5 -o /dev/null https://qfaplugin.online/login
```

If `curl` fails, inspect the unit; keep secret values out of shared notes:

```sh
systemctl status flip-web --no-pager || true
journalctl -u flip-web -n 50 --no-pager
```

To reverse a disable, repeat from section 1 with `enable`. After `revoke`,
sign in again or reconnect the Plugin. Restoring the backup would revive
retired credentials and discard later writes.

Once you accept the result, remove the temporary backup and event marker.

```sh
rm "${FLIP_ADMIN_BACKUP_DIR:?Select the backup directory for this attempt}/journal.db"
rm -f "${FLIP_ADMIN_BACKUP_DIR:?Select the backup directory for this attempt}/event-id"
rmdir "${FLIP_ADMIN_BACKUP_DIR:?Select the backup directory for this attempt}"
```

## 5. Read the audit history without downtime

Run this command to list the newest 50 events from the past seven days. It
shows safe event fields and structured metadata, not session payloads or tokens.
The database connection is read-only. Use the event ID printed by section 3 to
find the corresponding `operator.disable`, `operator.enable`, `operator.revoke`
or `operator.cleanup` row.

```sh
sqlite3 -readonly -header -column "$FLIP_ADMIN_DB" \
  "SELECT datetime(occurred_at_ms/1000, 'unixepoch') AS utc,
          event_id, actor_user_id, subject_user_id, event_type, outcome, metadata_json
   FROM security_events
   WHERE occurred_at_ms >= (strftime('%s','now')-7*86400)*1000
   ORDER BY occurred_at_ms DESC, event_id DESC LIMIT 50;"
```

## 6. Test Accounts

Load and QA runs against production sign in as Test Accounts, never as a
person's Account. A Test Account is verified, has `live_mode = 0`, and holds one
granted Character slot (ADR 0020) with no Stripe customer, so its Character
gets Paid access and the billing sweep never selects it. Creating and rotating
them writes what registration writes, so flip web keeps running.

Run this from your workstation, replacing `HOST` with the droplet's SSH address.
The credentials reach only your disk:

```sh
(umask 077; ssh root@HOST 'cd /var/lib/flip && runuser -u flip -- /opt/flip/bin/flip accounts create-test --count 25' > creds.json)
```

Every run gives each active Test Account a new password and signs it out
everywhere, which retires a leaked `creds.json`, then creates Test Accounts
until `--count` are active, and prints all of them, oldest first. `--count` is a
minimum; a load run takes the first N it needs. The command finds Test Accounts
by `live_mode`, never by address, so it cannot reach a person's Account, and it
leaves disabled Test Accounts alone without counting them. New addresses are
random, `flip-test-<6 characters>@example.com`, so nobody can claim one in
advance; `example.com` is reserved, so a password reset sent to one reaches
nobody. The whole run is one transaction: on any error nothing changes and
nothing is printed, and earlier credentials keep working.
Each creation and rotation records an `operator.test_account_created` or
`operator.test_account_rotated` event, readable through section 5.

`flip accounts list` marks Test Accounts `test`. Remove one with
`flip accounts delete` per [`account-deletion.md`](account-deletion.md), which
stops flip web.
