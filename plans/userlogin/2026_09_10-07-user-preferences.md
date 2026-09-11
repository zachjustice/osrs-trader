# Persistent user trading and display preferences

Status: NOT STARTED
Dependencies: 03
Model: `gpt-6-astra`
Reasoning effort: `medium`
Estimated scope: M (implementation, tests, migration/docs where applicable)

```sh
./code-afk.sh 1 plans/userlogin/2026_09_10-07-user-preferences.md --tool codex --model gpt-6-astra --effort medium
```

Read `plans/userlogin/README.md` and its shared schema/API contracts before work. Implement only this feature after its dependencies are COMPLETE. Medium effort fits the bounded CRUD and validation scope.

## Outcome

Store and validate per-user settings through a small versioned API. This increment is independently testable without the scoring refactor; step 08 connects preferences to recommendations.

## Implementation

- Add user_preferences from the schema contract and a scoped repository with optimistic version checks.
- Initialize safe defaults at account creation or first migration. Add `flip accounts import-preferences --user <id> --config <path> --dry-run` and explicit execution without dry-run for the existing owner. Copy only supported personal keys; never paths, strategy constants, gold, or global tier definitions.
- Expose typed GET/PUT preferences from API step 07. Unknown keys, invalid horizons, invalid timezone, oversized/duplicate blacklist IDs and nonfinite margins fail clearly.
- Global allowed tiers and strategy constants remain server-controlled. A preference update may choose a configured tier but cannot add one or trigger evaluation.
- Distinguish personal min-margin/profit defaults from fixed global market safety gates. Store independent JSON display/notification objects with validated fields, not arbitrary settings blobs.
- Initialize settings transactionally with registration once step 04 exists. If implementing before step 04, provide an account-creation service hook and exercise it in tests.
- Add 30 writes/min/user limit and no-store responses.

## HTTP contract

GET /api/preferences has no query/body, returns Preferences. PUT has no query and requires PreferencesWrite including version. GET supports browser and, once step 05 is complete, scoped plugin access; PUT is verified-browser + CSRF only. Schemas, validation bounds, 409/422 responses are explicit in API step 07.

## Schema contract

Add user_preferences (one row per user, version, horizon, members, blacklist, floors, display, notifications, update time). Other tables unchanged.

## Acceptance

- A's preference round-trip leaves B unchanged and survives restart.
- Concurrent PUTs against one version produce one success and one 409; no lost update.
- New users get safe independent copies of defaults; explicit owner YAML import preserves relevant values.
- Invalid/unrecognized fields are rejected; no strategy/paths/gold field is accepted.
- Preference writes call no pipeline or market fetch hook.
- Repository/API tests, vet, e2e and regenerated Swagger pass.

## Completion

Record implementation and test evidence in the companion log. Keep this plan as the current design. After acceptance passes, mark COMPLETE, move the plan and log to `plans/done/`, and commit the feature. Test migration and deployment tooling on isolated fixtures.
