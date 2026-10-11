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

- A, Horizon: a prominent total above a full-width chart.
- B, Balance sheet: a dedicated earnings column beside the chart; stacked on phones.
- C, Daily pulse: a compact summary above a chart and selectable daily breakdown.

The floating arrows or Left/Right keys switch variants. Keys are left alone
inside controls. The URL keeps the variant; filters, tab, pagination, and open
Flip stay intact while comparing. Relevant state is logged to the console.

## Agreed direction; visual verdict pending

The user confirmed that overall earnings deserve the most space, desktop and
phone matter equally, and Overview/Flips tabs should separate the chart from
the long list. Both tabs use shared date, item, and outcome filters. Overview
opens first, with profit after tax, completed Flip count, and cumulative profit.
Period comparisons are deferred. One Flip expands inline at a time.

No layout has been selected yet. Keep this code on the throwaway branch until
review; rewrite the selected direction for production rather than merging the
prototype wholesale. The production entry remains outside prototype mode.

## Try

Search `RuNe`, switch tabs, and choose Loss. The total and final chart value
should agree. Clear filters, expand the newest Flip, and inspect its partial
match and unknown holding time. Load more Flips; use Back after opening details.
Explore the chart with pointer or keyboard, or open its exact values table.
The preview-state selector exposes first use, loading, and failed refresh.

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

Validation: lint and production build passed. Browser inspection covered all
variants at 390, 768, and 1440 pixels, filter agreement, negative and zero profit,
chart endpoints, custom/invalid dates, pagination, inline details, Back,
keyboard tabs/chart controls, mock states, and icon loading. No horizontal page
overflow, runtime errors, or API requests were observed. No prototype tests or
production features or backend changes were added.
