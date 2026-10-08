# Throwaway landing prototype

Question: which mobile landing layout makes potential flips compelling enough
that a visitor wants the RuneLite Plugin?

Run from the repository root:

```sh
npm --prefix web run prototype
```

Open http://127.0.0.1:5173/?variant=A. Use the floating arrows or keyboard
left/right arrows to cycle designs. URL variants survive reloads.

- A: dark exchange board with expandable opportunity cards.
- B: warm merchant's notebook with an expandable compact watchlist.
- C: one opportunity in focus with an item picker.

The prototype replaces the root render only in Vite's development prototype
mode. Normal development and production use the existing app. All offer data
and trends are hardcoded. The illustrative calculation subtracts 2% tax,
rounded down per unit. No API requests, account actions, or persistence.
Variant and interaction state are logged to the browser console.

Brief: docs/design/web-redesign.md, with the user's explicit override to lead
with mock opportunities instead of real Plugin footage. Installation and
membership terms remain undecided, so their sections describe availability.
Item images are bundled from static.runelite.net/cache/item/icon/ (2440,
11133, 12934, 560); Google Fonts provide DM Sans and Space Grotesk with fallbacks.

Capture branch: prototype/landing-opportunities.
Verdict: pending user review; no production design decision has been validated.
No implementation issue was supplied. Keep this branch as the primary source
when choosing or combining variants; rewrite the chosen design for production.

Validation: production build and oxlint passed. Browser checks covered all
three variants at 390, 768 and 1440 pixels, image loading, overflow, breakdowns,
URL switching, keyboard switching and item selection. No runtime errors.
