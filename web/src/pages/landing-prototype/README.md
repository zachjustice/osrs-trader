# Throwaway landing prototype

Question: which mobile landing layout makes potential flips compelling enough
that a visitor wants the RuneLite Plugin?

Run from the repository root:

```sh
npm --prefix web run prototype
```

Open http://127.0.0.1:5173/ (defaults to the chosen variant C). Use the floating arrows or keyboard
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
Verdict: the user selected C, “One good flip,” on 2026-10-08.
The chosen direction presents one opportunity with its potential profit,
buy price, sell price and quantity, plus an item picker. The user did not
specify a reason for the selection. C is now the default preview.
No implementation issue was supplied. Keep the three variants on this branch
as the primary source; rewrite C when implementing the production landing page.

Validation: production build and oxlint passed. Browser checks covered all
three variants at 390, 768 and 1440 pixels, image loading, overflow, breakdowns,
URL switching, keyboard switching and item selection. No runtime errors.

C refinement: each opportunity includes thirteen hourly mock buy/sell points
covering the last twelve hours. Teal dashed buy and gold solid sell lines share
one price axis; pointer movement or the labeled slider exposes exact values.
The latest points match the displayed offer prices. The chart sits beside the
offer on wide screens and below it on mobile.

Slides advance every seven seconds with a 650 ms fade/translation and a progress
line. Mouse hover, keyboard focus, a hidden tab, or the Pause control suspends
rotation. Reduced-motion preference disables automatic rotation and animation.
The item picker remains available. These refinements await user review.
