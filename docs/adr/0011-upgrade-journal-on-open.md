---
status: accepted
---

# Upgrade the journal on open, behind a checked backup

`journal.db` is the irreplaceable operator record. Refusing every version but
the current one leaves real upgrades to hand-run steps with one-off backups.
Opening checks `user_version`, never the schema's shape, so a schema redefined
in place goes undetected once a real journal is at that version. This records
the smallest mechanism that holds for one operator and one journal.

- **Upgrade on open, except when version 22 needs a Character mapping.** There
  is one operator and one journal, so a separate command adds a step to forget
  and a state ("binary newer than journal") that every other command would still
  have to handle. Opening an older journal upgrades it, once, under the same
  immediate transaction that already creates a fresh schema, so concurrent
  opens upgrade it exactly once. A journal from before version 22 with trading
  records cannot identify which Character made those trades. Ordinary openers
  refuse to cross that version without changing the file. The operator runs
  `flip journal upgrade --user <account id> --account-hash <RuneLite account hash> --display-name <name>`
  once to supply that mapping; the command then uses the same checked-backup
  upgrade-on-open path. A journal without legacy trading records still upgrades
  on ordinary open.
- **Every merged schema change bumps `SchemaVersion`.** A version's schema is
  never changed in place. A checked-in golden file
  (`internal/journal/testdata/schema_v{N}.sql`, an executable dump of a fresh
  journal under a `-- version: N` header) makes an unbumped change fail a test;
  `go test ./internal/journal -run TestSchemaGolden -update` regenerates it.
- **Steps are Go functions**, kept in an ordered list keyed by the version each
  upgrades from, run on the schema connection. A later step can backfill data or
  rebuild a table, which a plain SQL string cannot. The first step, v13 to v14
  (`upgrade_v14.go`), does both: it rebuilds `ge_offers` to add table-level
  CHECKs and backfills the establishing progress of adopted Offers.
- **A checked backup comes first.** Before any step runs, `VACUUM INTO` writes
  `journal.db.v{old}-pre-v{new}-{UTC timestamp}` next to the journal; it is
  reopened and its `quick_check` and `user_version` verified, and a failure
  aborts without touching the journal. Then every missing step and the new
  `user_version` stamp run in one transaction, so any failure rolls everything
  back. One stderr line names the journal, both versions and the backup;
  stdout is unchanged. Backups are never deleted automatically. A write by
  another process between the backup and the upgrade may be missing from the
  backup; that is accepted, because the backup is a safety net, not an exact
  snapshot.
- **Foreign keys are off during the upgrade transaction**, and
  `PRAGMA foreign_key_check` must show no violations the steps added before it
  commits. That is
  SQLite's documented table-rebuild procedure: with keys on, dropping a parent
  table cascades into its children, and deferring the check does not stop that.
- **Accepted costs.** Except for the mapping-required version 22 case and `data-summary`, every command that opens the journal upgrades it,
  including other read-only research commands: a separate entry point would
  reintroduce the "binary newer than journal" state this design avoids. The
  backup is taken before the transaction, because `VACUUM INTO` cannot run
  inside one, so openers racing on an old journal can each leave a backup
  (only the one that upgraded reports; one whose copy turns out to be at a different version than it
  inspected discards the copy and starts over), and a step that keeps failing leaves
  one more per attempt; an error from a failed upgrade names the backup it
  left. `flip web` opens the journal at startup, so startup pays for an upgrade;
  after rebuilding, run any `flip` command that opens the journal (for example
  `flip accounts list`) before restarting it. If startup opening fails, later
  journal requests retry after a cooldown (5 seconds, doubling to 5 minutes),
  so a failing upgrade is not retried, and re-backed-up, by every request.
  Pruning backups is the operator's job.
- **A journal newer than the binary is still refused**, without changing the
  file, and so is a non-empty journal with no version. A downgrade cannot be
  made safe by a binary that does not know the newer schema.
- **Restart long-lived processes after an upgrade.** A running `flip collect` or
  `flip web` has already passed its version check and can break against the new
  schema. After an upgrade, stop both, rebuild, and restart them. This is
  operating practice, not code.
- **Pruning.** Steps the live journal has passed may be deleted freely, but the
  latest step and the previous version's golden file always stay, because the
  upgrade test builds a journal from that golden file, inserts representative
  rows, opens it so the steps run, and compares structure (through SQLite
  pragmas, not stored SQL text) and rows against a fresh journal. It skips
  while the step list is empty.

`data-summary` is an exception: it reads an archived, self-contained backup immutably
and requires the schema version supported by its binary. Upgrade a working copy
before archiving and hashing it, so the report identifies the exact research input.
