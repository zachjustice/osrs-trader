# Administrator account controls and security audit

Status: NOT STARTED
Dependencies: 11
Model: `gpt-6-astra`
Reasoning effort: `high`
Estimated scope: M (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-12-administrator-controls.md --tool codex --model gpt-6-astra --effort high
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. High effort covers integration and failure-path verification.

## Outcome

Give the server operator bounded account/session controls and an auditable history, without a cross-user trade browsing bypass.

## Implementation

- Implement admin-only user list, disable/enable, revoke-sessions, and security-events APIs with bounded keyset pagination.
- Add administrator pages using existing frontend conventions. Show safe account metadata and bounded audit results; no password/token/hash viewing.
- Require current admin browser session and recent reauth for mutations. Prevent removing the last active admin and preserve the difference between deactivated and operator-disabled accounts.
- For disable/revoke, update target status/families/browser sessions and security event in one transaction. On enable, recheck email verification; never resurrect old sessions.
- Audit all account lifecycle, login outcome, device link/revoke, reset, password/email change, deletion and admin actions. Use stable event types and the allowlist; no raw request bodies or identifiers in ordinary application logs beyond necessity.
- Apply admin mutation limits (30/min/admin) and read limits (60/min/admin), with no unlimited offset scans. Do not accept arbitrary SQL fields in filters/cursors.
- Add daily bounded cleanup for security events (90 days), expired auth actions/preauth sessions/grants, and expired token families/tombstones. Preserve unexpired reuse evidence and all raw trading observations.
- Operational emergency access remains local CLI; never add a hidden HTTP bypass. Bootstrap cannot be rerun remotely or create a second first-admin.

## HTTP contract

Implement every method in API step 12 with exact path/query/body/result schemas. Only admin list/control endpoints accept target user IDs, after role checks. Personal history routes continue to bind to the caller, even for admins.

## Schema contract

No new tables. Use users, sessions/devices, security_events and retention indexes already present. Add a query index only with an actual demonstrated access pattern; no duplicate run indexes.

## Acceptance

- Normal users/plugin tokens cannot call admin APIs; foreign personal history stays unavailable even to admin identity.
- Disable/revoke takes effect on subsequent token/cookie requests and survives restart.
- Concurrent admins cannot disable/delete the last active admin.
- Keyset pagination has stable ordering/no duplicates and rejects malformed cursors.
- Audit records show actor/subject/action/outcome while logs contain no tokens, credentials or account email.
- Cleanup removes only expired eligible records and preserves active refresh replay evidence and raw observations.
- Full relevant Go/e2e tests, frontend build/lint/browser checks and Swagger regeneration pass.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
