# Test coverage for #521

Issue #587 checks the eight UTC blocks in #582 §4. Keep the complete backups
and all working copies in the private, ignored archive. Only aggregate counts
belong in shared reports.

## Reproduce

From the repository root, with the Account ID from #587 in
`FLIP_REPORT_USER`, run the archived procedure with a fresh output path.

```sh
archive=data/research-521/test-set
(cd "$archive/originals" && shasum -a 256 -c ../source.sha256)
"$archive/report.sh" "$archive/check"
diff -ru "$archive/reports" "$archive/check"
```

The archive holds these scripts beside `originals/{market,journal}.db`.
The source revision is `dba8c22f10ef8f7cb11cb6ff4d57449830a05dcc`.
The script builds unmodified flip first. It adds the Go snippets only to a
temporary clone to reuse calibration's internal functions. Both readers use
SQLite backups in a private temporary directory. The data-summary JSON passes
through a pipe so only block coverage is saved from it.

## Selection

- Count the 1,728 five-minute timestamps per half-open six-day block.
  Include missing edges and both ends of each data-summary gap. Each missing
  timestamp contributes five minutes. All blocks must reach 97.5% with no
  gap over 360 minutes. Compare before rounding.
- Count Offers across the Account's Characters by posting time from
  2026-10-26T00:00Z inclusive to 2026-12-13T00:00Z exclusive. Undated
  counts cover the whole snapshot and stay outside period totals.
  Use the earliest linked accepted Decision per Offer and the execution
  classification from calibration's trusted timing evidence and Offer
  record. Unlinked rows have no semantics or tier. A full window ends
  at or before the cutoff, including a posting at 2026-12-12T20:00Z.
- For potential clusters, select posted origin, linked tier 480, all
  semantics and execution statuses, and a full four-hour window. Pool by
  side across Characters. Use the linked Exposure time for UTC item-days
  and seven-day blocks anchored at the Unix epoch. These counts precede
  outcome exclusions. Only market coverage gates #589.
