# Billing prototype — throwaway

Question: can users find their current plan and make one change without reading every billing form?

**Selected: B, the settings list (2026-10-29).** The operator approved B for production. One summary, four tasks, details on demand. A puts Character names alongside the actions; C keeps the plan beside an editor. B asks the least of someone visiting billing occasionally. See the [production handoff](BILLING-HANDOFF.md) for scope, implementation constraints and acceptance checks.

From `web/`, run `npm run prototype:billing`. Open:

- [A — Overview](http://127.0.0.1:5180/billing?variant=A)
- [B — Settings list](http://127.0.0.1:5180/billing?variant=B)
- [C — Plan editor](http://127.0.0.1:5180/billing?variant=C)

Use the bottom arrows or keyboard arrows to compare. The scenario selector covers Free, paid 1/3, scheduled reduction, cancelled renewal, pending payment, renewal grace and overdue renewal. Response selects success, pending payment or failure for the next action. Reset starts that scenario again. State exposes the full synthetic state; pending payment can be completed there.

| User wants to…                 | Page behavior                                                                                                             |
| ------------------------------ | ------------------------------------------------------------------------------------------------------------------------- |
| Check what they pay for        | Capacity, recurring price, renewal date and scheduled change stay at the top.                                             |
| Buy or change capacity         | Choose the total → review price and timing → pay or schedule reduction.                                                   |
| Reduce capacity                | Pick Characters to keep; show the effective date, inactive Characters and relevant cooldown consequence.                  |
| Change monthly/annual billing  | Show the renewal price and effective date before scheduling.                                                              |
| Cancel or resume               | Name the action and what happens to access. Keep scheduled capacity/interval visible.                                     |
| Fix a payment or find invoices | One Stripe entry point; payment problems appear above the plan with a specific action.                                    |
| Know whether an upgrade worked | Visible submission progress; persistent confirmation naming the confirmed total. Pending/failure retain current capacity. |

## Boundaries

This branch is a primary-source design artifact for #366, #365, #362 and #364; do not merge it into production. The normal `/billing` rendering, session and payment APIs remain intact. A separate Vite config supplies a synthetic identity and blocks all other API requests. The prototype uses the actual app shell and shared controls on `/billing`, but substitutes in-memory billing data because the real backend has no local test mode. This deliberately differs from the skill's preferred live read-only data path.

Prices follow the current product formula: $1/month for one Character, $1/month per additional pair; annual is ten monthly payments. Dates, Character names and proration are illustrative. Demo proration assumes half a period remains. Production must use server quotes, revisions and confirmed responses.

Checkout and the Stripe portal are simulated boundaries. No real payment, assignment or subscription changes occur. State is discarded on reload; only the layout variant is in the URL. The response selector affects payment outcomes for purchases/increases and failures for other writes. No new tests or production abstractions were added.

## Evidence

- All 72 layout combinations inspected: three variants × eight states × 390/768/1440px. No page overflow.
- Capacity selection at 390px with 200% root text size: no page or dialog overflow in all three variants.
- Chromium walkthrough: upgrade, pending/failure, reduction, interval switch, cancellation/resumption, payment recovery, variant URL/reload, Escape and focus restoration. No console or page errors. Axe reported no violations on the three mobile review dialogs.
- `npm run check`: 210 tests pass, formatting/lint/types and production build pass. Vite reports its existing large-chunk warning.
- `npm run test:browser`: 125 pass, 5 platform-specific skips. These cover the existing app; the prototype checks above are separate.
- Production payment QA remains for implementation. The tickets remain open.

[Overview](prototype-captures/overview.png) · [Settings list](prototype-captures/settings-list.png) · [Plan editor](prototype-captures/plan-editor.png) · [Mobile review](prototype-captures/mobile-review.png) · [Upgrade confirmation](prototype-captures/upgrade-confirmation.png)

Implement option B against the existing billing contracts and add the tickets' behavior tests. Keep this prototype on its throwaway branch; promote only the chosen design, following the [production handoff](BILLING-HANDOFF.md).
