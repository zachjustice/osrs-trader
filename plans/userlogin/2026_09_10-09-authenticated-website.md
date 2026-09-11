# Authenticated dashboard and account pages

Status: NOT STARTED
Dependencies: 04, 05, 07, 08
Model: `gpt-6-astra`
Reasoning effort: `high`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-09-authenticated-website.md --tool codex --model gpt-6-astra --effort high
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. High effort covers integration and failure-path verification.

## Outcome

Make the existing React dashboard usable as an authenticated website with complete login/recovery/device and preference flows.

## Implementation

- Preserve existing React/Vite and dashboard visual conventions. Use the frontend-design skill during implementation if layout/design work warrants it; this is account integration rather than a blanket redesign.
- Add the page routes listed in API step 09: login, registration, verification, reset, email confirmation, device approval, account/profile/password, sessions/devices and settings. Step 11 later supplies lifecycle actions.
- Centralize fetch behavior: same-origin cookies, CSRF headers on mutations including recommendation POST, consistent 401/403/429 handling. Use only normalized target DTOs/millisecond fields. No bearer credentials in browser storage or fallback requests to old endpoints.
- Resolve /api/me before fetching private dashboard data. A session switch/logout clears all account-derived data, in-flight requests, selected offer UUIDs, and cached history. Use an account generation or cancellation guard to prevent late A responses rendering after B logs in.
- Show active display name/email and visible logout. Display empty/error/expired-session/unverified-account states without losing the intended safe return path.
- Refresh re-fetches the current user's history endpoints only; never calls local-file import. Show last received data time and explain that plugin upload cadence can delay data.
- Browser device approval shows current account, device name and requested access. Opening the page never grants access. Offer approve/deny and safe login continuation.
- Reauthorization preview identifies the existing device and explicitly offers to restore its access; approval retains the device identity. A pending-account session displays verification controls and cannot approve devices or load the trading dashboard.
- Implement session/device lists and revocation, password/email/profile management, preferences with optimistic-conflict recovery. Distinguish current session and linked plugin names. Never show raw tokens.
- Apply display preferences to theme/timezone and notification preferences to browser fill alerts/sound derived from history refreshes. Keep the browser's seen-offer set scoped to the current account; requesting browser notification permission requires a user action. Do not add an undocumented notification endpoint. Server desktop alerts remain disabled in shared mode.
- Consume email/action tokens from URL fragments, clear the fragment before loading additional UI, then POST with CSRF. No third-party analytics on credential pages.
- Use Playwright against the real test Go service for integration flows and screenshots as needed. Reuse existing build/lint tooling; add only necessary test/routing dependencies.

## HTTP contract

No new API. Consume API steps 03–08, with exact errors/queries/bodies. Serve public/protected page paths and safe redirects per step 09. /reactivate remains a clear unavailable route until step 11, with no dead action linking to it in the UI.

## Schema contract

No server or local persistent identity schema changes. Browser may persist non-sensitive theme preference only if keyed/cleared correctly; session/token state remains cookie/server-owned.

## Acceptance

- Browser registration → test email verification → login → own dashboard → logout works.
- Password reset/change, email change, device approval/denial and revoke controls exercise real endpoints.
- A logout followed by B login never displays A's rows, including delayed network replies and back navigation.
- Expired sessions redirect to sign-in, API failure messaging is useful, and form keyboard/focus/label behavior is accessible.
- CSRF failure, unverified account, lost connectivity, 429 and preferences 409 are handled.
- Refresh never imports host files. No credential in localStorage/sessionStorage/logged URL.
- npm build/lint, Playwright flows, and relevant Go/e2e route tests pass.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
