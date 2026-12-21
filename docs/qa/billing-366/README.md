# Billing settings list verification

Implementation of [#366](https://github.com/zachjustice/quality-flipping-algorithm/issues/366), with the selected interaction, label and confirmation behavior from #365, #362 and #364. The prototype branch remains unchanged. Production implementation starts at main commit `78a5ad1d`.

## Layout evidence

Before captures use that main commit's production frontend. After captures use this branch's production build. Both ran through `e2e/tools/qa` with compiled `flip web`, disposable Accounts, real HTTPS/CSRF/session handling and fake Stripe. No screenshots come from the prototype or a synthetic frontend entry point.

The Free purchase choices and a paid 3-Character monthly plan were captured at all three widths, at normal and 200% text size. The browser measured no horizontal page overflow. The shorter “Your plan” heading keeps the narrow, enlarged heading readable. Capacity choices adapt to available width and retain singular/plural labels.

| Width | Before paid                    | After paid                   | After paid at 200%              |
| ----- | ------------------------------ | ---------------------------- | ------------------------------- |
| 390   | [Before](before-paid-390.png)  | [After](after-paid-390.png)  | [200%](after-paid-390-200.png)  |
| 768   | [Before](before-paid-768.png)  | [After](after-paid-768.png)  | [200%](after-paid-768-200.png)  |
| 1440  | [Before](before-paid-1440.png) | [After](after-paid-1440.png) | [200%](after-paid-1440-200.png) |

The same filename pattern covers `free` and both before/after text sizes. Additional `after-STATE-WIDTH.png` captures cover pending payment, scheduled reduction, cancelled renewal, renewal grace and overdue renewal. Their `-200` counterparts record enlarged text. Upgrade confirmation captures cover desktop Chromium and mobile WebKit.

## Verification

- `cd web && npm run check`: formatting, lint, typechecking, 213 tests and production build pass. React's shared runtime is emitted separately to resolve the existing oversized application bundle warning; the application chunk is about 359 kB and React about 190 kB, with hidden source maps preserved.
- `cd web && npm run test:browser`: 125 passed, 5 expected skips across Chromium, Firefox, WebKit and mobile WebKit. The added confirmation journey separately passes in all four engines.
- `cd e2e && FLIP_BIN=$PWD/../bin/flip go test . -run 'TestWebBillingIncreaseJourney|TestProductionBrowserJourneysUseQAHTTPSDeployment/billing' -parallel 4 -count=1`: fixture contract check and all six compiled billing specs at all three widths.
- The compiled journeys exercise signup/purchase, annual and monthly plans, declined and pending payment, failed increases and recovery, reduction selection/revision/removal, scheduled changes retained through increases, interval changes at renewal, cancellation/resumption, exact paid boundaries, grace/overdue recovery, restored Characters and Plugin-targeted purchases.
- Rendered tests cover stale quotes, uncertain retries and mutation keys, changed inputs, actual confirmed capacity surviving summary refresh and keyed form replacement, no confirmation for pending/failed payments, visible submission progress, duplicate-submit protection and recurring-price recovery.
- The confirmation browser journey uses server-produced fixtures to isolate immediate completed-payment feedback. It checks the announced, named native dialog, persistence through refreshed capacity, focus on Done and Escape restoring focus to the main landmark after the original form is removed. Compiled journeys independently retain real payment integration coverage.
- Compiled layout inspections run axe and check horizontal overflow at normal and 200% text size for Free, paid, pending, scheduled, cancelled, grace and overdue states. All four purchase capacity choices are selected, with both billing intervals exercised.
- The native dialog supplies focus containment and an inert background. Review dismissal returns focus to its trigger; completion uses the main landmark when the old trigger no longer exists. Existing global reduced-motion rules remain in force.

Do not rebuild `web/dist` while compiled journeys are running: the server reads those assets from disk on request.

## Review

### Standards

The review found unreachable recurring-price recovery, invalid definition-list notes, test navigation mistakes and feature-specific focus fallback in shared UI. All were corrected. The follow-up duplicate Retry control received a failing regression test and was corrected. The build chunk change was reviewed and checked through compiled HTTPS journeys.

### Spec

The review found missing future recurring price on renewal resumption, incomplete cancellation consequences in the summary and the recurring-price recovery dead end. All were corrected. No remaining implementation gaps were identified by the follow-up review.

## Remaining live acceptance

These checks establish compiled production-path behavior with simulated Stripe payment outcomes. They do **not** establish behavior on the deployed site with live Stripe. No deployment or real charge was made in this session.

The implementation and automated checks cover the selected behavior for #365, #362 and #364 and the layout requirements for #366. Keep the tickets open until the handoff's deployed/live payment acceptance is recorded. A deployed pass still needs representative real Subscription states and actual payment outcomes, including screen-reader announcements, payment recovery and manual reduced-motion/contrast inspection. The screenshots in this directory are explicitly compiled QA evidence.
