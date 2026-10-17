# History read contract

History reads the authenticated, verified Account's counted Portfolio, overrides, and saved IANA timezone in one journal read transaction. Matching uses the complete owned Portfolio before date or item selection, so earlier purchases retain their cost basis. A Flip is one completed sell with positive matched quantity; its exact signed profit is the sum of matched lots' allocated gold after GE tax. Unmatched quantities never enter that total. The response reports incomplete and unknown-time evidence separately.

`GET /api/history` accepts no body. Every parameter is optional and may appear once; anything else returns 422 `invalid_fields`.

| Parameter | Meaning |
| --- | --- |
| `range` | `24h`, `7d` (default), `30d`, `all`, or `custom`. |
| `start_date`, `end_date` | Required together with, and only with, `range=custom`: inclusive local `YYYY-MM-DD` dates from 1970, at most 366 dates. |
| `item_id` | Exact positive Grand Exchange item ID; avoids ambiguous names and survives item renames. |
| `query` | Case-insensitive partial item name, trimmed, 1–100 Unicode code points. It narrows the set after exact item selection. |
| `sort`, `direction` | Sent together; default `completed_at desc`. Allowlisted columns are `completed_at`, `item_name` (compared without case), `matched_qty`, and `profit`, each `asc` or `desc`. |
| `cursor` | Opaque `next_cursor`, sent with the selection, sort, and direction that produced it. |

The server resolves every range at the read instant in the Account's zone, never the server's or browser's, so a calendar day means the same thing across the site and a client clock never decides one. `24h` is the trailing 24 hours ending at the read. `7d` and `30d` are that many calendar dates including today. `custom` runs from the first instant of `start_date` to the first instant after `end_date`, which handles 23- and 25-hour days and zones that skip midnight. `all` has no lower bound (`start_ms` is null) and ends at the read. Every bound is a half-open Unix millisecond interval `[start_ms, end_ms)`.

The response echoes `filters`, the applied `start_ms`/`end_ms`, `timezone`, `sort` and `direction`, `generated_at_ms` (the read instant), a content-derived `snapshot_id`, exact full-set `summary` and `completeness`, `items`, `buckets`, up to 20 grouped `flips`, and `next_cursor`. `items` lists every item with a completed Flip, named as most recently recorded, independent of filters, so item search only ever offers the caller's own history. Completeness counts only evidence for the selected items.

`buckets` are contiguous half-open intervals covering the selection; each carries its own `profit` and the `cumulative_profit` from zero through its end, so the chart starts at zero and its final value equals `summary.profit`, losses included. `bucket_interval` is `hour` for `24h`. Calendar ranges use `calendar_day` up to 92 dates, then `calendar_week` (Monday-start) up to 731, `calendar_month` up to 3653, and `calendar_year` beyond, keeping long All-time charts near a hundred points without discarding activity. Without a lower bound the first bucket opens at the start of the interval containing the first selected Flip. A date the zone skipped has no bucket.

The full selected set is sorted before paging; equal keys fall back to newest completion and then sell UUID, so no row moves between pages. Every page returns the same full-set summary, items, buckets and `snapshot_id`, whatever the order. A cursor keeps its first page's read instant, so later pages of a relative range never drift; Refresh, which omits the cursor, resolves the range again. The snapshot identity covers the Account, Character, Portfolio, overrides, timezone, selection and applied bounds; ordering joins only the cursor. A cursor presented with another sort or direction returns `422 cursor_mismatch`. A cursor presented for another Character returns `422 cursor_mismatch`, even when both Portfolios are empty. A cursor sent after an upload, override or timezone change, or with a different selection, returns `409 snapshot_invalidated`. Either way the client discards its pages and requests the first page again. Invalid or altered cursors return 422 `invalid_fields`. The cursor is an implementation token, not a timestamp or a value clients may edit.

Totals always cover the entire selected set, independently of the page. The frontend retains a caller-bound in-memory view state (tab, filters, sort, loaded pages, and expanded Flip) for the active Account generation and discards it at retirement; it does not put personal view state in URLs, history entries, or browser storage.
