# Account identity and controlled bootstrap

Status: NOT STARTED
Dependencies: none
Model: `gpt-6-astra`
Reasoning effort: `high`
Estimated scope: M (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-01-account-bootstrap.md --tool codex --model gpt-6-astra --effort high
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. The selected effort reflects bounded integration with security-sensitive persistence.

## Outcome

Create the account identity foundation and an operator-controlled bootstrap command. This increment is testable through the CLI and repository APIs; it does not expose registration or change live personal HTTP behavior.

Read `internal/journal/journal.go`, `cmd/flip/common.go`, migration fixtures, and `code-afk.sh`. Add `internal/auth` for identity/password services without coupling market storage to accounts.

## Implementation

- Add users, password_credentials, security_events, and bootstrap_state exactly as described in schema contract step 01. Use the current journal pool and version guard.
- Implement Argon2id through x/crypto with versioned hash encoding, independent random salts, constant-time comparison, bounded password input and hashing concurrency. Start with explicit Argon2id parameters (64 MiB, 3 iterations, parallelism 1, 16-byte salt, 32-byte output); measure deployment latency and record any justified adjustment. Verification of unknown users executes a dummy hash path.
- Add `flip accounts bootstrap --email <email> --display-name <name> --password-stdin`. Read password only from stdin/terminal, never a command argument or log. Create exactly one initial administrator under a transaction; fail closed on repeat/concurrent bootstrap. Return only user ID and setup status. Do not create an HTTP bootstrap endpoint.
- Bootstrap proves operator control, not email ownership: leave the account pending email verification. Step 04 sends verification. Operator CLI commands can select this explicit owner even while pending.
- Add `flip accounts list --json` for local operator selection: output `{users:[{user_id,email,display_name,status,role}]}`. It does not output hashes.
- Define typed Principal/UserID and error types now. Do not add an implicit default identity to request context.
- Use security-event insertion in the same transaction as bootstrap and credential writes. Redact failures.
- Explicit operator bootstrap may prepare identity tables on the proof-of-concept database for step 02's conversion, without modifying trade records. Keep this setup path separate from normal application startup; it does not establish an old-schema runtime support obligation. Do not configure public hosting.

## HTTP contract

No new or changed endpoints. Browser login is step 03.

## Schema contract

New tables: users, password_credentials, security_events, bootstrap_state. All seven personal v6 tables retain their original shape in this step. See `contracts/schema.md` step 01 for complete fields, constraints, and indexes.

## Acceptance

- Fresh DB bootstrap and explicit setup on the actual proof-of-concept schema produce the same account identity records; setup leaves source trade records intact. Broad historical-version runtime compatibility is not a requirement.
- Parallel bootstrap calls produce exactly one admin; rerun does not create another or change credentials.
- Same normalized email cannot create two accounts; display names may repeat.
- Password hashes differ for equal passwords with different salts; correct/incorrect verification and parameter upgrade paths work.
- Command output/errors/security events contain no password or hash.
- Full Go tests, vet, and CLI e2e tests pass. Dependency versions and hash latency evidence are in the log.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
