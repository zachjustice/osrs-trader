# Grade Newer-Schema Assertion Remediation

Status: CONFIRMED.

`e2e/cli_grade_test.go:TestGradeJournalTooNewFails` correctly seeds `PRAGMA user_version = 999` and requires a nonzero process exit. Its final assertion is logically wrong for the documented contract. The condition reports failure only when stdout does not contain `No journaled suggestions found` and stderr does not contain `999`. As a result, the explicitly forbidden empty-journal success message satisfies the assertion. The production guard itself is separately covered in `internal/journal/journal_test.go` and emits a `SchemaVersionError` that names both the stored version and supported schema version. This plan repairs the black-box assertion; it does not propose a journal implementation change.

The e2e contract has three independent parts. `flip grade` must exit nonzero. Its combined output must not claim there are no suggestions, because the command did not successfully open and inspect the journal. Its diagnostic must identify the schema-version mismatch, preferably by mentioning the seeded stored version `999`; exact Go error wording is not part of the CLI contract.

Rewrite the final assertions in `TestGradeJournalTooNewFails` as independent checks. Preserve the existing exit-code assertion. Fail if either stdout or stderr contains `No journaled suggestions found`. Build one combined-output string and require it to contain `999`. The current production error always includes `user_version=999`, so the literal version is a stable, behavior-level signal and avoids a weak disjunction of implementation-specific phrases. Retain stdout and stderr in each failure message.

Do not add another schema-too-new test. The package test owns typed-error fields and migration internals; this e2e test owns compiled CLI behavior. Do not modify `SchemaVersionError`, journal opening, Cobra error propagation, or the seeded schema unless the corrected assertion exposes a genuine production failure.

Implement the assertion correction, run the one e2e test against the normal harness-built binary, and confirm that temporarily replacing the error with the empty-journal message would fail the test. That mutation check is a review technique only and must not be committed.

Validate with the targeted e2e test, the full `e2e` module, and `go test -count=1 ./internal/journal`. No golden files or production source should change.

Recommended assignment: `gpt-5.6-luna` at medium effort. The correction is small, but the agent should preserve the boundary between package-level typed-error testing and black-box CLI diagnostics.
