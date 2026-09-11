# Personal data export, deactivation, and deletion

Status: NOT STARTED
Dependencies: 09, 10
Model: `gpt-6-astra`
Reasoning effort: `xhigh`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-11-account-privacy.md --tool codex --model gpt-6-astra --effort xhigh
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The effort covers cross-cutting state, concurrency and data-isolation invariants.

## Outcome

Provide complete account lifecycle controls without resurrecting personal data through retries, caches, or backups.

## Implementation

- Add reauthentication, export, deactivate/reactivate, and delete endpoints in API step 11, plus account-page controls.
- Recent reauth uses existing password verification and SCS rotation. Deactivation revokes all sessions immediately and preserves personal data. Self-reactivation requires email proof and password; disabled accounts stay disabled.
- Stream an explicit allowlisted NDJSON export from a consistent read snapshot with cancellation and bounded concurrency. Include stored spent/raw observations and ownership times; exclude all hashes/tokens/session payloads and other users.
- Add deletion_receipts; delete transaction revokes access and erases every user-owned table, including device/library/session payloads and preferences. Handle FK order explicitly. No orphan rows, pooled-user caches, pending email actions or credential files remain server-side.
- Null security-event actors/subjects and remove identifying metadata. Persist the minimal deletion receipt for 35 days, with an explicit privacy explanation about encrypted 30-day backup retention.
- Publish committed receipts into a separately durable protected deletion log before reporting deletion success. Use an idempotent outbox-style retry from receipts on failure; credentials/data remain deleted even if log publication needs retry. The restore plan consumes this log. Do not store email/trades in it.
- Serialize deletion and personal writes/revocation so a request that began earlier cannot recreate records after deletion. FK/account-status checks remain necessary at commit.
- Invalidate personal caches and terminate in-flight export/update work. Browser clears account state. Plugin gets 401 and retains old-owner local partitions without sending them.
- Protect last active admin from self-deactivation/deletion. Do not let password reset reactivate an admin-disabled account.
- Document local plugin files and prior downloaded exports are outside server erasure: provide a local removal action with explicit user confirmation and exact partition target; deleting a server account does not silently erase local forensic history.

## HTTP contract

Implement API step 11: POST auth/reauth, GET me/export (NDJSON schema and attachment headers), POST me/deactivate, POST auth/reactivation and auth/reactivate, DELETE me. No query params; password/token/confirmation body requirements and exact success schemas are in the shared API contract.

## Schema contract

Add deletion_receipts; users.status already supports deactivated/disabled. All owned tables and account actions already have FKs. Security-event references SET NULL. Backup and deletion-log retention are specified in schema steps 11–13.

## Acceptance

- Export contains all A's personal records including nulls/spent, zero B data, and no auth secrets.
- Export pagination/streaming cannot drift across concurrent writes; canceled download releases its snapshot.
- Deactivation immediately stops cookies/tokens/uploads; valid reactivation restores only self-deactivated users.
- Delete A with data in every table; assert no owned live rows or usable credentials remain, B and market cache are unchanged.
- Concurrent upload/refresh/decision versus deletion cannot resurrect A.
- Deletion log failure is retryable, does not restore account data, and never returns a false durable-success receipt.
- Last-admin protections and generic public recovery results have tests.
- Full Go/e2e and browser tests pass. Use disposable accounts/DBs only.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
