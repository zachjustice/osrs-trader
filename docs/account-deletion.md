# Account deletion and restore

Use this runbook to fulfil an emailed Account deletion request on the current
macOS deployment, and to prepare a restored journal so a deleted Account does
not come back. Both use the local `flip accounts` commands; there is no HTTP
route for either. Run the commands from the repository the launchd service
uses, so `data/journal.db` is the served journal.

Three things are written, and each has its own rule:

- **The journal.** `flip accounts delete` erases the Account and everything it
  owns in one transaction. Security events stay as anonymous history; the
  Account's references and their metadata are removed. A failure before
  commit leaves the journal unchanged.
- **The Deletion receipt ledger.** A private file outside the journal
  directory, holding only Account ids and the time each deletion was
  recorded. The receipt is written before erasure, so every committed
  deletion has one, and recording again keeps the first receipt.
- **Stripe.** Erasure keeps a Cancellation obligation for a paying Account.
  Stripe is called after the commit; a failure leaves the obligation for
  flip web's billing sweep, which retries with backoff across restarts.
  A late Checkout payment or signed event finds no Account and is canceled.

## 1. Verify the request

1. Take the requester's address from the email, then find the Account:
   `bin/flip accounts list`. Note the exact Account id.
2. Reply only to the **registered** address shown by `accounts list`, never to
   a different reply-to. Ask the requester to confirm from that address that
   they want this Account and all its Characters, trading records, Linked
   devices and billing deleted. Do not ask for a password, reset link, Plugin
   token, or any other credential, and do not accept one if offered.
3. Run the read-only preview and check it is the Account the requester means:

   ```sh
   cd /Users/zach/Code/osrs-trader
   export FLIP_DELETE_ACCOUNT='paste-account-uuid'
   bin/flip accounts delete --user "$FLIP_DELETE_ACCOUNT"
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
(its action and reason are not used here), then all of section 2: it unloads
flip web with `launchctl bootout`, confirms with `lsof` that nothing holds the
journal, and takes a maintenance backup. Do not run its section 3. The
collector writes only `market.db` and can keep running.

## 3. Delete

The ledger lives outside the repository and its `data` directory, where
journal backups are written; the command refuses a path inside it. Create its
directory once:

```sh
export FLIP_DELETION_LEDGER="$HOME/.local/state/flip-deletions/ledger.json"
mkdir -p -m 700 "$(dirname "$FLIP_DELETION_LEDGER")"
```

Run the deletion with the same configuration flip web uses, so it can call
Stripe with the deployment's key:

```sh
(set -a; source ~/.config/flip/web.env; source ~/.config/flip/stripe-test.env; set +a
 bin/flip accounts delete --user "$FLIP_DELETE_ACCOUNT" --confirm "$FLIP_DELETE_ACCOUNT" \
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

## 4. Verify and copy the receipt off-host

```sh
bin/flip accounts delete --user "$FLIP_DELETE_ACCOUNT"          # must say: no account ... exists
bin/flip accounts deletion-ledger show --ledger "$FLIP_DELETION_LEDGER"
```

Copy the ledger to the protected off-host location where the deployment's
restore material is kept (an encrypted volume or host only the operator can
read), preserving its mode, and check the copy reads back:

```sh
cp -p "$FLIP_DELETION_LEDGER" "/Volumes/<protected off-host volume>/flip-deletion-ledger.json"
bin/flip accounts deletion-ledger show --ledger "/Volumes/<protected off-host volume>/flip-deletion-ledger.json"
```

The deletion is not complete until the copy lists the receipt. Repeat the
copy after every deletion and every prune.

## 5. Restart

Run section 4 of [`account-administration.md`](account-administration.md):
`launchctl bootstrap` and the HTTPS check. The billing sweep starts with the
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
backup kept from section 5. While any such backup is older than the receipt,
keep it. Once the planned 30-day backup policy is the only source of backups,
receipts are kept for 35 days:

```sh
bin/flip accounts deletion-ledger prune --ledger "$FLIP_DELETION_LEDGER" --retain-days 35
```

`prune` refuses fewer than 35 days. A pending Cancellation obligation lives in
the journal, not the ledger, and stays until Stripe confirms; the step 3
command reports it.

## Restoring a journal backup

A restored journal predates every deletion made since its backup, and its
Browser sessions, Plugin credentials and Account actions may have been revoked
since. It must not be served until both are corrected. Never hand-write SQL
for this.

1. Stop flip web and every journal writer as in section 2 above. Keep them
   stopped until step 5 below.
2. Copy the backup to an isolated path outside the repository, for example
   `$HOME/.local/state/flip-restore/journal.db`. Do not overwrite
   `data/journal.db` yet.
3. Use the local ledger, or the off-host copy if the host was lost. Apply it to
   the copy:

   ```sh
   (set -a; source ~/.config/flip/web.env; source ~/.config/flip/stripe-test.env; set +a
    bin/flip accounts deletion-ledger apply --ledger "$FLIP_DELETION_LEDGER" \
      --journal "$HOME/.local/state/flip-restore/journal.db")
   ```

   The command first checks Stripe for each receipt's Customer and refuses to
   prepare the copy if Stripe cannot be checked. In one transaction it retains
   cancellation obligations for discovered Customers, erases every ledger
   Account again, and ends every Browser session, Plugin credential, Plugin
   authorization and pending Account action in the copy, then verifies both.
   It prints `Verified. This copy may be promoted.` only on success. A failed
   Stripe lookup leaves the copy unchanged. On any failure, **do not promote**
   the copy: fix the reported problem and run it again, or start over from the
   backup.
4. Promote the verified copy: move the current `data/journal.db` (and its
   `-wal` and `-shm` files) aside, then move the copy into `data/journal.db`.
5. Restart as in section 5 above. Every Account signs in again; Plugins reconnect.
   The billing sweep attempts the Cancellation obligations the apply
   recreated; any already settled in Stripe are confirmed without a charge.
