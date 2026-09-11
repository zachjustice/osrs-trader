# Registration, email verification, and credential recovery

Status: NOT STARTED
Dependencies: 03
Model: `gpt-6-astra`
Reasoning effort: `high`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-04-account-recovery.md --tool codex --model gpt-6-astra --effort high
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The selected effort reflects bounded integration with security-sensitive persistence.

## Outcome

Deliver self-service account registration and email/password lifecycle through testable APIs. Account UI is step 09.

## Implementation

- Implement every endpoint in API step 04 with typed DTOs, password policy, generic public responses and single-use action tokens.
- Add account_actions; cryptographically random tokens are hashed at rest, scoped by purpose/user/email target, and atomically consumed. Email links carry token fragments and use a configured canonical origin.
- Use go-mail through a transport interface. Production uses authenticated TLS SMTP; tests use an injected sink or local test SMTP, never actual recipients. Mail failure must not change account-enumeration behavior. Permit retry/resend; bound sends per IP and email hash to 3/hour plus a global SMTP concurrency cap.
- Registration creates pending account and credential; activate on email verification only. Do not automatically log in users after registration, reset, verification, or email change.
- Preserve the current address until a new address is verified. Handle concurrent address claims with a database uniqueness constraint and generic failure.
- Password changes/resets and email changes invalidate all browser sessions and outstanding action tokens. Add an auth-service revocation hook so plugin families added in step 05 are included without coupling account logic to HTTP.
- Permit current-password-authenticated profile/email/password operations; pending accounts cannot access trade history. Bootstrap account verifies through the same email process.
- Audit success/failure using safe event types; no raw token/credential/email logging.

## HTTP contract

No query parameters. Implement register, email verification request/verify, reset request/reset, PUT me/password, PUT me/profile, POST me/email and email/change-confirm exactly as API step 04 specifies, including 202 enumeration-safe responses and 204 revocations. No browser forms are required for this increment; test clients exercise the flow.

## Schema contract

Add account_actions (purpose, target email, hashed token, expiry, consumption). users and password_credentials update transactionally; no personal history schema changes.

## Acceptance

- Registration → captured verification message → verification → login → own history succeeds via the real server.
- Existing/new email registrations and reset requests have equal status/body; unknown-user path performs equivalent bounded hash work where credentials are checked.
- Used, wrong-purpose, expired and superseded tokens fail; simultaneous redemption succeeds once.
- Reset/change revokes old browser sessions and cannot restore disabled accounts.
- Email uniqueness races preserve old identity on failure and never steal another address.
- Missing SMTP config yields generic 503 and no leaked action token.
- Full Go checks and e2e/Swagger contract tests pass.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
