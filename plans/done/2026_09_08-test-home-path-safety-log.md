# Home Path Test Safety Remediation — progress log

Companion to `plans/done/2026_08_30-test-home-path-safety.md`.

## Change made

`cmd/flip/pipeline_test.go`, subtest `tilde paths resolve the same way
ImportOffers resolves them`: replaced the real-`$HOME` read/write/cleanup
with `t.TempDir()` + `t.Setenv("HOME", tempHome)`, set before the first
call to `offers.ExpandUser`. The fixture is written under that temp home,
`t.TempDir` owns cleanup, and the `t.Skipf("no home directory")` branch is
gone. No other subtest, and no production code (`offers.ExpandUser`,
default RuneLite paths, `touch`, import-gate stamp semantics), was
touched, per the plan's explicit scope limits.

`TestImportGate` and its subtests do not call `t.Parallel`, so `t.Setenv`
is legal here and the temp `$HOME` cannot leak into a concurrently running
sibling test.

## Verification

Run 2026-09-08:

```
go test -count=1 ./cmd/flip -run 'TestImportGate'   # ok  cmd/flip  0.336s
go test -count=1 ./cmd/flip                         # ok  cmd/flip  0.291s
go vet ./...                                        # clean
```

No fixture or golden file changed. The suite no longer reads or writes the
operator's real home directory.

## Status

DONE.
