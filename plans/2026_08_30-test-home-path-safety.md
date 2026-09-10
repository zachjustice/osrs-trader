# Home Path Test Safety Remediation

Status: DONE. Implemented 2026-09-08; see `test-home-path-safety-log.md`.

`cmd/flip/pipeline_test.go` tests tilde expansion by resolving the process's real home directory, writing `~/.flip-import-gate-test.json`, and removing that path in cleanup. `touch` truncates an existing file. If the operator already has a file with that name, the test destroys its contents and later deletes it. The test also violates hermetic test expectations and fails in environments that allow writes only inside the repository or a temporary directory. The production behavior under test is valid: `internal/tradelog/offers.ExpandUser` uses `os.UserHomeDir`, and the default offer-history paths are tilde-prefixed.

Keep the existing behavioral contract. A tilde-prefixed path passed to `importGate.changed` must resolve exactly as `offers.ExpandUser` resolves it, and a modification to the expanded file must reopen the gate. Only the test setup is wrong; no production implementation change is required.

In the `tilde paths resolve the same way ImportOffers resolves them` subtest, create a temporary home with `t.TempDir()` and call `t.Setenv("HOME", tempHome)` before the first call to `os.UserHomeDir` or `offers.ExpandUser`. Build the real path beneath that directory, write the fixture there, and retain the existing expansion and change-detection assertions. Remove the explicit cleanup that deletes the named home file; `t.TempDir` owns cleanup. Do not retain the `t.Skipf("no home directory")` path, because the test supplies its own home and absence of a host account is no longer relevant.

Do not add a second ExpandUser unit test. The current subtest already covers the critical integration between tilde expansion and the import gate, including the mtime transition that originally motivated it. Do not change `offers.ExpandUser`, the default RuneLite paths, `touch`, or import-gate stamp semantics as part of this work.

Implement the isolated test setup first, run the targeted subtest, and inspect the test process's resolved path if it fails. The path must be strictly below the temporary directory. Then run all `cmd/flip` tests under the normal workspace sandbox to prove the suite no longer needs access to the operator's home.

Validate with `go test -count=1 ./cmd/flip -run 'TestImportGate/tilde_paths_resolve'`, `go test -count=1 ./cmd/flip`, and `go vet ./...`. No fixture or golden file should change.

Recommended assignment: `gpt-5.6-luna` at medium effort. This is a contained test-safety correction whose main requirement is careful ordering of environment setup before home resolution.
