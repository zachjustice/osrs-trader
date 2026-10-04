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
- **A checked backup comes first, and openers take turns.** Opening an older
  journal first takes an exclusive advisory file lock on a sibling file,
  `journal.db.upgrade-lock` (an empty 0600 file, created the first time an older
  journal is opened and left in place; the kernel releases the lock when its
  holder exits, so it can never go stale). Under it, `VACUUM INTO` writes
  `journal.db.v{old}-pre-v{new}-{UTC timestamp}` next to the journal, outside
  any SQLite lock, so writers are never blocked by the copy. The copy is
  reopened and its `quick_check` and `user_version` verified; a failure aborts
  without touching the journal. Then every missing step and the new
  `user_version` stamp run in one immediate transaction, so any failure rolls
  everything back. One stderr line names the journal, both versions and the
  backup; stdout is unchanged. A copy is written under a `.partial` name and only
  renamed to its backup name once complete, so a crash mid-copy leaves nothing
  that looks like a backup, and the next attempt to upgrade removes a stranded `.partial` once it has gone quiet for an
  hour -- a copy still being written is modified continuously -- whether or not it
  holds the lock, so a filesystem without locks does not accumulate full-size
  copies of a journal that holds password hashes. Because openers of one old journal take turns,
  exactly one backs it up and the rest find it upgraded -- nothing has to reason
  about two openers touching the same backup files. A waiter polls for the lock
  for up to 30 seconds by default -- long enough that the usual outcome is finding
  the journal upgraded and carrying on, which is the right trade for a one-shot
  command -- and then fails with "another process is upgrading". A long-lived
  caller that wants to fail sooner asks for less (`journal.Options.UpgradeLockWait`):
  `flip web` waits 5 seconds. Its lazy open also runs outside the lock every
  journal-backed request takes briefly: the first request starts the open -- including
  any backup and upgrade -- on its own goroutine, so it is not tied to that request's context, and every request waits for it, sharing its result, for up
  to 10 seconds before failing with "try again shortly" (answered 503 with a Retry-After, not 500, whichever handler asked), so an ordinary open is
  simply waited for and a long upgrade does not pile requests up behind it. A write by another process between the copy and the upgrade transaction may be
  missing from the backup; that is accepted, because the backup is a safety net,
  not an exact snapshot. The lock is `flock` on Unix and `LockFileEx` on Windows
  (the latter is built for Windows but has not been run on one). Where a file lock
  cannot be had -- another platform, a filesystem that rejects it (some NFS and
  FUSE mounts; an `ENOLCK` answer is retried for a second first, since a full kernel lock table also gives it), a directory the lock file cannot be created in -- the upgrade goes
  ahead without it instead of refusing, saying so on stderr. That is safe because correctness never
  rested on the lock: SQLite's write lock still lets exactly one opener run the
  steps and the rest find the journal upgraded, a copy another upgrader
  invalidated is discarded and retaken, and the dedupe keeps the first of any set
  of identical copies. What the lock buys is that openers do not duplicate each
  other's backups; without it they occasionally can. An opener that inspected an empty file and so took no backup
  starts over, with the lock and a backup, if another process creates the schema
  at an older version before it gets to initialize.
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
  deleted automatically except such stranded `.partial` files, which were never
  backups.
- **Accepted costs.** Every command that opens the journal upgrades it,
  including read-only research commands: a separate entry point would
  reintroduce the "binary newer than journal" state this design avoids. A
  failed upgrade -- any open that read the journal to copy it and then failed,
  whether in its step, its integrity check or a lock -- is an `*UpgradeError`
  naming the backup it left, if any; a failure before any copy was made (the
  upgrade lock held by someone else, say) costs nothing to repeat and stays a
  plain error. `flip web` opens the journal lazily, so one request on its first
  use would do the upgrade while the others wait, then get "try again shortly"; run any
  `flip` command that opens the journal (for example `flip accounts list`) after
  rebuilding and before starting it, so no request ever does. It remembers every
  failed open, so a request storm does not repeat it: 5 seconds, doubling with each consecutive failure (so a lock that clears is
  noticed within seconds, and a failure that persists is retried every few
  minutes); one streak counts
  consecutive failures of either kind, and what differs is the ceiling: a failed
  upgrade or a panic climbs to 5 minutes, any other failure to one minute, and a streak keeps the highest ceiling any of its failures asked for. A lock timeout
  (another process is upgrading) is outside the streak: it costs nothing to repeat, so it
  is remembered for 5 seconds and no longer. The
  streak is forgotten 15 minutes after the last failure. Requests waiting on
  another request's open also stop waiting when their own context ends. Each retry of a failing upgrade still costs a full copy and integrity
  check of the journal before it is found redundant; only the disk footprint is
  bounded. Pruning backups is the operator's job.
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
