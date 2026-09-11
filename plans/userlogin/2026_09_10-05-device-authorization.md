# Device authorization and revocable plugin credentials

Status: NOT STARTED
Dependencies: 04
Model: `gpt-6-astra`
Reasoning effort: `xhigh`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-05-device-authorization.md --tool codex --model gpt-6-astra --effort xhigh
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The selected effort reflects cross-cutting correctness and security invariants.

## Outcome

Provide the browser-approved plugin login protocol and token authentication without requiring a RuneLite implementation yet. Protocol tests are the independent acceptance surface.

## Implementation

- Pin an OAuth library release or reviewed revision with working RFC 8628 and refresh handlers. Verify its handlers, SQLite adapter and sanitized responses with an integration test before building the endpoints.
- Implement the device/token/session tables in schema step 05 using the existing plugin_devices FK target. Keep library metadata free of raw secrets.
- Mount the device authorization, browser preview/approval, token exchange, refresh and device management endpoints from API step 05. Extend me/logout/sessions and route middleware to bearer authentication/scopes.
- Public plugin is not a confidential client: no bundled client secret. Explicit browser approval displays device name, requested scopes and active account; it does not approve merely by opening a link.
- Support requested_device_id as an untrusted same-account reauthorization hint. Browser approval checks ownership, shows whether access is being restored, and retains that device ID while creating a new family. Unknown/foreign hints fail. Reauthorization never revives revoked token families or relabels queued observations.
- Opaque access tokens use lookup + account/device/family revocation checks on each call. Scope failures are 403; unauthenticated/expired/revoked requests are 401.
- Refresh rotation and used-token marking are atomic. Reuse revokes the entire family in a committed transaction, including a winning concurrent refresh's new token. Used hashes remain through family expiry. Logout revokes current family; device revoke revokes all its families.
- Prevent approval/exchange/revocation races with transactional status predicates. No token-bearing response precedes a successful commit.
- Device authorization: 10 starts/hour/IP, 20 linked devices/account; approval/status attempts 10/min/browser user and IP; polling respects per-grant interval; refresh 30/min/family plus per-IP cap. Apply bounded registry cleanup.
- Extend password/email revocation hooks to plugin families. A deleted/disabled/deactivated user cannot refresh.
- Grant/device/session response logs are metadata-only. Token endpoint requests use form bodies, not query parameters.

## HTTP contract

Implement the device endpoints in API step 05, including browser preview/approval, token exchange, refresh and device management. GET status is browser-only. TokenResponse and OAuthError use protocol field names; other routes use the common error schema. Add bearer security to private routes.

## Schema contract

Add device_authorizations, plugin_sessions, plugin_refresh_tokens and plugin_access_tokens; reuse plugin_devices and browser_sessions. Preserve complete FKs and immediate revocation semantics from the schema contract.

## Acceptance

- Device request → approval as A → token → /api/me names A; token cannot access B.
- Pending/slow-down/denial/expiry/used codes, simultaneous approval/exchange, and unknown clients/scopes have pinned outcomes.
- Parallel refresh/replay invalidates family; losing transaction does not roll back revocation.
- Expiry/lost-refresh reauthorization keeps the same device ID, rejects a foreign device hint, and leaves old revoked families unusable. Existing device references remain valid for later outbox resumption.
- Access stops immediately after logout/device revocation/password reset/admin status change, including after server restart.
- Browser-only APIs reject plugin credentials; ambiguous cookie+bearer input is rejected.
- Tokens/codes never appear in captured logs, URLs, DB raw columns, or audit metadata.
- Full Go tests and black-box e2e include a public-client device flow; Swagger matches.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
