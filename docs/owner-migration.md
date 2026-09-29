# Converting a proof-of-concept journal to an owned one

> Historical procedure. The `accounts migrate-owner` command was removed after
> the operator journal reached the current schema. These steps are no longer
> available in the CLI.

`journal.db` is shared, and every personal row in it has an Account owner.
A journal written before that — schema version 7, the proof-of-concept
personal tables plus the Account identity foundation — has rows with no owner
at all, so ordinary commands refuse to open it and point here.

Assigning those rows an owner is a one-time conversion an operator runs
deliberately, with a backup and a report:

```sh
flip accounts migrate-owner --user <id> --backup <path> --dry-run   # preview
flip accounts migrate-owner --user <id> --backup <path>             # convert
```

Nothing upgrades a version-7 journal on its own. Running `flip run` or any
other command against one changes nothing about it.

## What the conversion does

All seven personal tables move into the owned schema in **one transaction**:
runs, suggestions, decisions, offers, offer observations, overrides, and
notified fills. The linked-device `plugin_devices` table is created empty:
the legacy journal has no safe linked-device attribution to import.
The Account identity records (`users`, `password_credentials`,
`security_events`, `bootstrap_state`) retain every value; their tables are
rebuilt into the current canonical identity schema as part of the same
transaction.

Some facts are renamed or renormalized on the way. These are the ones worth
knowing before you review a report:

| Legacy fact | Target fact |
| --- | --- |
| `runs.run_id` (Unix seconds, also the identity) | `runs.created_at_ms`, plus a database-allocated `run_id` with no time meaning |
| score-generation time (never recorded) | `runs.score_generated_at_ms`, null unless independently recovered |
| `imported_at`, `updated_at`, `notified_at` (seconds) | `*_at_ms` (milliseconds) |
| event timestamps already in milliseconds | kept exactly |
| `decisions.decision_id`, nullable and non-unique | required and unique per Account |
| device provenance (did not exist) | `device_id`, null for every imported row |

Every imported run gets `source = 'import'`. Its git revision, semantics
version, configuration JSON, and nullable prediction values are preserved
verbatim: they are the provenance that lets calibration pick comparable
samples later.

**Score-generation time stays unknown unless it can be proved.** The old
scheduler offset run ids per horizon tier, so an id that *looks* like an
offset is not evidence of anything. A time is recovered only when a complete
tier group is present — every configured tier at its exact offset, agreeing on
git revision, semantics, and configuration, each with suggestions carrying
that tier's windows. Everything else stays null. The report records which runs
were recovered and on what evidence.

**No Decision is ever merged away.** A valid unique identifier is retained. A
missing one, and *every* member of a duplicated group, gets a fresh UUID, and
the report maps each replacement back to its source row id. That mapping is
the only record of the old identifiers once the conversion commits, which is
why the report is written before the commit rather than after it.

## 1. Prepare maintenance

The conversion takes exclusive access to the journal file and holds it from
the backup through the commit, so nothing can change the source between the
snapshot and the conversion that describes it.

Stop everything that opens the journal first — any `flip` command, any editor
or SQLite shell you left open, any server an older build left running. If
something still holds the file, the conversion refuses it:

```
owner migration: another process is using this journal; stop every `flip`
command and any other process holding it, then rerun (nothing was changed)
```

Choose a destination for the recovery artifacts in a directory you own that is
not writable by group or others, on a filesystem with room for a copy of the
journal plus conversion working space. The backup path must not exist, and
neither may its SQLite sidecars or the report beside it — the converter never
overwrites a recovery artifact.

```sh
mkdir -p ~/flip-recovery && chmod 700 ~/flip-recovery
flip accounts list
```

## 2. Review the dry run

```sh
flip accounts migrate-owner --user <id> \
    --backup ~/flip-recovery/journal-before-owner.db --dry-run
```

The dry run reads the journal through a read-only snapshot. It creates no
backup, no report, and no SQLite sidecar, and it changes nothing — including
the journal mode.

Read the planned counts, the run identity and score-time plan, the Decision ID
plan, and the free-space figures. The Decision UUIDs it prints are previews:
execution discards them and allocates its own against the protected source.

If it reports blockers, it names each one by table and key, for example:

```
table=flip_overrides key=orphan-override reason=missing Offer parent
```

Blockers are never repaired automatically. Export the named rows, repair a
**copy** of the journal, rerun the dry run against that copy until it is
ready, and only then repeat against the protected source. A key that contains
text unsafe to print appears as a `sha256:` reference — match it by computing
the digest of the value locally on your copy.

The converter recognizes both supported version-7 identity layouts, including
a historical layout that did not explicitly spell `NOT NULL` on its text
primary keys. It still rejects any other constraint or column variation.

## 3. Convert

```sh
flip accounts migrate-owner --user <id> \
    --backup ~/flip-recovery/journal-before-owner.db
```

Execution repeats every dry-run check under the exclusive access it then
converts through; an earlier dry run is a review step, not a permission slip.
It creates the backup, verifies it by reopening it independently, converts,
writes the report, and commits.

Success prints `Ownership migration: COMMITTED` and names both artifacts.

## 4. Verify the backup and report yourself

The converter's own verification is not the only check you should have.

```sh
sqlite3 ~/flip-recovery/journal-before-owner.db \
    'PRAGMA user_version; PRAGMA integrity_check; PRAGMA foreign_key_check;
     SELECT count(*) FROM runs;'
```

The backup is the legacy journal, so it still reports `user_version = 7` and
still has the legacy column spellings and identifiers. That is what makes it a
usable restore.

```sh
jq '{status, finalized_by, owner_account_id, source_schema_version,
     target_schema_version, table_counts, backup_verification}' \
    ~/flip-recovery/journal-before-owner.db.conversion-report.json
```

The report is written with owner-only permissions and holds no credentials,
email addresses, display names, item names, prices, or configuration
documents. Record identifiers that are not plain text appear as `sha256:`
references. It does record the journal and backup paths verbatim, because
recovery needs them — treat it like any other operational log rather than
pasting it into a public issue.

If a conversion ever reports that the backup could not be verified, it leaves
the artifact in place and writes a `rolled_back` report beside it whose
`backup_verification.verified` is `false`. That file is **not** a restore
path: the source is untouched, so retry with a new backup path rather than
restoring anything.

Then confirm the converted journal opens as an ordinary owned one:

```sh
flip accounts list
flip grade --user <id>
```

**Keep the backup.** Once the conversion commits, it is the only complete copy
of the legacy journal — including the legacy Decision identifiers the target
no longer stores. Retain it for as long as you might want to audit the
conversion, and treat it as being exactly as sensitive as the journal itself.

## When a retry is safe

Read the report's `status`:

| `status` | What it means | What to do |
| --- | --- | --- |
| `rolled_back` | The attempt failed before committing. The source is the complete legacy journal, unchanged. | Fix the cause and retry with **new** backup and report paths (or move the old artifacts aside first). Check `backup_verification.verified` before trusting any backup left beside it. |
| `committed` | The conversion happened. The source is the owned journal. | Nothing. Do not rerun the conversion. |
| `prepared` | The attempt was validated and its evidence persisted, but the run did not confirm the commit. | Establish the outcome — see below. |

A retry is safe whenever the source journal is still at version 7. Rerunning
against an already-converted journal is refused (`schema version 10 is already
Account-owned`, naming whatever version the target actually is) and changes
nothing, so a mistaken retry is not dangerous — it simply does not run.

Never restore the backup over a journal that converted successfully. That
would discard everything recorded since.

## Recognizing a committed conversion after interrupted reporting

If a run is killed between committing and finishing its report, the report on
disk still says `prepared` while the journal is already converted. A
`prepared` report is **not** evidence of a rollback.

Ask the source journal, which cannot be wrong about its own schema:

```sh
sqlite3 data/journal.db 'PRAGMA user_version;'
```

- `8` or above — the conversion committed. (The conversion produces whatever
  Account-owned version this build creates; later additive tables have
  raised it since, so read "not 7" rather than one number.)
- `7` — it never committed; the journal is the complete legacy source.

Then finish the report from that durable evidence rather than converting
again:

```sh
flip accounts migrate-owner \
    --backup ~/flip-recovery/journal-before-owner.db --finish-report
```

That mode converts nothing and restores nothing. It reads the prepared report
and the source's schema version, re-verifies the backup the report names,
records the outcome it establishes, and marks the report
`finalized_by: recovery`. A report that already reached `committed` or
`rolled_back` is left alone.

### Known gap: `--finish-report` can misread a WAL journal

On a journal in WAL mode — which is how `flip` opens the real one —
`--finish-report` can record `rolled_back` for a conversion that actually
committed. It reads the schema version through an immutable connection
(`readSchemaVersionAsIs` via `readOnlySQLiteDSN`), and immutable connections
deliberately ignore `-wal` contents. A commit still sitting in the `-wal` is
invisible to it, so it sees version 7 and concludes the conversion never
happened. That precondition holds for `--dry-run`, which refuses a nonempty
WAL; recovery runs precisely when the `-wal` holds the answer.

The `sqlite3 'PRAGMA user_version;'` reading above honors the `-wal` and is
authoritative. **Trust it over the report status.**

The consequence is bounded but real. Restoring the backup after this
misdiagnosis returns the complete legacy journal, so re-running the conversion
loses nothing — *unless* you recorded new rows into the converted journal
before you discovered the mistake. Establish the outcome with `sqlite3` before
you use a journal whose report says `rolled_back`.

A missing or damaged backup does not stop the diagnosis — the source's schema
version is what establishes the outcome — but it is reported as its own fact:

```
backup re-verification: verified=false schema_version=0 integrity_check= foreign_key_check=
WARNING: the backup is no longer usable (backup is missing or unreadable at
the path this report names); this journal has no verified restore path
```

The same command surfaces the outcome when a run reports that it committed but
could not finalize:

```
owner migration: the conversion COMMITTED, but its report could not be
finalized: ... The source is the converted journal -- do not rerun the
conversion. Finish the report from its durable evidence:
    flip accounts migrate-owner --backup <path> --finish-report
```

## Repairing on a copy

Every repair happens on a copy, never on the journal you intend to convert:

```sh
cp data/journal.db /tmp/journal-repair.db
sqlite3 /tmp/journal-repair.db   # export or repair the rows the dry run named
flip accounts migrate-owner --user <id> --backup /tmp/repair-backup.db \
    -c /tmp/repair-config.yaml --dry-run
```

Point the dry run at the copy with a config whose `journal_path` names it.
When the copy converts cleanly, apply the same repair to the real journal and
rerun the dry run against it before converting.

## Cutover

Activating the converted journal for real — scheduling the maintenance window,
stopping and restarting the service, and moving the operator's live file — is
an operator action. It is deliberately outside this tooling and outside its
tests: development, failure rehearsal, and every automated check run against
isolated fixtures or copies, never against a live journal.
