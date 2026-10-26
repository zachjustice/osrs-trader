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
`go tool age-keygen`; a packaged `age` release works the same.

```sh
umask 077
go tool age-keygen -o flip-backup-identity.txt   # prints the public key
go tool age-keygen -y flip-backup-identity.txt   # prints it again, any time
```

1. Store the whole of `flip-backup-identity.txt` (the `AGE-SECRET-KEY-1…`
   line) as a secure note in your password manager, titled so you will find
   it during an outage, for example "flip journal backup identity".
2. Make **one** separate offline recovery copy, for example printed on paper or
   on an encrypted USB drive, and keep it somewhere a loss of your password
   manager (or of the device you use it on) does not also take.
3. Delete `flip-backup-identity.txt` from disk. Nothing else should hold it.
4. On the host, create the recipients file with the public key only:

   ```sh
   mkdir -p ~/.config/flip
   printf '# flip backup, created YYYY-MM-DD\nage1...\n' > ~/.config/flip/backup-recipients.txt
   ```

A recipients file lists one `age1…` public key per line; blank lines and lines
starting with `#` are ignored. Post-quantum `age1pq1…` keys are also accepted,
but one file may not mix the two kinds. The command refuses a file holding a
private identity or anything else, names the line number, and never prints the
line. If it says a line holds a private identity, the identity has touched the
host: delete that file, rotate (section 4), and treat the old identity as
exposed.

## 2. Take a backup

```sh
cd /Users/zach/Code/osrs-trader
mkdir -p -m 700 ~/flip-backups ~/.local/state/flip-deletions
bin/flip journal backup --recipients ~/.config/flip/backup-recipients.txt \
  --ledger "$HOME/.local/state/flip-deletions/ledger.json" --out ~/flip-backups
```

It prints one line naming the artifact, its size, schema version and how many
Deletion receipts it carries:

```
journal backup /Users/zach/flip-backups/flip-journal-20261024T150405Z-3f9c2a1b7d04.tar.gz.age: 182733 bytes, schema version 35, 0 deletion receipt(s)
```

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
- The command checks the snapshot passes `quick_check` and is at this binary's
  schema version before encrypting it. If either check fails, nothing is
  encrypted and the command fails.
- The plaintext snapshot is written to a private `.journal-snapshot-*`
  directory beside the journal and removed on success, on failure and on
  Ctrl-C or SIGTERM. Only `kill -9` or a host crash mid-run can leave one; if
  you find such a directory while no backup is running, delete it.
- Each artifact gets a new name and is created exclusively, so a backup never
  replaces an earlier one. The snapshot time and schema version live inside the
  encrypted payload; trust those, not the file name.

Without `--out`, `--publish` (section 5) stages the encrypted artifact in a
private `.journal-artifact-*` directory beside the journal and removes it
once published. With both, the local copy is kept.

## 3. Check a backup can be read

On the trusted machine, with the identity pasted from the password manager
into a temporary file, run `flip accounts restore-check` into a new path
([Restoring a journal backup](account-deletion.md#restoring-a-journal-backup),
step 3). It decrypts, checks and reports without touching the artifact; a
copy it writes is safe to delete or, with every writer stopped, to promote.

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
recipient listed.

1. Create the new identity as in section 1 and store it the same way.
2. Add its public key to the recipients file **below** the old one. Every new
   backup now opens with either identity.
3. Once you have confirmed a new backup opens with the new identity
   (section 3), remove the old key from the recipients file.
4. Keep the old identity until the last backup written before step 2 has
   expired: those open with the old identity only.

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

Keep them in a file only the service account can read, and run the backup
hourly from a script that sources it:

```sh
umask 077
cat > ~/.config/flip/backup-s3.env <<'ENV'
export FLIP_BACKUP_S3_ENDPOINT=https://s3.us-east-1.amazonaws.com
export FLIP_BACKUP_S3_REGION=us-east-1
export FLIP_BACKUP_S3_BUCKET=BUCKET
export FLIP_BACKUP_S3_ACCESS_KEY_ID=AKIA...
export FLIP_BACKUP_S3_SECRET_ACCESS_KEY=...
ENV
cat > ~/.config/flip/flip-backup-launch.sh <<'SH'
#!/bin/sh
set -eu
. "$HOME/.config/flip/backup-s3.env"
cd /Users/zach/Code/osrs-trader
exec bin/flip journal backup --recipients "$HOME/.config/flip/backup-recipients.txt" \
  --ledger "$HOME/.local/state/flip-deletions/ledger.json" --publish
SH
chmod 700 ~/.config/flip/flip-backup-launch.sh
```

Schedule the script hourly (a launchd job with `StartInterval` 3600, or a cron
entry) and alert on a non-zero exit. On the production host,
`deploy/systemd/flip-backup.timer` does both, alerting through a
dead-man's-switch ping ([`deployment.md`](deployment.md#host-setup)). A successful run prints:

```
journal backup flip-journal-20261025T010000Z-3f9c2a1b7d04.tar.gz.age: 182733 bytes, schema version 35, 0 deletion receipt(s)
published hourly/flip-journal-20261025T010000Z-3f9c2a1b7d04.tar.gz.age
published daily/flip-journal-20261025.tar.gz.age
```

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
