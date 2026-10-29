# Production handoff: billing option B

The operator selected **B — Settings list** on 2026-10-29. Implement this design on the production `/billing` page. The prototype is the visual and interaction reference; production billing contracts remain authoritative for prices, timing, eligibility and payment outcomes.

## Reference and delivery scope

- Prototype branch: `ticket/366`; original design commit: `a4ffd5b4`.
- Run `npm run prototype:billing` from `web/`, then open <http://127.0.0.1:5180/billing?variant=B>.
- Start with [Settings list](prototype-captures/settings-list.png), [Mobile review](prototype-captures/mobile-review.png) and [Upgrade confirmation](prototype-captures/upgrade-confirmation.png). [Prototype notes](BILLING-PROTOTYPE.md) record the synthetic scenarios and prior verification.
- [#366](https://github.com/zachjustice/osrs-trader/issues/366) owns the page layout and this handoff. [#365](https://github.com/zachjustice/osrs-trader/issues/365) owns selection/review/action flows, [#362](https://github.com/zachjustice/osrs-trader/issues/362) capacity labels, and [#364](https://github.com/zachjustice/osrs-trader/issues/364) persistent upgrade confirmation. Their acceptance criteria still apply. Coordinate overlapping edits in `Billing.tsx`; these related tickets are not execution prerequisites.

Start production implementation from current `main` on a separate branch. Keep `ticket/366` as the design artifact. Port the selected presentation into real application bootstrapping; the prototype entry points, scenario/response selectors, A/C variants, synthetic identity, in-memory payment state and demo price/proration calculations do not belong in the production change.

## Selected behavior

1. **Understand my plan.** Use the wider summary from B for current capacity, recurring price, billing interval and renewal date. Keep the next scheduled capacity/interval change, effective date and kept Characters visible. Cancellation shows when paid access ends and what will happen afterward. Place actionable payment problems above the summary.
2. **Change my plan.** Below the summary, show task rows for Character capacity, Billing schedule, Payment details & invoices, and Renewal as applicable to the Account. Open capacity/interval selection inline, then show a concise review dialog. Free Accounts see the purchase choices relevant to them. Avoid displaying every form or a full Character roster at once.
3. **Review before committing.** Show resulting total capacity, amount due now, recurring charge and effective date from the appropriate server responses. Use explicit actions such as “Schedule reduction”, “Cancel renewal” and “Resume renewal”; purchase/increase wording must explain the Checkout handoff or payment being authorized. Reviewing does not commit a change, and users can edit or cancel before submitting.
4. **Choose Characters when capacity falls.** Show the keep selection in the reduction flow. The review names Characters kept, explains who becomes inactive and when, and retains the relevant reassignment cooldown consequence. Support revising and removing an existing reduction. Preserve scheduled choices when changing billing interval or renewal. Preserve the existing Plugin-targeted purchase/increase flow even though the prototype does not model it.
5. **Make outcomes unmistakable.** Show announced submission progress and prevent duplicate submissions. A server-confirmed completed increase opens a prominent confirmation naming the actual resulting total and stays until dismissed. Own that feedback above the capacity-keyed increase form so a billing refresh or unmount cannot erase it. Pending payment and failure keep current capacity and never show completed-payment confirmation.
6. **Handle billing.** Keep a clear Stripe entry point for payment details and invoices. Renewal grace and overdue states expose the relevant remedy and deadline/access consequence. Respect the server's restrictions on other changes while payment is unresolved; preserve cancellation, payment recovery and restored-Character feedback.

## Implementation constraints

Use `Billing.tsx`, the public `AccountSession` interface in `infrastructure/session.ts`, existing response schemas and shared UI primitives. Follow `web/AGENTS.md`. Read Swagger under `internal/tradelog/web/docs/` and the handler before changing a contract; this is a frontend redesign and does not require a new payment model.

- Keep Checkout, purchase reconciliation, Stripe portal redirects and Plugin context/return behavior wired to the existing APIs.
- Use server quotes, recurring amounts, effective dates, preview revisions and confirmed responses. Keep stale-preview recovery, quote refresh, idempotency keys and duplicate-submit protection. A click, redirect or locally selected capacity is not payment confirmation.
- Preserve Account generation/lease isolation, verification gating, loading/error/stale states and retry behavior. Reset local feedback on Account retirement; do not persist personal billing view state or add polling.
- Extend the shared dialog/control primitives as needed for accessible names, focus trapping, Escape dismissal, focus restoration and announcements. Keep the existing token-based visual system. Render only one active review interaction.

## Acceptance and verification

All four tickets remain open until their production behavior and checks are delivered. The prior prototype checks establish design evidence only; all payments in that artifact are simulated.

- [ ] B's summary and task list work for Free, paid 1/3-Character plans, scheduled reduction, cancelled renewal, pending payment, renewal grace and overdue renewal. Cover both billing intervals and maximum capacity in production behavior tests.
- [ ] Capacity labels for 1, 3, 5 and 7 Characters remain readable, correctly pluralized and selectable at 390/768/1440px and 200% text scaling, with no clipping or horizontal overflow.
- [ ] Purchase, increase, reduction/revision/removal, interval switch, cancellation/resumption and payment recovery preserve their existing server semantics and use clear review/final-action copy.
- [ ] Rendered tests prove completed-increase confirmation survives summary refresh and form unmount, uses the confirmed total and persists until dismissal. Pending/failed results produce no success dialog. Verify visible progress, duplicate-submit protection, keyboard dismissal and sensible focus restoration.
- [ ] Preserve tests for stale quotes/previews, uncertain retries, changed inputs, Account isolation and Plugin-targeted upgrades. Update assertions for the intended behavior rather than dropping coverage when labels change.
- [ ] Extend `Billing.test.tsx` and the existing `web/tests/billing*.production.pw.ts` journeys, using server-produced fixtures. Run `npm run check` and `npm run test:browser` from `web/`, plus the relevant compiled billing journeys via `e2e/README.md`; run required Go/e2e checks if serving or API behavior changes.
- [ ] Inspect representative production states through the documented QA path, including payment outcomes, keyboard focus, announcements, reduced motion, contrast and 200% text. Record before/after screenshots at 390/768/1440px. The manual QA path uses the live deployment and live Stripe; simulated prototype results do not satisfy payment QA.
- [ ] The production diff contains the chosen UI and real billing integration, with no prototype harness or demo data. Record which of #366/#365/#362/#364 the implementation fully satisfies before closing them.
