---
status: accepted
---

# Upgrade the journal on open, behind a checked backup

`journal.db` is the irreplaceable operator record. Until now a journal whose
stored `user_version` differed from `SchemaVersion` was refused, and real
upgrades were done by hand with a one-off backup. Schema changes also
sometimes redefined the current version in place, which nothing could detect
once a real journal was already at that version: opening checked
`user_version`, never the schema's shape. This records the smallest mechanism
that holds for one operator and one journal.

- **Upgrade on open, not by an explicit `flip journal migrate` command.** There
  is one operator and one journal, so a separate command adds a step to forget
  and a state ("binary newer than journal") that every other command would still
  have to handle. Opening an older journal upgrades it, once, under the same
  immediate transaction that already creates a fresh schema, so concurrent
  opens upgrade it exactly once, and one of them takes the backup.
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
- **A checked backup comes first, taken under the upgrade's own write lock.**
  Opening an older journal begins the immediate transaction that will run the
  steps; before any step runs, a second connection writes a `VACUUM INTO` copy,
  `journal.db.v{old}-pre-v{new}-{UTC timestamp}`, next to the journal (readers
  proceed under a writer's lock, so the copy is exactly the state the upgrade is
  about to change). The copy is reopened and its `quick_check` and
  `user_version` verified; a failure rolls the transaction back, leaving the
  journal as it was. Then every missing step and the new `user_version` stamp
  commit together, so any failure rolls everything back. One stderr line names
  the journal, both versions and the backup; stdout is unchanged.

  Openers of one old journal are serialized by that lock, so exactly one backs
  it up and the rest find it upgraded; nothing has to reason about two openers
  touching the same backup files. An opener that finds the lock held waits for it
  like any writer -- SQLite's 5-second busy timeout, then up to one more such
  round in `waitOutContention` -- and then fails with a busy error, rather than
  holding a caller (`flip web`'s journal lock, say) for the whole of someone
  else's backup. Writers wait for the lock too while it is held, so stop
  `flip collect` and `flip web` before upgrading, as below.
- **The upgrade runs on its own connection pool with foreign keys off**, and
  `PRAGMA foreign_key_check` must show no violations the steps added before it
  commits. That is SQLite's documented table-rebuild procedure: with keys on,
  dropping a parent table cascades into its children, and deferring the check
  does not stop that. A separate pool, opened without foreign keys and closed
  when initialization ends, means no connection with them off can ever reach
  the pool callers use. The check compares violation counts per child and
  parent table, so a step that repairs one orphan and adds another to the same
  table and parent is the case it cannot see.
- **Backups are bounded by content, never pruned.** `VACUUM INTO` writes the
  same bytes for the same content whatever the WAL's state, so a new copy
  identical to an earlier backup of this same upgrade is removed in favour of
  it. A failing upgrade retried by a supervisor or a cron job therefore leaves
  one backup per distinct journal state, not one per attempt; only the bytes
  decide, with no guess from timestamps (a test pins that determinism). A copy
  whose integrity check could not run (a lock) is neither verified nor damaged,
  so it is removed; one that fails its check, or reports a version other than
  the journal's, is kept as evidence unless it is byte-identical to an earlier
  such copy, in which case that earlier one stands for it. Nothing else is
  deleted automatically.
- **Accepted costs.** Every command that opens the journal upgrades it,
  including read-only research commands: a separate entry point would
  reintroduce the "binary newer than journal" state this design avoids. A
  failed upgrade -- any open that wrote a full copy of the journal and then
  failed, whether in its step, its integrity check or a lock -- is an
  `*UpgradeError` naming the backup it left, if any; a failure before any copy
  was written costs nothing to repeat and stays a plain error. `flip web`
  opens the journal lazily, so its first journal request would pay for an
  upgrade; after rebuilding, run any `flip` command that opens the journal (for
  example `flip accounts list`) before restarting it. It remembers every failed
  open, so a request storm does not repeat it under its journal lock: 5 seconds,
  doubling with each consecutive failed upgrade up to 5 minutes (so a lock that
  clears is noticed within seconds, and a failure that persists is retried every
  few minutes). A failure that is not a failed upgrade costs only the attempt
  and has its own streak, doubling from the same 5 seconds to one minute; the two
  streaks are independent. Both are forgotten 15 minutes after their last
  failure. A lock hit after the journal was copied
  is not retried inside `Open` (that would copy it all again); it surfaces to the
  caller, which backs off as above. An opener that finds another process
  mid-upgrade waits for the lock like any writer (5 seconds) and then fails with
  a busy error; the upgrade itself holds the journal's write lock for the copy and
  its check, so other writers wait too and may fail. That is why the practice
  above is to upgrade with a CLI command while `flip collect` and `flip web` are
  stopped. Each retry still costs
  a full copy and integrity check of the journal before it is found redundant;
  only the disk footprint is bounded. Pruning backups is the operator's job.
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

The e2e harness no longer keeps its own copy of the schema or its version: it
executes the golden file, so a schema change reaches it with no edit there.

The earlier policy -- refuse every version but the current one and never change
the file -- was written down in several places and an agent restored it once.
The package doc of `internal/journal`, `docs/architecture.md` and `CLAUDE.md`
now describe this policy instead.
