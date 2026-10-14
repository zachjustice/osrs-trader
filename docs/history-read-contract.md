# History read contract

History reads the authenticated, verified Account's counted Portfolio, overrides, and saved IANA timezone in one journal read transaction. Matching uses the complete owned Portfolio before date or item selection, so earlier purchases retain their cost basis. A Flip is one completed sell with positive matched quantity; its exact signed profit is the sum of matched lots' allocated gold after GE tax. Unmatched quantities never enter that total. The response reports incomplete and unknown-time evidence separately.

`GET /api/history` accepts no body; its query takes only `sort` with `direction` and an opaque `cursor`. The first page applies seven local calendar dates including today. It returns `start_ms` and `end_ms` as half-open Unix millisecond bounds, `timezone`, `bucket_interval: calendar_day`, `generated_at_ms`, a content-derived `snapshot_id`, exact full-set `summary`, `completeness`, zero-origin cumulative `buckets`, up to 20 grouped `flips`, and `next_cursor`. Every page returns the same full-set summary, buckets and `snapshot_id`, whatever the order. The full selected set is sorted before paging; equal keys fall back to newest completion and then sell UUID, so no row moves between pages. A cursor carries its sort and direction: presenting it with another order returns `422 cursor_mismatch`. After an upload, override, timezone change, or day rollover, a cursor returns `409 snapshot_invalidated`. Either way the client discards its pages and requests the first page again. Invalid cursor grammar returns 422 `invalid_fields`. The cursor is an implementation token, not a timestamp or a value clients may edit.

`sort` and `direction` arrive together and default to `completed_at desc`. Allowlisted columns are `completed_at`, `item_name` (compared without case), `matched_qty`, and `profit`, each `asc` or `desc`.

The final filter contract reserves these parameters for later slices. They all return 422 today:

| Parameter | Final meaning |
| --- | --- |
| `start_ms`, `end_ms` | Both required together for a custom half-open range of at most 366 local calendar dates; each is a canonical safe Unix millisecond integer, `start_ms < end_ms`. Bounds are echoed after application. |
| `item_id` | Exact positive Grand Exchange item ID; avoids ambiguous names and survives item renames. |
| `query` | Optional case-insensitive item-name search, trimmed and bounded to 100 Unicode code points; it narrows the matched set after exact item selection. |

Future filters apply to grouped matched completed sells, never to the raw Portfolio. Applied filters and range join the snapshot identity; ordering joins only the cursor. Totals always cover the entire selected set, independently of the page. The frontend retains a caller-bound in-memory view state (tab, filters, sort, loaded pages, and expanded Flip) for the active Account generation and discards it at retirement; it does not put personal view state in URLs, history entries, or browser storage.
