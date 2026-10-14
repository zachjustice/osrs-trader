# History read contract

History reads the authenticated, verified Account's counted Portfolio, overrides, and saved IANA timezone in one journal read transaction. Matching uses the complete owned Portfolio before date or item selection, so earlier purchases retain their cost basis. A Flip is one completed sell with positive matched quantity; its exact signed profit is the sum of matched lots' allocated gold after GE tax. Unmatched quantities never enter that total. The response reports incomplete and unknown-time evidence separately.

`GET /api/history` currently accepts no body and only an optional opaque `cursor`. The first page applies seven local calendar dates including today. It returns `start_ms` and `end_ms` as half-open Unix millisecond bounds, `timezone`, `bucket_interval: calendar_day`, `generated_at_ms`, a content-derived `snapshot_id`, exact full-set `summary`, `completeness`, zero-origin cumulative `buckets`, up to 20 grouped `flips`, and `next_cursor`. Every page returns the same full-set summary and buckets and a stable `completed_at desc, sell_uuid asc` page. After an upload, override, timezone change, or day rollover, a cursor returns `409 snapshot_invalidated`; the client discards the page and requests the first page again. Invalid cursor grammar returns 422. The cursor is an implementation token, not a timestamp or a value clients may edit.

The final filter contract reserves these parameters for later slices. They all return 422 today:

| Parameter | Final meaning |
| --- | --- |
| `start_ms`, `end_ms` | Both required together for a custom half-open range of at most 366 local calendar dates; each is a canonical safe Unix millisecond integer, `start_ms < end_ms`. Bounds are echoed after application. |
| `item_id` | Exact positive Grand Exchange item ID; avoids ambiguous names and survives item renames. |
| `query` | Optional case-insensitive item-name search, trimmed and bounded to 100 Unicode code points; it narrows the matched set after exact item selection. |
| `sort`, `direction` | Allowlisted pairs: `completed_at` with `desc` or `asc`, `profit` with `desc` or `asc`, `item_name` with `asc` or `desc`, and `matched_qty` with `desc` or `asc`. A sell UUID remains the last stable tie break. |

Future filters apply to grouped matched completed sells, never to the raw Portfolio. Applied filters, ordering and range join the snapshot identity and cursor. Totals always cover the entire selected set, independently of the page. The frontend retains a caller-bound in-memory view state for the active Account generation; it does not put personal filters in URLs or browser storage.
