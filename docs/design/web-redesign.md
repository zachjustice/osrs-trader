# flip web: design proposal for review

Design around three visits: **discover the Plugin, check completed trades, manage an account**. The primary pages are Home, History and Account. Pricing and installation live on Home. A signed-in member sees only History and Account in the main navigation. Authentication and Plugin authorization remain focused utility flows.

This is a proposal, not an implementation. No application source, API, schema or contract fixture has been changed. The existing frontend and binary were rebuilt for the audit.

## 1. Player scenarios, written before opening web/src

| ID | Moment | What success looks like |
|---|---|---|
| S1 | A player follows a Reddit link and wonders whether the Plugin is worth installing. | They see a real RuneLite interaction, understand the benefit and find installation instructions without signing in. |
| S2 | A player who has tried the Plugin wants to understand membership. | They can see the price, what payment unlocks, renewal terms and cancellation before checkout. |
| S3 | A member finishes a session and checks this week's results. | They immediately see profit after tax and how it changed over time. |
| S4 | A member investigates an item or a losing trade. | They find the completed trade, its buy cost, sale proceeds and tax without learning the storage model. |
| S5 | A member changes credentials, manages payment or disconnects an old device. | They complete that action in Account, with its consequences clear. |

A control must help one of these moments. Recommendations, budget, free slots, trading preferences and live quote research belong in RuneLite.

## 2. Principles and evidence

A companion site should organize information around a visitor's task. Main navigation describes destinations they recognize; advanced detail appears when requested. That follows established usability guidance on matching the user's language, recognition and progressive disclosure. It does not prescribe a particular number of cards, pages or charts. [Nielsen Norman Group: usability heuristics](https://www.nngroup.com/articles/ten-usability-heuristics/), [progressive disclosure](https://www.nngroup.com/articles/progressive-disclosure/).

Applied here:

- **S1–S2: make the next step obvious.** Show the real Plugin before asking for an account. One primary installation action, a visible pricing link, and price/renewal information before any purchase.
- **S3–S4: put the answer before the explanation.** Profit, range and chart appear before trade detail. Every filter affects the same set of trades.
- **S5: make occasional tasks easy to find.** Email, password, billing and devices sit together. Expand only the form the member chooses.
- **S3–S5: preserve trust.** Failed requests never become zero profit. A successful browser refresh is not evidence of a recent Plugin upload. Unknown timings remain unknown.
- **All: accessible, responsive basics are part of the design.** Keyboard controls, visible focus, readable contrast, labeled fields and useful errors. Profit uses signs and text as well as color. Provide chart values in an accessible table, with a short text description. [W3C: complex images](https://www.w3.org/WAI/tutorials/images/complex/).

Use WCAG 2.2 AA as the implementation target and test the actual flows. A compact page is useful only if someone can still read and operate it.

## 3. What the reference teaches

I inspected the rendered [Flipping Copilot homepage](https://flippingcopilot.com/) and [How it works / pricing page](https://flippingcopilot.com/how-it-works) in Chrome at desktop and mobile sizes. The SPA's scrolling container required separate section screenshots.

**Homepage observations and interpretation.** The first viewport identifies OSRS, states the offer, shows a market chart and provides signup plus a secondary price-browsing action. Short reassurance near signup reduces uncertainty. Further down, actual product captures show RuneLite and profit tracking. Aggregate usage/profit/success claims appear together near another signup action. Those are the competitor's claims, not independently verified evidence. The useful lesson is the sequence: explain, demonstrate, establish credibility, then ask for action. I would bring our RuneLite demonstration earlier and omit price browsing because it does not serve this site's jobs.

**Page count and pricing.** The public header links to three content destinations beyond Home—How it works, Contact and Browse items—plus login/signup. This is an observed navigation count, not a complete private sitemap. Pricing shares How it works; `/pricing` and `/premium` returned not-found views. That page takes a visitor from installation to use to upgrade, then presents two plans. Premium showed USD 6.99/month for one simultaneous account, with account-count and currency controls. Stating the billing unit makes the purchase understandable. We should borrow that clarity, not its price, free tier or entitlements.

**Stats evidence is limited.** I have no authenticated reference account. `/stats` and `/history` returned not-found views, which does not establish where its private pages live. Its [public profit screenshot](https://flippingcopilot.com/profitTrackingScreenshot.webp) shows two local controls—time range and account—and cumulative profit above daily profit/loss. It also shows seven navigation tabs; it is not evidence of a three-page private app. The useful local pattern is that the graph dominates and controls stay small. I cannot confirm live filtering, mobile behavior or current private navigation from that image. Public-only reference research is the agreed scope; these limits keep the comparison precise.

Evidence: [homepage](web-redesign-audit/reference-home.png), [product/proof section](web-redesign-audit/reference-profit.png), [pricing](web-redesign-audit/reference-pricing-section.png), [public profit screenshot](web-redesign-audit/reference-profit-detail.webp), [mobile](web-redesign-audit/reference-mobile.png).

## 4. Existing app audit

Ran the documented production path with `GOCACHE=/tmp/flip-go-build-cache go run ./tools/qa -json -addr 127.0.0.1:0 -build-web` from `e2e`. Chrome visited all 17 registered UI routes. Registered and verified a disposable account through the real mail-capture flow, signed in, inspected a valid Plugin authorization request, approved/exchanged it and uploaded 24 synthetic offers through the Plugin API (24 accepted, zero unresolved). Inspected both empty and populated history, expanded lots, a seven-day/item filter, and populated devices/sessions. Mobile captures cover Home/workspace, Account and History. No personal database was used.

This was a design audit, not a complete regression test. Valid verification and authorization were exercised; recovery and email-confirmation pages were also inspected in their missing-token states. Their full success paths must be preserved and tested during implementation.

[All screenshots](web-redesign-audit/README.md). Particularly useful: [anonymous homepage](web-redesign-audit/local-home-anonymous.png), [workspace](web-redesign-audit/local-workspace.png), [populated history](web-redesign-audit/local-populated-history.png), [filtered history](web-redesign-audit/local-history-filtered.png), [Account](web-redesign-audit/local-account.png), [mobile history](web-redesign-audit/local-mobile-history-populated.png).

The anonymous homepage redirects to sign-in. It provides no product demonstration or reason to install. The signed-in masthead has six destinations. History's first roughly 750 desktop pixels are navigation, introduction, refresh explanation and filters; completed trade rows are much farther down. An empty account still sees four separate data sections. Account spends much of a viewport on a title, three facts and links to more pages.

### Page decisions

| Current page | Decision | Reason |
|---|---|---|
| `/` trading workspace | Move to Plugin; replace with public landing | S1 needs evidence and installation, not a trading form behind login. |
| `/history` | Keep, redesign | S3–S4 are its entire purpose; combine results into one coherent view. |
| `/settings` | Move trading controls to Plugin; delete page | None of S1–S5 requires configuring a trading session here. |
| `/account` | Keep, expand into actual management | S2/S5 need actions here, not an index of destinations. |
| `/account/email` | Merge into Account | S5 can change an address in place. |
| `/account/password` | Merge into Account | S5 can change a password in place. |
| `/account/profile` | Merge into a small Account row | S5 can recognize/change the name used during Plugin connection; no dedicated profile page. |
| `/account/sessions` | Merge into Account security | S5 should not need a second security destination. |
| `/account/devices` | Merge into Account devices | S5 needs recognizable installations and disconnect controls together. |
| `/login` | Keep | S3/S5 need quick return; default destination becomes History. |
| `/register` | Keep | S1/S2 need one account shared with the Plugin; retain required fields until backend contracts change. |
| `/authorize` | Keep as focused utility | S1/S5 must deliberately approve or deny a real Plugin connection. |
| `/verify-email` | Keep | S1/S5 need to finish verification and resume the originating flow. |
| `/change-email/confirm` | Keep | S5 must confirm the new address before it replaces the current one. |
| `/forgot-password` | Keep | S5 needs a recovery entry point. |
| `/reset-password` | Keep | S5 needs the emailed reset action and clear expiry handling. |
| `/reactivate` | Delete standalone placeholder; redirect to login with explanation | S5 gains nothing from a page whose sole content is that reactivation is unavailable. Do not imply recovery can reactivate an account. |

### Major element decisions

| Existing element | Decision | Scenario-based reason |
|---|---|---|
| Six-link account navigation | Merge to History / Account | S3 and S5 are the recurring destinations. |
| Email and display name repeated in every header | Merge into Account/menu identity | S5 needs identity; S3 needs room for results. |
| “Operator console”, “Verified trading access”, oversized introductions | Delete | These explain implementation/status rather than the player's task. |
| Spendable gold, free slots, holding/skip IDs, horizon | Move to Plugin | These decisions happen during play, outside the five web visits. |
| Recommendation cards, expected-profit/score facts, accept/skip controls, retry/run metadata | Move to Plugin | They manage offers, not past results. |
| Quote form, live prices, capacity/rejection diagnostics | Move to Plugin | Live item research belongs next to the GE. |
| Trading horizon, members toggle, blacklist, min profit/margin settings | Move to Plugin | These configure suggestions during play. |
| Theme/timezone settings page controls | Delete settings UI | Use system appearance and clearly labeled browser timezone for S3; custom dates follow that timezone. No full preferences editor. |
| Preference version, saved timestamps, conflict comparison table | Delete from web UI | Removing that editor removes the reason to expose its protocol. |
| History range presets | Keep; add 24h and explicit Custom | S3 chooses a period quickly. |
| Always-visible From/To and separate Apply range | Merge into Custom popover | S3 uses presets most often; S4 can open exact dates. |
| Exact-name item field and separate Apply item | Replace with name search/typeahead | S4 remembers an item name, not exact capitalization or an ID. |
| Item filter affecting only Flip Log; raw ledger ignoring all filters | Delete inconsistent behavior | S4 expects the visible result set to match their selection. |
| Daily/cumulative toggle and three cashflow series toggles | Merge into one profit-over-time chart | S3 needs flipping profit; cashflow mixes in unrelated buying and selling. |
| Unrecognized income/spend totals, including zero values | Delete as headline UI | S3 did not ask for cashflow accounting; relevant missing-data issues belong in trade details. |
| Repeated total profit in chart, ranking and Flip Log | Merge into one summary | S3 needs one authoritative answer. |
| Top Earners table, ROI, profit/unit sorts and low-volume badges | Delete default panel | S4 can search an item; six extra ranking controls do not earn permanent space. |
| Item-grouped Flip Log and FIFO rows | Merge into chronological completed trades with expandable breakdown | S4 starts with a trade/date, then opens the cost basis if needed. |
| Raw 11-column offer ledger | Delete default UI | S3/S4 need results, not upload/storage records. |
| UUIDs, item IDs, raw offer states, slot, imported time, millisecond precision | Delete ordinary presentation | They are not useful recognition cues for S3/S4. Keep internal identifiers for correct actions. |
| Buy/sell price, matched quantity, tax, completion date | Keep | S4 needs to explain a profit or loss. |
| Standing time | Merge into optional detail, labeled holding time | S4 may investigate a slow trade; unknown stays unknown. |
| “Not a flip” / “Force flip” controls on every offer | Delete from initial redesign | S4 can inspect evidence; broad classification editing is an additional workflow. Keep API/Plugin capability. A future contextual correction must explain effects on all matched trades. |
| Refresh button, stale indicators and retries | Keep, compress | S3 needs reliable results, but not a paragraph or timestamp per panel. |
| Account email/password forms and consequences | Merge, preserve behavior | S5 needs credentials changed safely, including forced sign-in afterward. |
| Devices, last used and disconnect action | Keep inside Account | S5 recognizes and removes an old RuneLite installation. |
| Device creation/session count/revocation history | Merge into disclosed details | S5 rarely needs them to choose a device. |
| Current browser marker and session revocation | Keep in Account security details | S5 can identify this browser and end another session. |
| Session creation/expiry timestamps | Merge into details | Helpful during S5 investigation, not primary account information. |
| Authorization identity, device label, scope/expiry, approve/deny | Keep; plain-language labels with technical detail disclosed | S1/S5 need informed consent; do not alter granted scopes or redirect mechanics. |
| Verification token textbox | Delete from normal flow; use emailed fragment internally | S1/S5 should follow a link, not handle protocol tokens. Resend/expired states remain. |
| Verification copy always mentioning a RuneLite request | Replace with context-sensitive copy | S2 may have registered from pricing without a pending request. |
| Manual-play footer | Merge into landing FAQ/support copy | S1 may need this answered; S3 does not need it repeated on every visit. |

The proposed removal of classification controls is deliberate. Existing overrides must still affect profit. If users frequently need to correct records on the web, that warrants a small contextual correction design later, not retention of the raw ledger by default.

## 5. Proposed sitemap

Three primary pages, eight supporting page templates (including legal). Anchors open sections or forms; they are not separate pages.

| Route | Purpose | Job / scenarios |
|---|---|---|
| `/` | Show the Plugin in RuneLite and lead to installation, with proof, pricing and help below. | Sell / S1–S2 |
| `/#install` | Show the real installation steps and Plugin Hub link once its listing is confirmed. | Sell / S1 |
| `/#pricing` | Explain membership price, entitlement and terms, then begin purchase when available. | Sell / S2 |
| `/#help` | Answer installation, manual-play, subscription and support questions. | Sell/account / S1–S2/S5 |
| `/history` | Show profit and searchable completed trades under one filter set. | History / S3–S4 |
| `/account` | Manage membership, identity, credentials and access. | Account / S2/S5 |
| `/account#membership`, `#email`, `#password`, `#profile`, `#devices`, `#security` | Deep-link to the corresponding section or expanded form. | Account / S5 |
| `/login` | Sign in, preserving a validated intended destination. | Account / S1–S5 |
| `/register` | Create the account needed by the Plugin/membership. | Sell/account / S1–S2 |
| `/authorize` | Review and approve/deny a pending Plugin connection. | Account / S1/S5 |
| `/verify-email` | Complete email verification and resume the appropriate journey. | Account / S1–S2/S5 |
| `/change-email/confirm` | Confirm the new email address. | Account / S5 |
| `/forgot-password` | Request a recovery email. | Account / S5 |
| `/reset-password` | Set a password using an emailed recovery token. | Account / S5 |
| `/legal#terms`, `/legal#privacy` | Publish actual terms and data practices before selling membership. | Sell/account / S2/S5 |
| Unmatched paths | Show a useful 404 with Home and History links. | Recovery / all |

Compatibility redirects: the five old `/account/*` pages go to the matching Account anchor; `/settings` goes to Account with a one-time message that trading preferences are in RuneLite; `/reactivate` goes to the explanatory login state. Preserve authentication before opening protected anchors. Do not redirect `/authorize`, email-confirmation or recovery links into a generic page.

The root must become public in both server route policy and SPA routing. Logged-in visitors can still visit the product page; normal sign-in defaults to History. A valid pending authorization takes precedence over that default. Pricing signup returns to the membership section, not to a trading workspace.

Header: public `flip · Pricing · Sign in · Install Plugin`; signed-in `flip · History · Account`, with sign-out in the account menu. No sidebar, dashboard route, dedicated pricing page, public item database or separate stats page. Legal/help links belong in the footer.

## 6. Landing page and copy

Visual direction: a restrained Grand Exchange merchant's notebook. Warm neutral background, dark ink and a small gold accent connect to the game. Real RuneLite footage provides most of the color. Use a distinctive heading face sparingly and a highly readable UI face with tabular numerals. History and Account use compact headings and spacing, not the current oversized editorial treatment.

The hero is a short introduction over a wide, legible product demonstration. On desktop show the actual GE and Plugin together; crop tightly enough to read the recommendation. On mobile use a separately framed capture of the Plugin beside the relevant GE action. Never substitute fabricated profit numbers or an AI-generated product UI.

```text
+------------------------------------------------------------------+
| flip                          Pricing   Sign in   [Install Plugin]|
|                                                                  |
| Flip for RuneLite                                                |
| Put your gold to work.                                           |
| Find the best items to flip                                      |
| Native runelite integration,                                     |
| trade history, and more.                                         |
| [Install the Plugin]             See membership pricing          |
|                                                                  |
| +--------------------------------------------------------------+ |
| | REAL GE + PLUGIN CAPTURE                       [Play demo]    | |
| | item suggested -> player places offer -> completed result     | |
| +--------------------------------------------------------------+ |
|         Caption: one real example, profit after GE tax            |
| ---------------- desktop fold: about 800–900 px ----------------- |
| Short benefit captions attached to the demo                       |
| Genuine player proof, if available                                |
| Pricing: one membership offer, exact terms, purchase action       |
| Install: follow these steps in RuneLite                           |
| Help: installation / manual offers / membership / support         |
| Terms · Privacy · Support                                        |
+------------------------------------------------------------------+
```

Mobile first viewport: product name, headline, concise subhead, install CTA and the top of the product capture. Do not push the install action below a tall video. A still image loads first; playback is optional, captioned and respects reduced motion.

**Actual copy:**

- Product label: **Flip for RuneLite**
- Headline: **Put your gold to work.**
- Subhead: **Find the best items to flip. Native runelite integration, trade history, and more.**
- Benefit 1: **Spend less time hunting for items.** Get suggestions for the gold and GE slots you have available.
- Benefit 2: **See the buy, sell and quantity.** Keep the plan beside your offers in RuneLite.
- Benefit 3: **See what you kept after tax.** Check completed flips and profit over time when you're done playing.
- Benefit 4: **Find the trade behind the number.** Look up an item or a losing flip without digging through your offers.
- Primary CTA: **Install the Plugin**
- Secondary link: **See membership pricing**
- Demo caption: **From a suggested item to a completed flip.**
- Pricing heading: **Know what you're paying for.**
- Purchase CTA, once supported: **Get membership**

The copy describes intended shipped behavior, not a return guarantee. Validate it against the released Plugin before publication. Do not claim a free tier, trial, Plugin Hub availability, installation speed, guaranteed GP/hour or a particular payment benefit without evidence.

Installation CTA scrolls to `#install`: actual distribution link/instructions, sign in from the Plugin, approve its connection, set budget in RuneLite. Until an official listing is confirmed, the proposal leaves that URL unspecified.

Proof should be one real, attributable player example with consent, or a documented session showing starting cash, elapsed period, gains and losses. Omit the block if no credible evidence exists. Do not invent testimonials, install counters or success rates. Product demonstration can carry the page without them.

Pricing belongs on this page so S2 does not need another destination. Start with one paid membership offer; extra tiers must justify a distinct player need. The slot shows exact currency and recurring price, what is included, billing period, renewal/cancellation terms and any real limitations. Price, free access, trial policy and entitlements are undecided business inputs, not invented design facts. While billing is unavailable, show honest copy such as “Paid memberships aren't available yet” and an installation link—no working-looking checkout or fake plan status.

## 7. History: one question, one result set

```text
+------------------------------------------------------------------+
| flip                                      History  Account       |
| Trade history                              Updated just now [↻]  |
| [24h] [7d selected] [30d] [All] [Custom...]                        |
| [Search your items........................] [All results v]       |
| Oct 1–7 · America/New_York                     [Clear filters]*   |
|                                                                  |
| Profit after tax                           Completed trades       |
| +201,600 gp                                12                    |
| +--------------------------------------------------------------+ |
| | PROFIT OVER TIME                                             | |
| |                  /\__                         ____            | |
| |       __________/    \_______________________/                | |
| | 0 ---------------------------------------------------------- | |
| +--------------------------------------------------------------+ |
| [View chart values]                                              |
| Completed         Item           Quantity       Profit after tax |
| Oct 6, 22:10      Abyssal whip           1              +50,400 > |
| Oct 6, 18:20      Nature rune        1,000               -5,000 > |
| ---------------- desktop fold: about 800–900 px ----------------- |
| More trades, newest first...                                     |
| [Load more]                                                      |
+------------------------------------------------------------------+
* Only appears with a non-default filter.
Illustrative layout; numbers are synthetic, not a product earnings claim.
```

**Filters:**

| Control | Behavior | Why it earns space |
|---|---|---|
| 24h / 7d / 30d / All / Custom | Default 7d; 24h is trailing 24 hours, 7d/30d are calendar days including today through now; Custom accepts inclusive start/end dates. | S3 moves between sessions and longer progress; S4 can investigate exact dates. |
| Search your items | Case-insensitive partial-name search, with suggestions from the caller's trade history; selecting a suggestion uses item identity. Apply after a short debounce or Enter, not a second permanent button. | S4 finds a known item without exact spelling or an item ID. |
| Result | All results / Profitable / Loss / Break-even. Profit > 0, < 0, = 0 respectively. | S4 can find mistakes without an advanced filter builder. |

All filters affect summary, chart and list. Keep active filters visible and preserve them through Back and trade-detail opening within the account session. Clear them when the account changes; do not persist personal searches after sign-out. Custom dates use the displayed browser IANA timezone, including daylight-saving transitions. Show the resolved dates; send half-open millisecond bounds. All omits the lower bound and ends at the snapshot time.

**Two summary numbers:** profit after GE tax and completed trades. The first answers S3 directly; the second gives its scale. Count completed sells with matched quantity, grouping all FIFO allocations for one `sell_uuid`; do not label the existing `lot_count` as a trade count. A short disclosure explains that only matched quantities contribute. Negative profit is displayed as a loss; no trades is an empty state, not a failed query converted to zero.

**One chart:** cumulative realized profit within the selected result set, beginning at zero for that range. It can rise or fall. Use hourly buckets for 24h, local-day buckets for 7d/30d, and automatically coarser buckets for long ranges, with the actual interval labeled. Preserve exact totals when aggregating; the final plotted value equals the summary. Hover, focus or tap exposes date and exact GP. Provide a collapsible values table. Do not smooth away losses. No cashflow overlays, series checkboxes, zoom toolbar or daily/cumulative toggle in the first version.

**One list:** newest completed sell first, with completed date/time, item, matched quantity and profit after tax. Expand a row for matched buy cost, gross sale proceeds, tax, net proceeds, buy/sell unit prices and holding time when known. Multiple buy allocations appear in a small breakdown. Preserve exact monetary sums rather than reconstructing totals from rounded unit prices. Show partial matching or missing timing explicitly in details. Mobile rows show item/profit first, date/quantity second, and expand vertically; the whole page must not require horizontal scrolling.

**Metrics that do not earn default space:**

| Candidate | Decision |
|---|---|
| GP/hr | Omit. `standing_ms` measures holding time, not active play. Concurrent offers and missing timings make a naive denominator misleading. |
| Win rate | Omit. FIFO lot splitting changes the current count, and frequent small wins can conceal a large loss. The outcome filter is more useful for S4. |
| Best item | Omit from the default summary. It reflects capital and frequency as much as choice, and does not explain the current trade. Item search covers S4. |
| ROI / profit per unit / tax total | Keep relevant numbers in expanded trade details; no permanent ranking panel. |
| Unrealized value / open offers / projected profit | Plugin territory; do not mix estimates into completed profit. |

**States:** First use shows “Your completed flips will appear here” with installation/connection guidance, without four empty panels. No matches offers Clear filters. Loading keeps the layout stable. Failed refresh keeps the last successful result with its timestamp and a retry; changed filters must never show old results as though newly filtered. A compact “Last received” label means browser receipt until a real upload freshness field exists. Missing upload evidence should say what is unknown, not suggest that a refresh syncs RuneLite.

No membership upsell blocks existing history or cancellation after subscription expiry. That is the proposed product policy and needs explicit entitlement support.

## 8. Account

```text
+------------------------------------------------------------------+
| flip                                      History  Account       |
| Account                                              [Sign out]  |
|                                                                  |
| Membership                                                       |
| <actual plan + status>                                           |
| <actual recurring price / renews or ends on date>                 |
| [Upgrade / Get membership]*   [Manage billing]   Cancel membership|
|                                                                  |
| Email       player@example.com  Verified                 [Change]|
| Password    ................................            [Change]|
| Name        Player                                      [Edit]  |
|                                                                  |
| Connected Plugin devices                                        |
| RuneLite desktop                Last used today      [Disconnect]|
| RuneLite laptop                 Last used 4 days ago [Disconnect]|
| ---------------- desktop fold: about 800–900 px ----------------- |
| Security                                                         |
| [View active browser sessions]                                    |
| [Sign out everywhere]                                            |
+------------------------------------------------------------------+
* Only show upgrade when a real higher plan exists.
Angle-bracket content comes from billing; it does not exist today.
```

Email/password/profile actions expand an inline form with Save and Cancel. Retain existing current-password requirements, email confirmation, password rules, anti-enumeration behavior and credential revocation. Make pending verification actionable with resend. Account remains accessible to pending users; History remains verified-only.

Devices show name, last used and Disconnect. Show revoked devices only under “Previously connected.” A short confirmation names the device and says it will need to reconnect. Put secondary timestamps/session details behind disclosure. Do not expose raw identifiers as labels.

“Sign out” ends this browser. “Sign out everywhere” confirms that all browsers and Plugin sessions, including this browser, will lose access and that connected Plugins must reconnect. It must also invalidate outstanding credentials that could restore access. Do not implement it as a client-side loop over visible sessions.

Membership states: no membership, active, cancellation scheduled (access until a stated date), expired and payment problem. Failed billing reads say billing information could not be loaded; they must not render “no membership.” Checkout return shows processing until server-confirmed entitlement arrives. Cancellation has a direct, comprehensible path; no forced survey or retention maze. Hosted billing can handle payment methods and receipts without adding app pages.

Until the backend exists, the UI slot says memberships are not available and has no upgrade, cancel, payment or invented “Free plan” controls. The wireframe describes the intended complete product.

## 9. API audit and missing work

Reviewed the generated [Swagger contract](../../internal/tradelog/web/docs/swagger.json) before the [history handlers](../../internal/tradelog/web/flips.go), and compared them to the running UI.

| Existing API | What it actually provides | Design implication |
|---|---|---|
| `GET /api/flips` | Full-history FIFO matching, then optional half-open `start_ms`/`end_ms` and exact case-sensitive `item` name; groups sorted by profit; lots with buy/sell UUIDs, costs, net revenue, tax, quantity, profit, completion/posted timestamps and nullable standing time; totals. | Enough monetary evidence for detail and a bounded prototype. No partial-name search, result filter, chronological pagination or completed-sell count. |
| `GET /api/timeseries` | Daily profit and non-flip cashflow in server-local calendar days; date bounds only; zero filling; undated cashflow all-time totals; 10,000-day cap with explicit error. | Existing day buckets cannot truthfully serve hourly 24h charts or the user's timezone. Item/result filters are missing. |
| `GET /api/top-items` | Per-item profit, cost/quantity-derived ROI and profit/unit, quantity and lot count; date bounds only. | Useful backend capability; the redesign does not need its own ranking panel. |
| `GET /api/offers` | All raw caller offers and overrides; no filters/pagination. | Avoid loading the entire ledger for ordinary history. Keep endpoint for existing consumers. |
| Account credential APIs | Email change, password change, profile change and verification/recovery. | Reuse their real behavior in Account; no new credential system needed. |
| `GET /api/devices`, device deletion | Linked-device metadata and revocation. | Supports the device section, including active/revoked states. |
| `GET /api/sessions`, session deletion | Active browser/Plugin sessions and individual revocation. | Supports details, but not one atomic sign-out-everywhere operation. |

**Recommended history backend addition:** a caller-bound history read model (for example `GET /api/history`) that returns summary, chart and one chronological page from the same matched snapshot. It should accept time bounds, item ID or name query, outcome and timezone; return applied bounds, bucket interval, generated time, snapshot/version identity and an opaque next cursor. Query/filter/order details need a contract before implementation. Preserve all current Plugin routes and DTOs.

This is justified by the visit: a player should never see a chart for all items beside a list for one item, or totals calculated from only a loaded page. Three simultaneous existing GETs are not a transactional snapshot if an upload occurs between them.

Required behavior:

1. Match over full owned history first, preserving buy cost outside the selected range. Group allocations by completed sell, then apply profit/loss filtering to that group. Use identical filters for all returned results.
2. Search only the caller's historical items, with case-insensitive names and stable item selection. No public quote lookup is needed.
3. Paginate rows deterministically by completion time plus an opaque stable tie-breaker; totals/chart cover the complete filtered set. Keep pagination consistent across new uploads or explicitly invalidate the cursor and refresh.
4. Compute hourly/local-day/coarser buckets with defined timezone and DST semantics. Bound large all-time responses without silently dropping activity.
5. Report matched versus total sold quantity and data completeness where needed. Preserve nulls and exact costs/tax. Do not infer missing buy costs as zero.
6. Provide real upload freshness/completeness metadata if the page is to say “Synced.” Browser fetch time or device last-seen time alone cannot support that claim.

The existing lot payload could support filtering and re-bucketing in a small prototype. Shipping “All” by downloading and processing every offer/lot in the browser would leave scalability and consistent-snapshot problems unresolved. The proposed production experience includes that backend work.

**Billing backend work:**

- Define real plan IDs, prices/currencies, entitlements, billing periods and cancellation/grace policies; settle free/trial access explicitly.
- Link an account to a payment-provider customer and subscription, with durable migrations in `internal/journal` and owner-scoped access through the Principal.
- Add authenticated, CSRF-protected checkout and hosted billing-portal session creation; do not accept a caller-selected account owner or arbitrary price.
- Process verified payment events idempotently, tolerate duplicates/out-of-order events, reconcile with the provider and derive authoritative subscription state.
- Expose current plan/status, renewal/access-end dates and available actions. Support upgrade, payment failure, cancellation, resumption if offered and expiry.
- Enforce purchased entitlements on the server/Plugin path. Preserve account management, billing and historical access after expiry under the proposed policy.
- Publish actual terms, privacy details, billing support and receipt behavior. A checkout redirect alone is never proof of payment.

**Other backend/flow work:** an atomic account-wide revocation action; public root/legal page policies and compatibility redirects; context-aware registration/verification returns; confirmation that released Plugin installation and entitlement behavior match landing claims. Email/password changes already revoke credentials, but forcing a password change is not a substitute for a dedicated sign-out action.

## 10. Concrete frontend cut list

Paths below are relative to `web/`. These are proposed implementation changes, not changes made by this audit.

| File/module | Proposed disposition |
|---|---|
| `src/pages/Workspace.jsx` | Delete, including RecommendationForm, Suggestion, Decision, RunResult/RunFailure and trading inputs. |
| `src/pages/QuoteLookup.jsx` | Delete, including quote form/result/capacity/rejection views. |
| `src/recommendationRequest.js`, `src/quoteRequest.js` | Delete browser request builders/validation for removed trading flows. |
| `src/pages/Settings.jsx`, `src/preferencesForm.js` | Delete full preferences editor, conflict reconciliation and its validation. |
| `src/pages/Ledger.jsx` | Replace with History page; remove raw OfferTable/OfferRow/OverrideControl and the four-panel orchestration. |
| `src/pages/FlipLog.jsx` | Replace item-group/FIFO-first presentation with completed-trade list and details. |
| `src/pages/Graph.jsx` | Replace multi-series cashflow chart with one profit chart and accessible values. |
| `src/pages/TopEarners.jsx` | Delete ranking panel, sorting controls and low-volume treatment. |
| `src/pages/FilterBar.jsx` | Replace with unified range/search/outcome controls. |
| `src/pages/HistoryPanel.jsx` | Remove panel frame/repeated receipt timestamps; preserve useful signed-profit/null formatting in a small shared utility. |
| `src/historyFilters.js` | Replace filter model; keep account isolation and correct millisecond bounds while adding the new semantics. |
| `src/refresh.js`, `src/refresh.test.jsx` | Retire four-view refresh machinery once the coherent history read exists; preserve cancellation, stale-state and account-isolation guarantees in the new read. |
| `src/pages/Account.jsx` | Replace link index with membership, identity, devices and security sections. |
| `src/pages/AccountEmail.jsx`, `AccountPassword.jsx`, `AccountProfile.jsx` | Remove standalone page wrappers; retain/refactor forms as inline Account components. |
| `src/pages/Devices.jsx`, `Sessions.jsx` | Remove standalone page wrappers; retain/refactor useful list/revocation behavior inside Account. |
| `src/pages/Reactivate.jsx` | Delete placeholder page; retain honest unavailable explanation in login's compatibility state. |
| `src/display.js`, `src/theme.test.js` | Remove automatic full trading-preferences dependency from the web shell; replace with system appearance/browser-timezone behavior and focused tests as necessary. |
| `src/App.jsx`, `src/routes.js` | Replace six-link shell and removed page registrations; preserve protected/public boundaries and lifecycle utilities. |
| `src/api.js` | Remove frontend-only shapes/branches used solely by deleted trading views after checking references; retain transport, CSRF, validation, cancellation and account-generation protections. |
| `src/App.css`, `src/index.css` | Remove obsolete workspace, quote, preferences, reconciliation, ranking and ledger styles; implement compact task-specific layouts. |
| `src/assets/vite.svg` | Delete unused starter asset. |

Keep the account/auth foundations: `account.js`, `session.js`, `accountForm.js`, `AccountForm.jsx`, `AccountField.jsx`, `access.jsx`, `accessList.js`, `Notice.jsx`, `States.jsx`, router/link helpers, `Time.jsx`, formatting, `returnTo.js`, `fragmentToken.js`, `authorizationRequests.js`, `useErrorFocus.js`, and all functioning verification/recovery/authorization pages. Adjust wording/layout only with behavior preserved. No rewrite of authentication is justified by this design.

Retire browser tests for deleted workspace, decision, quote and settings UI (`workspace.pw.js`, `decisions.pw.js`, `quote.pw.js`, `settings.pw.js`). Replace `ledger.pw.js` / `history.pw.js` assertions with the new history contract and interaction tests. Adapt account/sessions/navigation/accessibility/isolation tests to merged pages. Keep recovery and authorization coverage. Existing generated API fixtures, Go e2e producers, Plugin DTO goldens and underlying API tests are not removed just because the web stops rendering them.

No API deletion, trading-engine change or Plugin rewrite is part of this cut list.

## 11. Review and later validation

The design decisions for review are the three-page structure, installation-first landing, two-number/one-chart History, Account consolidation, and the explicit removal of ranking, raw ledger and classification controls. Pricing and entitlement policy remain business inputs; the reference comparison uses public pages and its published product screenshot, as agreed.

After approval, implementation should prove these outcomes:

- A new visitor can explain what the Plugin does, find installation and understand actual membership terms without an account. Track installation-click → first Plugin connection → paid conversion, not clicks alone; define baselines before making conversion claims.
- A member can answer “What did I make this week?” and find a named losing trade without navigating away from History. Verify all filters, chart endpoints, totals, pagination and timezone boundaries agree, including negative/zero and incomplete data.
- A member can change credentials, disconnect one device, sign out everywhere and manage/cancel membership with clear outcomes.
- Registration, verification, email change, recovery and cold-start Plugin approval still work, including expired links, denied connections, return context and cross-account isolation.
- Inspect desktop, tablet and mobile; test keyboard and screen-reader use, graph text equivalents, loading/error/empty states, contrast and large text.

Use the documented production QA launcher and appropriate browser/e2e tests. Any new API gets updated Swagger and deliberate contract coverage. Keep existing Plugin endpoints and authorization fixtures stable unless a separately reviewed contract change is necessary.