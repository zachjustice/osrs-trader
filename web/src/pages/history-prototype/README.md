# Throwaway History prototype

Question: which earnings-first layout makes realized results easiest to review
on desktop and phone, while keeping completed Flip investigation one tab away?

Capture branch: `ticket/230`. Implementation context:
[issue #230](https://github.com/zachjustice/osrs-trader/issues/230).
Visual source: approved landing variant C at `babf90e3fd07e2b57362e469712826a4ea461fe0`.
Built from `0fa0bbf`, which includes the existing History timezone work.

## Run

From the worktree root, install dependencies once with `npm ci --prefix web`.
Then start with:

```sh
npm --prefix web run prototype
```

Open the printed URL at `/history?variant=A`. No backend, login, database, or
credentials are needed. Add `-- --port 5180` if the default port is occupied.

- A, Horizon (selected): a full-width chart with a compact profit summary.
- B, Balance sheet: a dedicated earnings column beside the chart; stacked on phones.
- C, Daily pulse: a compact summary above a chart and selectable daily breakdown.

Choose Compare layouts in the prototype footer (or add `&compare=1`) to show
the floating switcher. Its arrows or Left/Right keys switch variants; keys are
left alone inside controls. The URL keeps the variant; filters, tab, sort,
pagination, and open Flip stay intact while comparing. Relevant state is logged
to the console. Comparison controls are hidden in the default review view so
they do not cover the chart.

## Selected direction: Horizon

The user selected Horizon and identified the graph and completed Flip table as
the main content. Desktop and phone matter equally. The hierarchy is page
heading and refresh, Overview/Flips tabs, date and item filters, then content.
The profit total and count support the chart in a compact heading. One Flip
expands inline at a time; plain labels explain buy cost, sale total, tax, and
profit. Period comparisons remain deferred.

Date and item filters persist across tabs. Outcome filtering is removed;
sorting by Profit reveals winners and losses without changing the earnings
total. All four table columns sort the full filtered set before pagination.
Mobile provides the same sorting choices. Exact chart values are available by
pointer, touch, keyboard arrows/Home/End, and an offscreen screen-reader table,
without a visible values disclosure or separate scrubber.

These choices deliberately refine issue #230's outcome-filter and visible
chart-values requirements based on direct user feedback. The issue has not
been edited or the branch published. [USABILITY.md](USABILITY.md) records the
primary-source guidance informing the refinements. Keep this code on the
throwaway branch; rewrite the selected direction for production rather than
merging it wholesale. The production entry remains outside prototype mode.

## Try

Search `RuNe` and switch tabs; the total and final chart value should agree.
Sort Profit twice to inspect the largest gains and losses, then restore newest
Completed first. Expand the newest Flip to see partial buy-cost evidence and an
unknown holding time. Load more Flips; use Back after opening details. Explore
the chart with pointer, touch, or keyboard. The footer's preview selector
exposes first use, loading, and failed refresh.

The 108 synthetic completed sells are frozen at Oct 10, 2026, noon in
America/New_York. Daily losses are intentional so the chart can be judged when
earnings fall. Tax, buy cost, gross proceeds, net proceeds, and profit share the
same mock records. This is a usability fixture, not a production matching model.
Custom ranges end no later than the frozen snapshot. The mock refresh only
updates browser receipt time; it does not simulate Plugin uploads.

State lives in memory and browser session history, with no local storage or
personal APIs. Account is an inactive shell label. RuneLite cache item icons
are embedded locally in `icons.js`; DM Sans and Space Grotesk load from Google
Fonts with sans-serif fallbacks. Polling lets Vite notice edits through macOS
temporary-directory paths.

Validation: lint and production build passed. Browser inspection covers Horizon
at 390, 768, and 1440 pixels, filter agreement, ascending/descending sorting,
chart endpoints and keyboard controls, partial records, and plain detail labels.
The refinement also checks touch inspection, all four sort choices, pagination,
Back restoring details, and optional comparison. Automated axe scans reported
no violations in Overview or expanded Flips; this is not a full accessibility
audit. The original checks covered custom/invalid dates, mock states, and icon
loading. No horizontal page overflow or runtime errors were observed. No
prototype tests, production features, or backend changes were added.
