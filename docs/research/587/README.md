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

## Cutoff results

All eight blocks pass. Independent counts from the local market copy
agreed with data-summary. The 09:40 UTC timestamp on November 24 splits
the missing interval in t05.

| Block | Collected of 1,728 | Coverage | Longest gap (minutes) | Result |
|---|---:|---:|---:|---|
| t01 | 1,727 | 99.942% | 5 | Pass |
| t02 | 1,728 | 100% | 0 | Pass |
| t03 | 1,720 | 99.537% | 25 | Pass |
| t04 | 1,728 | 100% | 0 | Pass |
| t05 | 1,692 | 97.917% | 95 | Pass |
| t06 | 1,728 | 100% | 0 | Pass |
| t07 | 1,728 | 100% | 0 | Pass |
| t08 | 1,728 | 100% | 0 | Pass |

All 28 dated Offers in the period had posted origin. All nine buys were
linked to accepted 480-minute Decisions with semantics 15 and full windows.
One was passive and eight were unknown. All 19 sells were unlinked.
Sixteen had full windows, all unknown. The remaining three included one
marketable and two unknown. Another 110 buys and 145 sells were undated.

The selected buys span nine item-days and two seven-day blocks. No sells
qualify. Neither side can reach the ten clusters required for either
sampling interval in #589. Market coverage permits the final test.
