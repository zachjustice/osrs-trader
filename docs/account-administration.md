# Manual Account administration

Use this runbook for occasional administration on the production host
([`deployment.md`](deployment.md)). It uses direct SQL through Python's
standard SQLite library; no administrator HTTP API is needed. Commands target
journal schema **36** and refuse other versions. Account deletion and
restoring a journal backup have their own runbook,
[`account-deletion.md`](account-deletion.md). Test Accounts for load and QA
runs are in section 6.

## 1. Find the Account and choose the action

Sign in to the host as root and run `bash`, then run the following blocks in
that same shell. `set -e` stops that shell, not the SSH session, if a command
fails. Replace the three example values below with the Account UUID, action
and reason you intend.
Keep passwords, email addresses and credential values out of the reason.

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

| Situation | `FLIP_ADMIN_ACTION` | Result |
| --- | --- | --- |
| Block an abusive or compromised Account | `disable` | Set `disabled` and retire all existing credentials. Paid subscriptions continue; disabling does not cancel billing. |
| Reverse an operator disable | `enable` | Restore `active` for verified email, otherwise `pending`. Old credentials stay retired; the person must sign in again. |
| End existing access without blocking future sign-in | `revoke` | Retire all credentials without changing Account status or password. A known password can still sign in. |
| Remove old audit and expired authentication rows | `cleanup` | Delete up to 256 eligible parent rows per table; expired Plugin sessions cascade to their credentials. No Account selection is used. |

Run this read-only preview before stopping the service. It prints the exact
target and refuses an unknown UUID, unsupported action, or empty/overlong reason.
For `cleanup`, it prints the database path and maintenance scope instead.

```sh
python3 - <<'PY'
import json, os, sqlite3, uuid
from pathlib import Path

action = os.environ['FLIP_ADMIN_ACTION']
if action not in ('disable', 'enable', 'revoke', 'cleanup'):
    raise SystemExit('Action must be disable, enable, revoke or cleanup.')
reason = os.environ['FLIP_ADMIN_REASON'].strip()
if not 1 <= len(reason) <= 500:
    raise SystemExit('Reason must contain 1–500 characters.')
path = Path(os.environ['FLIP_ADMIN_DB']).resolve(strict=True)
with sqlite3.connect(path.as_uri() + '?mode=ro', uri=True) as db:
    if db.execute('PRAGMA user_version').fetchone()[0] != 36:
        raise SystemExit('Expected schema 36; revise this runbook for the installed schema.')
    if action == 'cleanup':
        print(path, 'cleanup: events older than 90 days and expired auth rows')
    else:
        account = str(uuid.UUID(os.environ['FLIP_ADMIN_ACCOUNT']))
        row = db.execute('SELECT user_id, email, status, role FROM users WHERE user_id=?',
                         (account,)).fetchone()
        if row is None:
            raise SystemExit('Account not found; nothing changed.')
        print(json.dumps(dict(zip(('user_id', 'email', 'status', 'role'), row))))
    print('Requested action:', action, '| Reason:', reason)
PY
```

If any command fails, stop here. Correct the exported value and rerun the
preview. For audit inspection only, skip to section 5; no downtime is needed.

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

Run this block to create a private, consistent backup including committed WAL
data. It refuses any remaining database opener, checks integrity and foreign
keys, and prints the backup path. Keep this shell open so the backup path is
available in section 4.

```sh
umask 077
mkdir -p "$HOME/.local/state/flip-admin"
export FLIP_ADMIN_BACKUP_DIR
FLIP_ADMIN_BACKUP_DIR=$(mktemp -d "$HOME/.local/state/flip-admin/$(date -u +%Y%m%dT%H%M%SZ).XXXXXX")
python3 - <<'PY'
import os, sqlite3, subprocess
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

Run this block after the successful backup. All mutation values use bound SQL
parameters. A failure rolls back the transaction, including the audit event.
`disable` refuses self-deactivated Accounts and the last active administrator;
`enable` only accepts operator-disabled Accounts. Both `disable` and `enable`
revoke credentials, so even an older manual disable cannot leave reusable ones.
Plugin access and refresh tokens are ended by their session tombstone; consumed
refresh digests remain as reuse evidence.

```sh
python3 - <<'PY'
import getpass, json, os, sqlite3, subprocess, time, uuid
from pathlib import Path

path = Path(os.environ['FLIP_ADMIN_DB']).resolve(strict=True)
action, reason = os.environ['FLIP_ADMIN_ACTION'], os.environ['FLIP_ADMIN_REASON'].strip()
if action not in ('disable', 'enable', 'revoke', 'cleanup') or not 1 <= len(reason) <= 500:
    raise SystemExit('Invalid action/reason; rerun section 1.')
state = subprocess.run(['systemctl', 'is-active', 'flip-web.service'],
                       capture_output=True, text=True).stdout.strip()
if state not in ('inactive', 'failed'):
    raise SystemExit(f'flip web is {state}; rerun section 2.')
holders = subprocess.run(['lsof', '-t', str(path), str(path)+'-wal', str(path)+'-shm'],
                         capture_output=True, text=True)
if holders.returncode not in (0, 1) or holders.stdout.strip():
    raise SystemExit('Journal still open or lsof failed; nothing changed.')
backup = Path(os.environ['FLIP_ADMIN_BACKUP_DIR']) / 'journal.db'
if not backup.is_file():
    raise SystemExit('Missing backup; rerun section 2.')
now = time.time_ns() // 1_000_000
account = None if action == 'cleanup' else str(uuid.UUID(os.environ['FLIP_ADMIN_ACCOUNT']))
event = str(uuid.uuid4())
(backup.parent / 'event-id').write_text(event + '\n')
with sqlite3.connect(path.as_uri() + '?mode=rw', uri=True, isolation_level=None) as db:
    db.execute('PRAGMA foreign_keys=ON')
    db.execute('BEGIN IMMEDIATE')
    if db.execute('PRAGMA user_version').fetchone()[0] != 36:
        raise SystemExit('Expected schema 36; nothing changed.')
    if action == 'cleanup':
        predicates = {
            'security_events': ('occurred_at_ms < ?', now - 90*86400000),
            'account_actions': ('expires_at_ms <= ?', now),
            'browser_sessions': ('user_id IS NULL AND expires_at_ms <= ?', now),
            'plugin_authorizations': ('request_expires_at_ms <= ? AND '
                                     '(code_expires_at_ms IS NULL OR code_expires_at_ms <= ?)', now),
            'plugin_refresh_recoveries': ('expires_at_ms <= ?', now),
            'plugin_access_tokens': ('expires_at_ms <= ?', now),
            'plugin_sessions': ('expires_at_ms <= ?', now),
        }
        removed = {}
        for table, (predicate, cutoff) in predicates.items():
            parameters = (cutoff,) * predicate.count('?')
            removed[table] = db.execute(
                f'DELETE FROM {table} WHERE rowid IN '
                f'(SELECT rowid FROM {table} WHERE {predicate} LIMIT 256)', parameters).rowcount
        print('Deleted parent rows:', json.dumps(removed))
    else:
        row = db.execute('SELECT status, role, email_verified_at_ms FROM users WHERE user_id=?',
                         (account,)).fetchone()
        if row is None:
            raise SystemExit('Account not found; nothing changed.')
        status, role, verified = row
        if action == 'disable':
            if status not in ('active', 'pending', 'disabled'):
                raise SystemExit('Refusing to replace self-deactivation with operator disable.')
            admins = db.execute("SELECT count(*) FROM users WHERE role='admin' AND status='active'").fetchone()[0]
            if status == 'active' and role == 'admin' and admins <= 1:
                raise SystemExit('Refusing to disable the last active administrator.')
            status = 'disabled'
        elif action == 'enable':
            if status != 'disabled':
                raise SystemExit('Only an operator-disabled Account can be enabled.')
            status = 'active' if verified is not None else 'pending'
        db.execute('UPDATE users SET status=?, updated_at_ms=? WHERE user_id=?', (status, now, account))
        db.execute('UPDATE browser_sessions SET revoked_at_ms=? WHERE user_id=? AND revoked_at_ms IS NULL', (now, account))
        db.execute('UPDATE plugin_sessions SET revoked_at_ms=coalesce(revoked_at_ms, ?) WHERE user_id=?', (now, account))
        db.execute('DELETE FROM plugin_refresh_recoveries WHERE user_id=?', (account,))
        db.execute("UPDATE plugin_authorizations SET status='revoked' WHERE user_id=? AND status='approved'", (account,))
        db.execute('UPDATE account_actions SET expires_at_ms=max(created_at_ms, min(expires_at_ms, ?)) '
                   'WHERE user_id=? AND consumed_at_ms IS NULL AND expires_at_ms>?', (now, account, now))
        for table in ('browser_sessions', 'plugin_sessions'):
            if db.execute(f'SELECT count(*) FROM {table} WHERE user_id=? AND revoked_at_ms IS NULL', (account,)).fetchone()[0]:
                raise SystemExit('Credential verification failed; transaction rolled back.')
        print('Account:', account, '| Resulting status:', status)
    if db.execute('PRAGMA foreign_key_check').fetchone() is not None:
        raise SystemExit('Foreign-key verification failed; transaction rolled back.')
    db.execute('INSERT INTO security_events '
               '(event_id, occurred_at_ms, actor_user_id, subject_user_id, event_type, outcome, request_id, metadata_json) '
               'VALUES (?, ?, NULL, ?, ?, ?, NULL, ?)',
               (event, now, account, 'operator.'+action, 'success',
                json.dumps({'operator': getpass.getuser(), 'reason': reason})))
print('Committed audit event:', event)
PY
```

`actor_user_id` is NULL because this action has no authenticated Browser
Account; the allowlisted metadata's `operator` is the host user, `root`.
Record the printed event ID in the support or incident notes. To inspect it,
run section 5.

For `cleanup`, rerun section 3 before restarting if another batch is wanted;
reuse the same backup. This only removes
events older than 90 days when invoked; it does not provide automatic retention.
Unexpired Plugin session families keep their refresh-reuse evidence, and no raw
Offer Observations or Portfolio rows are deleted.

## 4. Restart and handle failures

If an earlier error exited Bash, run `bash` and the `FLIP_ADMIN_DB` export at
the start of section 1 before this section.
To recover the backup path, run `ls -dt "$HOME/.local/state/flip-admin/"*/`, then
run `export FLIP_ADMIN_BACKUP_DIR='DIRECTORY'`, replacing `DIRECTORY` with this
attempt's full directory path from that output.

If the terminal died before printing `Committed`, run this exact lookup before
restarting, retrying or running any other maintenance. The file records the last operation attempted from this
backup directory. `COMMITTED` means the change succeeded; `NOT COMMITTED` means
the transaction did not commit. An absent `event-id` means this backup's mutation
never reached the SQL transaction. If the command itself fails, stop here.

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
  --max-time 5 -o /dev/null https://flip.zachjustice.dev/login
```

If `curl` fails, inspect the unit; keep secret values out of shared notes:

```sh
systemctl status flip-web --no-pager || true
journalctl -u flip-web -n 50 --no-pager
```

A reported SQL failure leaves the Account unchanged; correct the exported
values and repeat from section 1. Reverse a successful disable by choosing
`enable` and repeating the
procedure. To recover access after `revoke`, sign in again through `/login` or
reconnect the Plugin. Do not restore the pre-action backup to reverse a change:
it would revive old credentials and discard later writes.

After the result is accepted, run the following to remove this temporary
maintenance backup and operation marker. This is separate from the deployment's
backup policy. Recover a lost directory value using the commands at the start
of this section. The removal commands refuse an unset or empty directory value.

```sh
rm "${FLIP_ADMIN_BACKUP_DIR:?Select this attempt's backup directory first}/journal.db"
rm -f "${FLIP_ADMIN_BACKUP_DIR:?Select this attempt's backup directory first}/event-id"
rmdir "${FLIP_ADMIN_BACKUP_DIR:?Select this attempt's backup directory first}"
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
