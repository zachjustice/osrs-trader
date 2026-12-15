# Research journal

Refresh the production extract when a research ticket needs newer trading
history. Keep the pair in the gitignored `data/` of the checkout that runs
`ticket-afk.sh`.

## Refresh on the driver machine

Use the production admin SSH login (`flipprod` below). Reserve the backup
identity for disaster recovery. Run from the driver checkout in Bash.

```bash
umask 077
mkdir -p data
stage=$(mktemp -d data/.research-refresh.XXXXXX)
(set -o pipefail
 ssh -T flipprod 'bash -se' <<'REMOTE' | tar -xf - -C "$stage"
cd /var/lib/flip
dir=$(runuser -u flip -- mktemp -d /tmp/flip-research.XXXXXX)
trap 'rm -f "$dir/research-journal.db" "$dir/research-journal.db.manifest.json"; rmdir "$dir"' EXIT
runuser -u flip -- /opt/flip/bin/flip journal export-research --out "$dir/research-journal.db" >&2
tar -cf - -C "$dir" research-journal.db research-journal.db.manifest.json
REMOTE
)
```

After a successful transfer, repeat this spot-check for familiar emails and
Character names. Proceed only if every search exits 1 (no match).

```bash
IFS= read -rsp 'Known email or Character name? ' known_value
printf '\n'
grep -aiFq -- "$known_value" "$stage/"*
```

```bash
mv "$stage/research-journal.db" "$stage/research-journal.db.manifest.json" data/
rmdir "$stage"
```

## Give a research ticket access

A fresh worktree checks out tracked files. For `ticket-afk.sh`, stage the
compressed database and manifest in the driver's per-ticket directory.

```bash
umask 077
ticket=123  # Replace with the research issue number.
dest=".scratch/agent-data/ticket-$ticket"
mkdir -p "$dest"
gzip -c data/research-journal.db > "$dest/research-journal.db.gz"
cp data/research-journal.db.manifest.json "$dest/"
```

In `## Data`, list `/tmp/task/data/research-journal.db.gz` and
`/tmp/task/data/research-journal.db.manifest.json`. Have the worker run
`gzip -dc /tmp/task/data/research-journal.db.gz > .scratch/research-journal.db`.
The input, including the Git bundle, must fit within 128 MiB.

For a Codex session you start yourself, copy the pair into that worktree's
gitignored `data/` and give Codex the paths it can read. If you launch your own
container, pass those two files explicitly.

For personal CLI commands, set `journal_path` to a scratch copy and pick
`--user` from the manifest's `accounts`. The IDs change on every refresh.
