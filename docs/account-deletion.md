# Account deletion and restore

Use this runbook to fulfil an emailed Account deletion request on the
production host ([`deployment.md`](deployment.md)), and to restore a journal
backup so a deleted Account does not come back. Both use the local
`flip accounts` commands; there is no HTTP route for either. Run them as root
on the host from `/var/lib/flip`, flip web's working directory, and run each
`flip` command through `runuser -u flip` so the files it writes stay readable
to the services.

Three things are written, and each has its own rule:

- **The journal.** `flip accounts delete` erases the Account and everything it
  owns in one transaction. Security events stay as anonymous history; the
  Account's references and their metadata are removed. A failure before
  commit leaves the journal unchanged.
- **The Deletion receipt ledger.** A private file outside the journal
  directory, holding only Account ids and the time each deletion was
  recorded. The receipt is written before erasure, so every committed
  deletion has one, and recording again keeps the first receipt. Every
  `flip journal backup` carries an encrypted copy of it, which is how the
  receipt leaves the host.
- **Stripe.** Erasure keeps a Cancellation obligation for a paying Account.
  Stripe is called after the commit; a failure leaves the obligation for
  flip web's billing sweep, which retries with backoff across restarts.
  A late Checkout payment or signed event finds no Account and is canceled.

## 1. Verify the request

1. Take the requester's address from the email, then find the Account:
   `cd /var/lib/flip && runuser -u flip -- /opt/flip/bin/flip accounts list`. Note the exact Account id.
2. Reply only to the **registered** address shown by `accounts list`, never to
   a different reply-to. Ask the requester to confirm from that address that
   they want this Account and all its Characters, trading records, Linked
   devices and billing deleted. Do not ask for a password, reset link, Plugin
   token, or any other credential, and do not accept one if offered.
3. Run the read-only preview and check it is the Account the requester means:

   ```sh
   export FLIP_DELETE_ACCOUNT='paste-account-uuid'
   runuser -u flip -- /opt/flip/bin/flip accounts delete --user "$FLIP_DELETE_ACCOUNT"
   ```

   It names the email, display name, Characters and record counts and changes
   nothing. If it shows **Paid access**, tell the requester that deletion ends
   the remaining paid period immediately and cancels the Subscription with no
   refund or proration, and wait for their confirmation. If it says deletion
   will be refused as the last active administrator, stop: promote another
   administrator first.

## 2. Stop every journal writer

In [`account-administration.md`](account-administration.md), run the `export`
block at the start of section 1 with `FLIP_ADMIN_ACCOUNT` set to the same id
(its action and reason are not used here), then all of section 2: it stops
flip web with `systemctl stop`, confirms with `lsof` that nothing holds the
journal, and takes a maintenance backup. Do not run its section 3. The
collector writes only `market.db` and can keep running.

## 3. Delete

The ledger is the file host setup created
([`deployment.md`](deployment.md#host-setup) step 5) and the hourly backup
reads:

```sh
export FLIP_DELETION_LEDGER=/var/lib/flip/deletions/ledger.json
```

Load flip web's settings so the command can reach Stripe (`runuser` passes
them through):

```sh
(set -a; . /etc/flip/web.env; set +a
 runuser -u flip -- /opt/flip/bin/flip accounts delete --user "$FLIP_DELETE_ACCOUNT" --confirm "$FLIP_DELETE_ACCOUNT" \
   --ledger "$FLIP_DELETION_LEDGER")
```

`--confirm` must repeat the id exactly. The output says, in order:

- `Recorded Deletion receipt` (or `already recorded` on a retry);
- `Erased Account <id>`;
- `Billing: nothing left to cancel`, or `Billing: N Stripe cancellation(s) pending`.

If the command fails before `Erased`, nothing in the journal changed; the
receipt stays. Fix the reported problem and rerun the same command. Rerunning
after success, or after an interruption, is safe: an erased Account reports
`already erased` and the command only retries billing.

## 4. Verify, then back up before restarting

```sh
runuser -u flip -- /opt/flip/bin/flip accounts delete --user "$FLIP_DELETE_ACCOUNT"   # must say: no account ... exists
runuser -u flip -- /opt/flip/bin/flip accounts deletion-ledger show --ledger "$FLIP_DELETION_LEDGER"
```

Then, still before restarting, publish a backup now so the receipt leaves the
host ([`journal-backup.md`](journal-backup.md) section 5). `systemctl start`
returns when it finishes:

```sh
systemctl start flip-backup.service
journalctl -u flip-backup.service -n 10 --no-pager -o cat
```

Confirm the newest `journal backup …` line's receipt count includes this
deletion and is followed by `published hourly/…`. Until it is, fix the
reported problem and rerun; flip web stays stopped and the deletion is not
complete.

## 5. Restart

Run section 4 of [`account-administration.md`](account-administration.md):
`systemctl start` and the HTTPS check. The billing sweep starts with the
server and retries any pending cancellation.

Then remove that section's maintenance backup: it still contains the deleted
Account. If it must be kept, it is a backup like any other below.

If billing was pending, rerun the step 3 command after a few minutes. Do not
tell the requester that charges have stopped until it prints
`Billing: nothing left to cancel`.

## 6. Confirm to the requester

Reply to the registered address only after steps 3–5 are done and billing
shows nothing left to cancel. Say that the Account and its data are erased,
the Subscription is cancelled, and that copies in backups are erased again if
a backup is ever restored. Include no Account id or credential.

What the requester may still see is expected:

- **Browser.** An open tab's next request gets 401; the web app treats that as
  a retired identity and clears the signed-in state.
- **RuneLite Plugin.** Its access token gets 401 and its refresh is refused
  with `invalid_grant`, so it asks to reconnect and stops sending. Offer
  evidence it had not delivered stays in its local files; nothing is uploaded
  to the server, and reconnecting needs a new Account.

## Keeping receipts

A receipt must outlive every backup that could contain its Account, including
journal upgrade backups (`data/journal.db.v*-pre-v*`) and any maintenance
backup kept from section 5. Because every journal backup carries the ledger
as it stood when the backup was taken, the newest backup holds every receipt
still kept, and restoring any older backup reapplies them from it. While any such backup is older than the receipt,
keep it. Once the bucket's 30-day retention is the only source of backups,
receipts are kept for 35 days:

```sh
runuser -u flip -- /opt/flip/bin/flip accounts deletion-ledger prune --ledger "$FLIP_DELETION_LEDGER" --retain-days 35
```

`prune` refuses fewer than 35 days. A pending Cancellation obligation lives in
the journal, not the ledger, and stays until Stripe confirms; the step 3
command reports it.

## Restoring a journal backup

Both `restore-check` and `deletion-ledger apply` replay deletions and
retire all credentials. Restored Accounts stay closed by default because
the backup can predate an email change or disablement.

To allow fresh password resets, stop writers and pass
`--current-journal /private/path/current.db` on the final restore command.
Use the last serving journal with its WAL, or a consistent SQLite copy
taken after shutdown. Keep writers stopped through promotion. Never use a
historical backup as evidence. If the current journal is lost or suspect,
omit the flag and leave Accounts closed.

The tool reads a separate, matching-schema journal and refuses hard links.
Only active live Accounts with matching IDs and creation times can reset
at the current verified address. Missing, older or conflicting records stay
closed. If replay freed a mailbox, rerun `deletion-ledger apply` on the
isolated copy with the same evidence before promotion.

Do steps 1–3 on the trusted machine that holds the backup identity, never on
the host, from a checkout of this repository built with
`go build -o bin/flip ./cmd/flip` at the release that will serve the restored
journal. Restore tools upgrade the copy to their own schema; verify that it
matches the target release before promotion. If that release cannot read the
backup or receipts format, use a compatible repair at its schema or a forward
fix ([schema recovery](deployment-recovery.md#restore-after-a-schema-upgrade)).

1. **Download two artifacts** with the bucket's read credential (see
   [Restore from the bucket](journal-backup.md#restore-from-the-bucket)): the
   backup to restore, and the **newest** backup in the bucket, from `hourly/`
   or `daily/`, whichever is later. The newest one's ledger holds a receipt for
   every Account any older backup could contain. If they are the same
   artifact, download it once.

   ```sh
   aws s3 ls s3://BUCKET/hourly/ --profile flip-backup-read
   aws s3 cp s3://BUCKET/daily/flip-journal-20261020.tar.gz.age restore.age --profile flip-backup-read
   aws s3 cp s3://BUCKET/hourly/flip-journal-20261025T010000Z-3f9c2a1b7d04.tar.gz.age newest.age --profile flip-backup-read
   ```

2. **Put the identity in a private file** from the password manager entry
   ([`journal-backup.md`](journal-backup.md) section 1). restore-check reads
   only the file named by `--identity`; there is no default path or
   environment variable.

   ```sh
   umask 077
   mkdir -p ~/flip-restore
   pbpaste > ~/flip-restore/identity.txt   # after copying the AGE-SECRET-KEY-PQ-1… (or, for a classical identity, AGE-SECRET-KEY-1…) line
   ```

3. **Run the check** into a path that does not exist yet. restore-check asks
   Stripe for every receipt Account's Customer, including ones created after
   the backup, so it needs the host's `FLIP_WEB_ORIGIN` and `FLIP_STRIPE_*`
   lines from `/etc/flip/web.env`, kept in the password manager
   ([`deployment.md`](deployment.md#host-setup) step 5); without them, or
   without Stripe, it writes nothing.

   ```sh
   pbpaste > ~/flip-restore/web.env   # after copying those lines
   (set -a; . ~/flip-restore/web.env; set +a
    bin/flip accounts restore-check --backup restore.age --receipts-from newest.age \
      --identity ~/flip-restore/identity.txt --destination ~/flip-restore/journal.db)
   rm ~/flip-restore/identity.txt ~/flip-restore/web.env
   ```

   Omit `--receipts-from` only when restoring the newest backup. The check
   upgrades older schemas, refuses newer ones and writes `--destination`
   only after integrity and foreign key checks pass. Check the counts
   before promotion.

   ```
   Decrypted backup: schema version 35, snapshot 2026-10-20T00:00:00Z.
   Receipts: 2 Deletion receipt(s) from the receipts source, snapshot 2026-10-25T01:00:00Z.
   Opened: schema version 35.
   Reapplied 2 receipt(s): 1 Account(s) erased, 1 already absent, 0 Cancellation obligation(s) retained.
   Retired credentials: 14 Browser session(s), 3 Plugin session(s) with their access and refresh tokens, 0 refresh recovery result(s), 0 approved authorization code(s), 0 pending Plugin request(s), 2 Account action(s).
   Access: all passwords retired. 0 Account(s) eligible for a fresh password reset, 4 closed.
   Checks passed: integrity, foreign keys, schema version 35.
   Billing: 0 Stripe cancellation(s) pending; flip web attempts them when it starts.
   Restored copy written to /home/operator/flip-restore/journal.db. Promote it only with every journal writer stopped.
   ```

   The command never replaces an existing destination. A missing or wrong
   identity, a corrupt or truncated artifact, or an older receipts source
   stops the restore before publication.

   If the command fails after linking the checked copy into place, it tries
   to remove that link and sync the directory again. If it confirms removal,
   fix the reported problem and retry at the same path. If it reports
   **publication uncertain**, the destination may still contain personal
   data. Do not promote it. Inspect the path, resolve the filesystem error
   and retry with a new destination. Promote only after the command succeeds.

4. **Promote the checked copy** with every writer stopped. Copy it to the host
   with `scp ~/flip-restore/journal.db root@HOST:`. On the host, run
   `systemctl stop flip-backup.timer` so no backup opens the journal mid-swap,
   then stop every journal writer as in section 2 above. The copy is staged
   before the live journal moves because flip web creates an empty journal
   when none is in place:

   ```sh
   cd /var/lib/flip
   install -d -o flip -g flip -m 700 data/replaced
   install -o flip -g flip -m 600 /root/journal.db data/journal.db.restored
   for f in data/journal.db data/journal.db-wal data/journal.db-shm; do
     [ -e "$f" ] && mv "$f" data/replaced/
   done
   mv data/journal.db.restored data/journal.db
   rm /root/journal.db
   ```

5. **Restart** as in section 5 above, then run
   `systemctl start flip-backup.timer`. Eligible owners reset their password,
   sign in and reconnect Plugins. The billing sweep retries pending
   cancellations and confirms any already settled in Stripe without a charge.
   Delete temporary journal copies and `~/flip-restore` on the trusted machine.
   Treat `data/replaced` like any other backup containing deleted Accounts.

`flip accounts deletion-ledger apply --ledger … --journal …` is for a
plaintext copy already on the host, such as a journal upgrade backup or a
maintenance backup: it applies the current local ledger, retires restored
credentials and asks Stripe for each receipt Account's Customer. Use an
isolated copy and tools matching the target release
([schema recovery](deployment-recovery.md#restore-after-a-schema-upgrade)).
