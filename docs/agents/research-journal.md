# Research journal

The driver copies staged files into an offline worker. The operator prepares
and stages the data before running the epic. Use the pseudonymized production
journal extract and approved market snapshots as inputs.

## Refresh on the driver machine

Reuse a local extract if it covers the ticket's time range. To refresh it,
run from the driver checkout in Bash using the production admin SSH login
(`flipprod` below). Reserve the backup identity for disaster recovery.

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

## Stage inputs for a child

Run from the checkout containing the `ticket-afk.sh` you will invoke. Keep
the source pair in that checkout's gitignored `data/`. Once the child has an
issue number, stage the pair for that number before starting or resuming
the driver.

```bash
umask 077
ticket=123  # Replace with the research issue number.
dest=".scratch/agent-data/ticket-$ticket"
mkdir -p "$dest"
gzip -c data/research-journal.db > "$dest/research-journal.db.gz"
cp data/research-journal.db.manifest.json "$dest/"
```

Use regular files directly in the child's staging directory. It becomes
`/tmp/task/data/` in the worker. Stage only the listed inputs, since the
driver sends every file in the directory. Use the same approved export for
children that compare results. Keep each child's staged files stable through
publication approval.

In the issue's `## Data` section, give these worker paths for the journal.
Include the required time range and selection rules for the investigation.

| Input | Worker path |
| --- | --- |
| Pseudonymized journal | `/tmp/task/data/research-journal.db.gz` |
| Matching manifest | `/tmp/task/data/research-journal.db.manifest.json` |

Tell the worker to create `.scratch/` and run
`gzip -dc /tmp/task/data/research-journal.db.gz > .scratch/research-journal.db`.
Point the CLI's `journal_path` at the writable scratch copy because opening a
journal can upgrade it ([ADR 0011](../adr/0011-upgrade-journal-on-open.md)).
For personal CLI commands, select `--user` from the manifest's `accounts`
using the ticket's selection rule. Pseudonyms change on refresh.

If the child needs market data, stage the approved snapshot and any required
manifest in the same directory. List their actual names under `/tmp/task/data/`
in `## Data`. Unpack compressed inputs into `.scratch/` and point `db_path`
at the working market file. The complete transfer (staged files, Git bundle
and task metadata, with tar overhead) must fit within 128 MiB. If the inputs
exceed the limit, stage a smaller snapshot that preserves the required coverage
or use a supervised session with explicit access to the approved files.

## Run and publish

1. Run `./ticket-afk.sh --check` for initial setup. Use
   `./ticket-afk.sh EPIC --dry-run` to preview eligible children. The preview
   checks ticket selection and can show `implement` for a research child. The
   actual run uses the `research` label. Check staged files separately.
2. Run `./ticket-afk.sh EPIC`. The worker writes the proposed issue comment
   to `.scratch/research-comment.md` in its checkout. The driver pauses
   that ticket at the publication gate while independent children can proceed.
3. Open the `research-*.json` preview linked in `.scratch/afk-logs/ticket-N.log`.
   Verify the issue and report, including that the findings are safe to post
   on GitHub. Append the preview's `digest` on its own line to
   `.scratch/approved-agent-outputs` in the driver checkout. Rerun from the
   same checkout with the same epic and options. The driver posts the
   approved comment and closes the child. If the task or result changes,
   inspect and approve the new preview.

If a child reports missing inputs, check its `## Data` paths against the
staged filenames. For a ticket handed back to the operator, use the requeue
instructions in `./ticket-afk.sh --help` after fixing the blocker.
