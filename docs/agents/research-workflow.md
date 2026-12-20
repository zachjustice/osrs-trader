# Research workflow

Use `ticket-afk.sh` to investigate journal and market data in offline workers.
The maintainer stages the inputs and approves the findings before publication.

## Write the spec and tickets

- State the research question, evidence needed and how to interpret results.
- Use the [issue tracker guide](issue-tracker.md) for sub-issues and dependency
  edges. Include prerequisite findings in the child issue or approved discussion.
- Give each research child an objective, checkable acceptance criteria and a
  `## Data` section with required snapshots, date ranges, filters and absolute
  worker paths (see below). Ask for aggregate findings, methods and evidence gaps
  in the issue comment. Worker files are temporary.
- Label research children `research` and add `ready-for-agent` when inputs are
  staged or a prerequisite covers staging. Use `ready-for-human` for work
  requiring production access or private findings. Reserve `ready-for-agent` for executable children.
- Put code changes and subsequent staged-data validation in separate tickets.
  Stage any files produced by a prerequisite for the consuming child.
- In the handoff, list the epic, children and outstanding input preparation.

## Export research data

Reuse the local pseudonymized extract if it covers the required dates. To
refresh it, run from the driver checkout in Bash using the production admin
SSH alias (`flipprod`). The backup identity is for disaster recovery.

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

After a successful transfer, check for known emails and Character names.
Each search must exit 1 (no match).

```bash
IFS= read -rsp 'Known email or Character name? ' known_value
printf '\n'
grep -aiFq -- "$known_value" "$stage/"*
```

```bash
mv "$stage/research-journal.db" "$stage/research-journal.db.manifest.json" data/
rmdir "$stage"
```

## Stage ticket inputs

Stage inputs for each research issue in the checkout running `ticket-afk.sh`
before starting or resuming the driver. For journal data:

```bash
umask 077
ticket=123  # Replace with the research issue number.
dest=".scratch/agent-data/ticket-$ticket"
mkdir -p "$dest"
gzip -c data/research-journal.db > "$dest/research-journal.db.gz"
cp data/research-journal.db.manifest.json "$dest/"
```

The driver copies all regular files in the staging directory to
`/tmp/task/data/`. Stage only the required inputs. Use the same export for
comparisons and keep staged files stable through publication.

List these paths in the ticket's `## Data` section when using the journal:

- `/tmp/task/data/research-journal.db.gz`
- `/tmp/task/data/research-journal.db.manifest.json`

In the worker, create a writable copy:

```bash
mkdir -p .scratch
gzip -dc /tmp/task/data/research-journal.db.gz > .scratch/research-journal.db
```

Set `journal_path` to the scratch copy (opening a journal may upgrade it,
[ADR 0011](../adr/0011-upgrade-journal-on-open.md)). For personal CLI commands,
select `--user` from the manifest's `accounts` using the ticket's selection
rule. Pseudonyms change on refresh.

Stage market snapshots and their manifests in the same way, listing the
actual worker paths. Unpack compressed inputs into `.scratch/` and set
`db_path` to the working market file. The transfer limit is 128 MiB, including
staged files, the Git bundle, task metadata and archive overhead. Use a smaller snapshot with
sufficient coverage or a supervised session if the inputs exceed the limit.

## Run research and publish findings

1. Run `./ticket-afk.sh --check` for setup and `./ticket-afk.sh EPIC --dry-run`
   to preview eligible children. Check staged files separately. The preview
   may show `implement` for research children, but execution uses the label.
2. Run `./ticket-afk.sh EPIC`. The worker writes `.scratch/research-comment.md`.
   The driver waits for publication approval while independent children proceed.
3. Open the `research-*.json` preview linked in `.scratch/afk-logs/ticket-N.log`.
   Check the issue, findings and suitability for GitHub publication. Append the
   preview's digest to `.scratch/approved-agent-outputs`, one per line. Rerun
   from the same checkout with the same epic and options. The driver posts the
   report and closes the issue. Review and approve a new preview if inputs or
   findings change.

For missing inputs, compare the ticket's worker paths with the staged files.
If the driver hands a ticket back, fix the blocker and follow the requeue
instructions in `./ticket-afk.sh --help`.
