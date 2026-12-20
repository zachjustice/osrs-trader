# Journal backup

`journal.db` holds the only copy of every Account, credential, Flip, Decision
and Offer Observation. `flip journal backup` writes one encrypted artifact of
it, together with the Deletion receipt ledger, while `flip web` keeps serving, and with `--publish` sends it to versioned,
S3-compatible storage off the host (section 5), so losing the host does not
lose the data. `market.db` is a cache the collector rebuilds and is never
included.

The host holds **public recipients only**. It can write backups but can never
read them: decrypting needs a private identity that lives with the operator,
not on the host. Lose every copy of the identity and every backup is
unreadable, so its storage (section 1) matters as much as the backups.

## 1. Create the identity and the recipients file

Do this once, on a trusted machine you control rather than the host. From a
checkout of this repository, the pinned `age` tools run as `go tool age` and
`go tool age-keygen`; a packaged `age` release of v1.3 or later works the same.

New installations use a post-quantum hybrid (ML-KEM-768 + X25519) identity, so
an artifact recorded today stays unreadable to someone who later gains a
quantum computer. `-pq` selects it:

```sh
umask 077
go tool age-keygen -pq -o flip-backup-identity.txt   # prints the public key
{ echo "# flip backup, created $(date +%F)"; go tool age-keygen -y flip-backup-identity.txt; } > flip-backup-recipients.txt
```

1. Store the whole of `flip-backup-identity.txt` (the `AGE-SECRET-KEY-PQ-1…`
   line) as a secure note in your password manager, titled so you will find
   it during an outage, for example "flip journal backup identity".
2. Make **one** separate offline recovery copy, for example printed on paper or
   on an encrypted USB drive, and keep it somewhere a loss of your password
   manager (or of the device you use it on) does not also take.
3. Delete `flip-backup-identity.txt` from disk. Nothing else should hold it.
4. `flip-backup-recipients.txt` holds a dated comment and the public
   `age1pq1…` key only, one line of about two thousand characters, so it goes
   to the host as a file rather than retyped. Install it readable by the
   `flip` user the backup runs as:

   ```sh
   scp flip-backup-recipients.txt root@HOST:/etc/flip/backup-recipients.txt
   ssh root@HOST chmod 644 /etc/flip/backup-recipients.txt
   rm flip-backup-recipients.txt
   ```

5. Once the host is configured (section 5), verify the first backup from this
   machine (section 3, [First backup](#first-backup)).

A recipients file lists one public key per line; blank lines and lines starting
with `#` are ignored. Classical X25519 `age1…` keys, from `age-keygen` without
`-pq`, are still accepted, and backups encrypted to them restore as before. One
file may not mix the two kinds: an artifact is only as strong as its weakest
recipient, so age refuses the mix and so does the backup.
To move a classical installation to hybrid, replace the file rather than adding
to it, as
[Move a classical installation to hybrid](#move-a-classical-installation-to-hybrid)
shows. The command refuses a file holding a private
identity or anything else, names the line number, and never prints the line.
If it says a line holds a private identity, the identity has touched the host:
delete that file, rotate (section 4), and treat the old identity as exposed.

## 2. Take a backup

`flip-backup.service` runs `flip journal backup` hourly with `--publish`;
section 5 shows its output, one line naming the artifact, its size, schema
version and how many Deletion receipts it carries.

- `--ledger` is required and names the Deletion receipt ledger
  ([`account-deletion.md`](account-deletion.md) section 3). Initialize the
  empty ledger before the first backup with `flip accounts deletion-ledger init
  --ledger <file>`. A missing file refuses the backup. The
  ledger is read just after the snapshot, so the artifact carries a receipt
  for every deletion the snapshot reflects, and the newest artifact carries
  every receipt still kept; restoring relies on that.

- Run it while `flip web` serves. The snapshot is SQLite's own consistent copy
  (`VACUUM INTO`, the mechanism the schema upgrade's backup uses), including
  commits still in the WAL. Writers keep committing while it runs. Never copy
  `journal.db` with `cp` or `rsync`: that copy can miss the WAL or be torn.
- The unit runs the backup at `Nice=19` and `IOSchedulingClass=idle`. The
  copy, check, compression and encryption are CPU work. On the host's one
  vCPU, a backup at normal priority shares the CPU equally with `flip web`
  whenever both have work. At low priority the backup can take longer under
  load, but requests and scheduler cycles keep the CPU. Run a backup by hand
  as `nice -n 19 ionice -c 3 flip journal backup …` for the same reason.
- The command checks the snapshot passes `quick_check` and is at this binary's
  schema version before encrypting it. If either check fails, nothing is
  encrypted and the command fails.
- The plaintext snapshot is written to a private `.journal-snapshot-*`
  directory beside the journal and removed on success, on failure and on
  Ctrl-C or SIGTERM. Only `kill -9` or a host crash mid-run can leave one; if
  you find such a directory while no backup is running, delete it.
- Encryption writes to a private `.journal-backup-*` file in the output
  directory. Only after encryption finishes and the file is synced and
  closed does the command link it under a new `flip-journal-*.tar.gz.age`
  name. The filesystem must support hard links. Existing backups stay intact.
  A crash can leave a staging file behind. After confirming no backup is
  running, delete the staging file. Never restore from it.
- Use the snapshot time and schema version inside the encrypted payload
  when choosing a backup. The file name alone cannot verify either value.

Without `--out`, `--publish` (section 5) stages the encrypted artifact in a
private `.journal-artifact-*` directory beside the journal and removes it
once published. With both, the local copy is kept.

## 3. Check a backup can be read

On the trusted machine, with the identity pasted from the password manager
into a temporary file, run `flip accounts restore-check` into a new path
([Restoring a journal backup](account-deletion.md#restoring-a-journal-backup),
step 3). It decrypts, checks and reports without touching the artifact; a
copy it writes is safe to delete or, with every writer stopped, to promote.
The artifact comes to the identity, never the identity to the host.

### First backup

A new installation checks its first published backup this way before relying
on the timer. Download it with the read credential (section 5) and check it
from a checkout built with `go build -o bin/flip ./cmd/flip`. A first backup
carries no Deletion receipts, so the check asks Stripe nothing and needs none
of the host's settings:

```sh
umask 077
mkdir -p ~/flip-first-backup && cd ~/flip-first-backup
aws s3 cp s3://BUCKET/daily/flip-journal-20261025.tar.gz.age first.age --profile flip-backup-read
pbpaste > identity.txt   # after copying the AGE-SECRET-KEY-PQ-1… line
/path/to/checkout/bin/flip accounts restore-check --backup first.age --identity identity.txt --destination journal.db
rm identity.txt journal.db first.age
```

It reports `Checks passed: integrity, foreign keys, schema version …` and
`Restored copy written to …`. A refusal naming `--identity` means the host's
recipients file does not match the identity you stored: fix it before the
first backup you would need.

The payload is also readable with the standard tools, which is how to look at
it without `flip`:

```sh
umask 077
mkdir inspect && cd inspect
age --decrypt --identity ../identity.txt /path/to/flip-journal-….tar.gz.age | tar -xz
cat manifest.json            # format, schema_version, snapshot_at_ms
cat deletion-ledger.json     # Deletion receipts: Account ids and times only
sqlite3 journal.db 'PRAGMA integrity_check; PRAGMA foreign_key_check;'
```

Delete the temporary identity file and the decrypted files afterwards: the
journal holds every Account's data. Never promote a journal decrypted this
way; only a copy restore-check wrote has had deletions reapplied and
credentials retired.

## 4. Rotate the identity

Rotation needs no flag day because an artifact is encrypted to every
recipient listed. This is for a new identity of the same kind as the old one;
moving from classical to hybrid has its own steps in
[Move a classical installation to hybrid](#move-a-classical-installation-to-hybrid).

1. Create and store a new identity of the **same kind** as the old one. For
   a classical installation, do **not** pass `-pq`:

   ```sh
   umask 077
   go tool age-keygen -o flip-backup-identity.txt
   ```

   For a hybrid installation, pass `-pq`:

   ```sh
   umask 077
   go tool age-keygen -pq -o flip-backup-identity.txt
   ```

   Derive its public recipient with `go tool age-keygen -y
   flip-backup-identity.txt`, then store and make the offline recovery copy of
   the identity as in section 1. Do not add a hybrid recipient to a classical
   recipients file, or a classical recipient to a hybrid one: use the cutover
   below to change kinds.
2. Add its public key to the recipients file **below** the old one. Every new
   backup now opens with either identity.
3. Once you have confirmed a new backup opens with the new identity
   (section 3), remove the old key from the recipients file.
4. Keep the old identity until the last backup written before step 2 has
   expired: those open with the old identity only.

### Move a classical installation to hybrid

A hybrid and a classical key cannot share a recipients file (section 1), so
there is no overlap: the file is replaced in one step, and every backup from
then on opens with the new identity only. The e2e test
`TestJournalBackupCutoverFromClassicalToHybrid` rehearses these steps with
throwaway keys and a fake bucket.

1. **Identify what the host is configured with.** On the host, as root,
   define `recipient_kinds`, which names each recipient's kind by line number
   and prints no line's content, so it is safe even on a file that might
   wrongly hold a private identity, and run it on the live file:

   ```sh
   recipient_kinds() {
     awk '{ sub(/^[ \t]+/, "") }
     /^(#|$)/   { next }
     /^age1pq1/ { print NR ": hybrid"; next }
     /^age1/    { print NR ": classical"; next }
                { print NR ": not a public recipient" }' "$1"
   }
   recipient_kinds /etc/flip/backup-recipients.txt
   ```

   A `classical` line means this section applies; `hybrid` means it is
   already done. Any `not a public recipient` line: stop and follow the end of
   section 1. On the trusted machine, the identity in the password manager is
   classical if its line starts `AGE-SECRET-KEY-1` and hybrid if it starts
   `AGE-SECRET-KEY-PQ-1`; read the prefix there rather than pasting the line
   anywhere.
2. **Create the hybrid identity** as in section 1, steps 1–3, and store it
   beside the classical one. Retitle the classical note, for example "flip
   journal backup identity (classical, legacy until YYYY-MM-DD)", with the
   date from step 7. Do not delete it.
3. **Stage the replacement beside the live file**, so the switch is a
   `rename` within one filesystem. A backup that starts during the switch
   then reads either the whole old file or the whole new one; copying over
   the live file in place could let it read a half-written one.

   ```sh
   scp flip-backup-recipients.txt root@HOST:/etc/flip/backup-recipients.txt.new
   rm flip-backup-recipients.txt
   ```

   Then in the step 1 shell on the host:

   ```sh
   cd /etc/flip
   chmod 644 backup-recipients.txt.new
   recipient_kinds backup-recipients.txt.new                      # expect 2: hybrid
   ln -f backup-recipients.txt backup-recipients.txt.classical    # kept for rollback
   mv -f backup-recipients.txt.new backup-recipients.txt          # the switch
   recipient_kinds backup-recipients.txt                          # expect 2: hybrid
   ```
4. **Publish and wait for a new backup now** rather than waiting for the
   timer. Stop the timer while any run that started before the switch drains;
   then start and wait for one new run. The trap restores the timer if any
   command fails. A oneshot backup is `activating` while it runs. Capture a
   journal cursor after it drains and just before the fresh start; entries
   after that cursor cannot include a publication from the earlier run, even
   after the new service invocation has exited and been unloaded.

   ```sh
   (
     set -e
     systemctl stop flip-backup.timer
     trap 'systemctl start flip-backup.timer' EXIT
     while :; do
       state="$(systemctl show --value -p ActiveState flip-backup.service)"
       case "$state" in
         activating|deactivating) sleep 1 ;;
         inactive|failed) break ;;
         *) printf 'Unexpected backup service state: %s\n' "$state" >&2; exit 1 ;;
       esac
     done
     journal_cursor="$(journalctl -n 1 --show-cursor --no-pager -o cat | sed -n 's/^-- cursor: //p')"
     test -n "$journal_cursor"
     systemctl start --wait flip-backup.service
     run_log="$(journalctl -u flip-backup.service --after-cursor="$journal_cursor" --no-pager -o cat)"
     printf '%s\n' "$run_log"
     hourly_key="$(printf '%s\n' "$run_log" | sed -n 's/^published \(hourly\/[^[:space:]]*\.tar\.gz\.age\)$/\1/p')"
     test "$(printf '%s\n' "$hourly_key" | awk 'NF { count++ } END { print count + 0 }')" -eq 1
     printf 'New hourly artifact: %s\n' "$hourly_key"
     systemctl start flip-backup.timer
     trap - EXIT
   )
   ```

   The final `New hourly artifact:` line is the key to copy to the trusted
   machine for step 5. If it is the day's first run, the displayed entries
   also name a daily artifact; do not use that daily key, because it may have
   been published before the switch and still be classical.
5. **Verify the new off-host artifact on the trusted machine**, downloading
   the hourly key selected from the new run's step 4 log with the read
   credential. Do not use the daily artifact from [First
   backup](#first-backup): it may have been published before the switch and
   still be encrypted to the old recipient.

   ```sh
   (
     set -e
     umask 077
     hourly_key='hourly/flip-journal-…tar.gz.age' # exact “New hourly artifact” key from step 4
     workdir="$(mktemp -d)"
     trap 'rm -rf "$workdir"' EXIT
     cd "$workdir"
     aws s3 cp "s3://BUCKET/$hourly_key" next.age --profile flip-backup-read
     pbpaste > new-identity.txt   # after copying the new AGE-SECRET-KEY-PQ-1… line
     test "$(stat -f '%Lp' new-identity.txt)" = 600
     /path/to/checkout/bin/flip accounts restore-check --backup next.age --identity new-identity.txt --destination journal.db
   )
   ```

   It reports `Checks passed: …` and `Restored copy written to …`. Once it
   does, delete `/etc/flip/backup-recipients.txt.classical` on the host.
6. **Roll back** if the check refuses (a refusal naming `--identity` means
   the host's file does not match the identity you stored), or for any other
   reason before step 5 passes. On the host, as root:

   ```sh
   mv -f /etc/flip/backup-recipients.txt.classical /etc/flip/backup-recipients.txt
   ```

   Backups from then on open with the classical identity again; check the
   next one with it as in step 5. Any artifact published while the hybrid
   file was live opens with the hybrid identity only, so keep that identity
   too until those expire, or until you retry the switch with it.
7. **Keep the classical identity until the last classical artifact has
   expired.** Everything published before the switch opens with it only:
   hourly artifacts for 2 days, daily ones for 30, including the daily of the
   switch day if it was published first. Allow for the lifecycle's rounding
   to midnight UTC and its noncurrent versions (section 5), and any Object
   Lock retention: keep it at least **33 days** after the switch. Then delete
   the classical identity from the password manager and destroy its offline
   recovery copy, along with any artifacts you downloaded before the switch.

**What the switch does not change.** Artifacts are never re-encrypted. Every
copy made before the switch, in the bucket until it expires, in a noncurrent
version, on a machine you downloaded it to, or taken by anyone who read the
bucket (an R2 host token can), stays encrypted to the classical recipient
only. Against today's attackers it stays as safe as the classical identity is
secret, so keep that identity protected for as long as it exists. Against
someone who recorded it and later gains a quantum computer it has no
post-quantum protection, and expiring the bucket's copies or deleting the
identity does not add any to copies already taken. Only artifacts written
after the switch carry it.

## 5. Publish off-host

The host's credential can only **create** objects, and `flip` matches it: the
publishing code sends one kind of request, a conditional `PUT` with
`If-None-Match: *` that fails rather than replace an object. It has no read,
list, overwrite or delete to call. Retention is the bucket's job, through the
lifecycle rules below; restore uses the provider's own tooling and a separate
read credential kept off the host.

Each run publishes its artifact under `hourly/` with the artifact's unique
name, then asks for the UTC day's daily name,
`daily/flip-journal-YYYYMMDD.tar.gz.age`. Only the first run of the day gets
it; later runs report that it was already published, without listing or
reading the bucket. A failed snapshot, encryption or upload is retried within
the run (three attempts) and then exits non-zero with what to check; it keeps
no retry state, so the next scheduled run starts fresh.

### Bucket setup

Do this once in the provider's console or CLI, with an administrator
credential that never reaches the host. The commands are AWS's; Backblaze B2
and MinIO offer the same controls under their own names. Cloudflare R2 does
not, so it has its own setup in [Cloudflare R2](#cloudflare-r2).

1. **Create the bucket** in the region you want, with public access blocked.
2. **Turn versioning on.** A provider that ignores `If-None-Match` overwrites
   instead of refusing; versioning is what keeps the earlier object then, and
   a deleted object stays recoverable as a noncurrent version until the
   lifecycle removes it.

   ```sh
   aws s3api put-bucket-versioning --bucket BUCKET --versioning-configuration Status=Enabled
   ```

3. **Add lifecycle rules** for the two prefixes `flip` writes. Hourly artifacts
   expire after 48 hours and daily ones after 30 days. An expired artifact
   becomes a noncurrent version, so each rule also deletes noncurrent versions
   a day later; without that, versioning would keep every artifact for ever.
   S3 counts lifecycle days to the next midnight UTC, so an object can outlive
   its rule by up to a day.

   ```json
   {
     "Rules": [
       {
         "ID": "flip-hourly", "Status": "Enabled",
         "Filter": { "Prefix": "hourly/" },
         "Expiration": { "Days": 2 },
         "NoncurrentVersionExpiration": { "NoncurrentDays": 1 }
       },
       {
         "ID": "flip-daily", "Status": "Enabled",
         "Filter": { "Prefix": "daily/" },
         "Expiration": { "Days": 30 },
         "NoncurrentVersionExpiration": { "NoncurrentDays": 1 }
       }
     ]
   }
   ```

   ```sh
   aws s3api put-bucket-lifecycle-configuration --bucket BUCKET --lifecycle-configuration file://lifecycle.json
   ```

4. **Create the host credential**, allowed to create objects under those two
   prefixes and nothing else: no `s3:GetObject`, `s3:ListBucket`,
   `s3:DeleteObject` or any other action.

   ```json
   {
     "Version": "2012-10-17",
     "Statement": [{
       "Effect": "Allow",
       "Action": "s3:PutObject",
       "Resource": ["arn:aws:s3:::BUCKET/hourly/*", "arn:aws:s3:::BUCKET/daily/*"]
     }]
   }
   ```

   Attach it to a dedicated IAM user and create that user's access key. If a
   provider cannot scope a key this narrowly, give the host the narrowest key
   it can issue and rely on versioning and the lifecycle for history.
5. **Create a separate read credential** (`s3:GetObject`,
   `s3:GetObjectVersion` and `s3:ListBucket` on the bucket) and keep it with
   the operator, in the password manager beside the backup identity. It never
   goes on the host.
6. **Object Lock** is optional. It makes even an administrator unable to
   delete an object before its retention ends, which protects against a
   compromised provider account as well as the host. It must be enabled when
   the bucket is created, and its default retention applies to both prefixes,
   so keep it no longer than the hourly expiry (2 days) or hourly artifacts
   outlive their rule. `flip` sends `Content-MD5`, which locked buckets require.

### Cloudflare R2

R2 has no versioning, and no key that can create objects without also reading,
listing, overwriting and deleting them. Its bucket lock rules take the place of
both: a rule on a prefix blocks overwrites and deletes, lifecycle removal
included, until its retention ends. A compromised host key therefore cannot
destroy backup history, though it can still read and list the encrypted
artifacts.

- Object lifecycle rules: `hourly/` deletes objects 2 days after upload,
  `daily/` after 30 days.
- Bucket lock rules on the same prefixes, retaining for 2 and 30 days.
- The host key is an Object Read & Write API token scoped to this bucket and,
  where the form offers it, to the host's address. The read credential is an
  Object Read only token kept with the operator.
- `FLIP_BACKUP_S3_ENDPOINT` is `https://ACCOUNT_ID.r2.cloudflarestorage.com`
  and `FLIP_BACKUP_S3_REGION` is `auto`.

R2 answers a create over a locked name with `409 ObjectLockedByBucketPolicy`
before it evaluates `If-None-Match`. `flip` reads that as already published,
as it does a `412`, so every run after a day's first still succeeds.

### Configure the host

The settings come from the deployment environment only, never `config.yaml`.
All five are required with `--publish`; a missing or malformed one fails the
run naming the variable, never its value, and no output or log carries the
credential.

| Variable | Value |
| --- | --- |
| `FLIP_BACKUP_S3_ENDPOINT` | The provider's https origin, e.g. `https://s3.us-east-1.amazonaws.com` or `https://ACCOUNT.r2.cloudflarestorage.com`. Requests are path-style (`/BUCKET/KEY`). |
| `FLIP_BACKUP_S3_REGION` | The bucket's region, e.g. `us-east-1`; `auto` for R2. |
| `FLIP_BACKUP_S3_BUCKET` | The bucket name. |
| `FLIP_BACKUP_S3_ACCESS_KEY_ID` | The host credential's access key id. |
| `FLIP_BACKUP_S3_SECRET_ACCESS_KEY` | The host credential's secret. |

They go in `/etc/flip/backup.env`. The HTTPS heartbeat URL lives separately in
`/etc/credstore/flip-backup-heartbeat.curl`
([`deployment.md`](deployment.md#host-setup) steps 5–6), and
`flip-backup.timer` runs the backup hourly. To run one now:

```sh
systemctl start flip-backup.service
journalctl -u flip-backup.service -n 10 --no-pager -o cat
```

A successful run prints:

```
journal backup flip-journal-20261025T010000Z-3f9c2a1b7d04.tar.gz.age: 182733 bytes, schema version 35, 0 deletion receipt(s)
published hourly/flip-journal-20261025T010000Z-3f9c2a1b7d04.tar.gz.age
published daily/flip-journal-20261025.tar.gz.age
backup: published, sending heartbeat
```

The final line marks the start of the heartbeat attempt. Verify the service
exit status and monitor receipt to confirm delivery.

### Restore from the bucket

On the trusted machine, with the read credential configured as its own
profile:

```sh
aws s3 ls s3://BUCKET/daily/ --profile flip-backup-read
aws s3 cp s3://BUCKET/daily/flip-journal-20261025.tar.gz.age . --profile flip-backup-read
```

For an hourly artifact, list `hourly/` instead. To recover an object that was
overwritten or deleted, `aws s3api list-object-versions --prefix daily/` finds
its earlier version and `aws s3api get-object --version-id` downloads it. To
restore, also download the newest artifact in either prefix: its ledger is
what `flip accounts restore-check --receipts-from` reapplies
([Restoring a journal backup](account-deletion.md#restoring-a-journal-backup)). `rclone` or the provider's console work
equally well; `flip` itself has no way to read the bucket.
