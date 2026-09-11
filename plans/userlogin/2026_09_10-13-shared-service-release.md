# Backup restoration, health checks, and shared-service release

Status: NOT STARTED
Dependencies: 12
Model: `gpt-6-astra`
Reasoning effort: `high`
Estimated scope: L (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-13-shared-service-release.md --tool codex --model gpt-6-astra --effort high
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. High effort covers integration and failure-path verification.

## Outcome

Deliver a recoverable deployment package and a reproducible multi-user release rehearsal. This feature is testable with temporary deployments and backups; it does not authorize publishing the live service.

## Implementation

- Add liveness/readiness/admin health endpoints from API step 13. Read checks only; no health-triggered fetch/score. Readiness requires DB/schema, scheduler and market freshness. Include failure/recovery tests.
- Document one server process, SQLite WAL/busy-timeout/write concurrency, scheduler singleton behavior, and bounded caches/work queues. No multi-replica claim. Use an OS advisory lock/library or deployment singleton mechanism so two schedulers do not accidentally share the journal.
- Provide reverse-proxy configuration (e.g. Caddy) with HTTPS, host validation, secure-cookie preservation, restrictive trusted-proxy handling, no shared caching of personal responses, body limits and credential-query redaction. Document supported SMTP and secret settings outside strategy Config.OperatorKeys.
- Add reproducible backup/restore commands using consistent SQLite backup, encrypted journal artifacts, separate rebuildable market cache handling, and a separately protected deletion log. Never copy a live journal.db alone while ignoring WAL.
- Implement isolated `flip accounts restore-check --backup <path> --deletions <path> --destination <new-path>`: refuse existing destination, restore a copy, reapply deletion receipts, invalidate all restored browser/plugin sessions/action tokens, verify integrity/FKs/schema and emit a safe report. No automatic switch of production paths.
- Define 30-day encrypted backup retention and 35-day deletion receipts; test that restore never revives deleted identities/credentials. Document minimum backup permissions, encryption-key storage and restore ownership.
- Provide deployment configuration validation: canonical HTTPS origin, auth/session/OAuth secrets, SMTP, proxy trust, database paths and backup policy. Fail closed on missing production values. Secrets never appear in YAML user settings, stdout, generated Swagger examples or committed files.
- Add a hermetic multi-user acceptance harness covering website auth, device flow, upload, scoring, decisions, revocation, export, deletion and restore. Reuse current e2e module and fake Wiki API; no new production-only auth bypass/test identity header.
- Define a launch load fixture: 25 users, two linked devices each, 60 polls/user/min, normal 5-minute batches, simultaneous refresh and backups. Measure p95 latency, SQLite busy errors, memory/limiter cardinality, scheduler cadence and fetch count. Record actual hardware/results; failure to meet a chosen operational target blocks public readiness, not data-isolation correctness.
- Document a coordinated proof-of-concept cutover: backup, stop old writers, bootstrap explicit owner, dry-run conversion, convert a copy, validate facts/references/timestamps, convert production by operator, deploy the ported website/CLI/plugin together, verify email, link plugin, import preferences/history, activate HTTPS, then enable registration. No rolling upgrade, old-client grace period, compatibility routes or single-user service mode.
- Rollback uses tested backup plus matching old binary only before accepting new production writes. After accepting writes, prefer forward repair; restoring old backup without reconciling new operator data loses irreplaceable history.

## HTTP contract

Implement GET /health/live, GET /health/ready and GET /api/admin/health with no query/body and documented success/failure types. Verify public tax-config remains global and Swagger remains admin-only. All other API contracts must match their implemented middleware and generated docs.

## Schema contract

No new persistent application tables. Restore uses deletion_receipts, invalidates auth tables and checks all owned FKs. Security cleanup preserves raw observations. Additional operations metadata requires a documented narrowly scoped migration, not personal records copied into market.db.

## Acceptance

- One realistic proof-of-concept fixture converts to the target schema/explicit owner, new user B registers, and all cross-user negative tests pass through compiled HTTP server. Confirm obsolete endpoints/payloads are absent or rejected and normal runtime has no proof-of-concept-format branches.
- Two plugin sessions upload/retry and receive personal recommendations without additional full pipeline calls.
- A → B game login during a partial fill increments capture version; B continues the same offer UUID and uploads completion. A's stale batches are rejected atomically. Same-device reauthorization routes current-epoch events to current ingestion and old-epoch evidence to historical ingestion.
- Takeover preserves terminal-but-uncollected UUIDs; an authoritative slot replacement detaches an offline-collected predecessor without inventing its outcome or blocking recommendations. B's slower clock does not reject continuation; cross-epoch duration samples are excluded and counted. Game logout attempts immediate bounded delivery; network failure, lost acknowledgement and simultaneous takeover retain unacknowledged local evidence.
- Late historical delivery preserves unchanged epoch/event identity without altering current state or double-counting cumulative fills. Unknown UUIDs and contradictory evidence are retained as unresolved. Cross-path retries deduplicate; revoked/foreign devices cannot submit history; export/deletion cover evidence and epoch records.
- Revocation, concurrent refresh, deletion and restore cannot revive access.
- Backup taken during writes is consistent; corrupt/missing-key backup fails safely; restore refuses overwrite; deletion receipts are reapplied before any server can serve restored data.
- Readiness becomes unavailable on stale scheduler/market/DB and recovers; liveness exposes no personal diagnostics.
- Production configuration rejects insecure/missing settings; spoofed proxy headers cannot bypass scheme/IP enforcement.
- Go internal/race/vet/e2e, web build/lint/browser, plugin test/build, Swagger and dependency vulnerability checks pass. Record OS-specific and actual load-test limitations honestly.
- Publish an operator runbook with exact tested commands. Move this plan to done only when the implementation/rehearsal is complete; actual production launch remains an operator action.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
