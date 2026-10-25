# Journal backup

`journal.db` holds the only copy of every Account, credential, Flip, Decision
and Offer Observation. `flip journal backup` writes one encrypted artifact of
it while `flip web` keeps serving. `market.db` is a cache the collector
rebuilds and is never included.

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
mkdir -p -m 700 ~/flip-backups
bin/flip journal backup --recipients ~/.config/flip/backup-recipients.txt --out ~/flip-backups
```

It prints one line naming the artifact, its size and schema version:

```
journal backup /Users/zach/flip-backups/flip-journal-20261024T150405Z-3f9c2a1b7d04.tar.gz.age: 182733 bytes, schema version 35
```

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

## 3. Check a backup can be read

On the trusted machine, with the identity pasted from the password manager
into a temporary file:

```sh
umask 077
mkdir restore-check && cd restore-check
age --decrypt --identity ../identity.txt /path/to/flip-journal-….tar.gz.age | tar -xz
cat manifest.json            # format, schema_version, snapshot_at_ms
sqlite3 journal.db 'PRAGMA integrity_check; PRAGMA foreign_key_check;'
```

Delete the temporary identity file and `restore-check` afterwards: the
decrypted journal holds every Account's data. Before promoting a restored
journal to production, follow [Restoring a journal backup](account-deletion.md#restoring-a-journal-backup)
so a deleted Account does not come
back.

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
