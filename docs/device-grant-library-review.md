# Device-grant library review (issue #88)

This is the recorded evidence for the dependency gate issue #88 set: pin a
reviewed Fosite revision, prove it can drive RFC 8628 against a real SQLite
adapter over the step-05 journal repositories, and prove it can be stopped
from serializing raw credentials or leaking unsanitized library errors --
**or** close by recording why no reviewed revision passes and re-plan the
remaining tickets against a hand-rolled implementation.

Reviewed on 2026-09-26 against `github.com/ory/fosite`, on this repository at
commit `63ba802` (Go 1.26.7, darwin/arm64).

## Outcome

**The gate failed. `flip` will not depend on Fosite; steps 05's protocol
layer is hand-rolled on top of `internal/journal`'s step-05 repositories.**

The decision is recorded as
[`docs/contexts/accounts/adr/0001-hand-roll-the-device-grant.md`](contexts/accounts/adr/0001-hand-roll-the-device-grant.md).
Nothing was added to `go.mod`; the measurements below were taken in a
throwaway working tree and reverted.

Two of the gate's three questions passed and one failed, which is why the
record matters more than the verdict:

| Gate question | Answer |
| --- | --- |
| Can raw credentials be kept out of generic storage? | **Yes.** Fosite hands storage only opaque *signatures* and a `Sanitize`d requester; a hand-enumerated adapter never sees a plaintext credential. |
| Can library errors be sanitized? | **Yes.** Every protocol failure is a `*fosite.RFC6749Error` with a stable `ErrorField`, and debug text is off by default. |
| Does the library expose the hooks the protocol needs, on this toolchain, against a real SQLite adapter? | **No, not at an acceptable cost.** No release implements RFC 8628; the only revision that does has no clock seam, requires a transaction model the journal cannot supply without reopening step 05, and links `testing`, testify, gomock, gRPC, protobuf and two tracing exporters into the `flip` binary. |

## 1. No release implements RFC 8628

```sh
go list -m -versions github.com/ory/fosite   # … v0.48.0 v0.49.0 (latest tag)
ls $(go env GOMODCACHE)/github.com/ory/fosite@v0.49.0/handler/
# oauth2/ openid/ par/ pkce/ rfc7523/ verifiable/   -- no rfc8628/
gh api "repos/ory/fosite/commits?per_page=8" --method GET \
  --jq '.[]|{sha:.sha[0:12],date:.commit.committer.date,msg:(.commit.message|split("\n")[0])}'
```

- `v0.49.0`, the newest tag, contains no `handler/rfc8628` and no occurrence
  of the string `device_code` anywhere in the module.
- RFC 8628 landed on `master` in `2b393b6b38df`, **2025-02-03** ("Implement
  RFC 8628 (#826)").
- `master` has not moved since `a5f0b09bf31c`, **2025-07-03**, and no tag has
  been cut since. That is 20 months with the feature unreleased and 14 months
  with no commits at all, as of this review.
- The only pinnable candidate is therefore the pseudo-version
  `v0.49.1-0.20250703093431-a5f0b09bf31c`. Issue #88 permits a "reviewed
  revision", so this is not disqualifying by itself -- but it means owning an
  unreleased snapshot of somebody else's branch on the credential path, with
  no upstream release to track a fix to.
- There is no maintained alternative: `github.com/ory/fosite/v2` does not
  exist as a module, and the most-starred fork of `ory/fosite` has two stars.

## 2. What the dependency puts in the `flip` binary

Measured by adding the pinned revision plus a `cmd/flip` file importing
`fosite`, `handler/oauth2`, `handler/rfc8628` and `storage`, then reverting:

| | before | with Fosite |
| --- | --- | --- |
| packages in `go list -deps ./cmd/flip` | 353 | 606 |
| `bin/flip` size | 34 MB | 44 MB |
| `go.mod` require lines | — | +62 |
| `go.sum` lines | 238 | 944 |

Two import chains explain most of it, and neither is optional:

- `github.com/ory/fosite` imports `github.com/ory/x/otelx` for one
  `otelx.End(span, &err)` convenience call
  (`access_request_handler.go:13`, and five more files). `otelx` pulls in
  `ory/x/logrusx`, `sirupsen/logrus`, `gobuffalo/pop/v6/logging`, the
  OpenTelemetry SDK, and the **Jaeger, Zipkin and OTLP exporters**, which
  pull in gRPC, protobuf and `genproto`.
- `handler/rfc8628/token_handler.go` imports `github.com/ory/fosite/storage`
  for `storage.MaybeBeginTx`; `storage/memory.go:16` imports
  `github.com/ory/fosite/internal`, the package of generated gomock mocks.
  So **`testing`, `github.com/stretchr/testify/require`,
  `go.uber.org/mock/gomock` and `go-spew` are linked into the production
  `flip` binary**, confirmed in the real build graph:

  ```sh
  go list -deps ./cmd/flip | grep -E 'fosite/internal|testify|gomock|^testing$'
  ```

This repository is not indifferent to its build graph. The `replace
golang.org/x/tools => v0.47.0` directive in `go.mod` exists, with a
twenty-line justification, because one transitive bump made a package-level
initializer call `os.MkdirAll` at process start. `testing` plus a mocking
framework plus two tracing exporters plus gRPC, in a research CLI, is a
larger version of the same objection.

What did **not** break, recorded so the failure is not overstated:

- `go vet ./...`, `go build -o bin/flip ./cmd/flip` and `go test
  ./internal/...` all pass with the dependency in the graph.
- The `x/tools` pin is not regressed: MVS still resolves `x/tools v0.48.0`
  in the require block and the existing `replace` still governs the build.
- No process-start filesystem side effect. With `HOME` pointed at an empty
  directory, running the Fosite-linked `flip` leaves that directory
  byte-identical, so the e2e assertions that a refused or `--dry-run`
  `accounts migrate-owner` touches nothing are unaffected.

## 3. Vulnerability scan

```sh
govulncheck ./...
```

| | reachable | in imported packages | in required modules |
| --- | --- | --- | --- |
| baseline | 0 | 1 | 5 |
| with Fosite at its natural resolution | **3** | 17 | 26 |
| with Fosite plus three manual pins | 0 | 3 | 5 |

The three reachable findings at natural resolution are
`GO-2026-6348` (gRPC HTTP/2 memory exhaustion), `GO-2026-4945` (go-jose JWE
decryption panic) and `GO-2026-4394` (OpenTelemetry SDK arbitrary code
execution via PATH hijacking) -- the last reachable from `fosite.init`, so
unconditionally at every process start.

They are remediable, and that is the point: clearing them needs explicit
`require`s for `go-jose/v3 v3.0.5`, `otel`/`otel/sdk v1.44.0` and `grpc
v1.83.1`, none of which the pinned revision asks for. Because upstream has
not released in over a year, keeping that list current would be ours
permanently, for a dependency we would be using through four hand-written
adapters.

## 4. No clock seam

Issue #88 requires the integration test to drive the flow "using … a
controllable clock". Fosite reads the wall clock directly, with no injection
point:

- `handler/rfc8628/auth_handler.go:57-58` — the device and user code
  expiries written into the session come from `time.Now().UTC()`.
- `handler/rfc8628/strategy_hmacsha.go:56,59,83,87` —
  `ValidateDeviceCode`/`ValidateUserCode` compare against
  `time.Now().UTC()`, so `expired_token` cannot be produced by advancing a
  fake clock.
- `handler/rfc8628/token_handler.go:125,190,194` and
  `handler/oauth2/flow_refresh.go:107,111,158` — access and refresh token
  expiries, and the `expires_in` the client is told, likewise.

The strategies are interfaces, so the validation half is replaceable. The
handler half is not: the expiry instants Fosite writes into the session it
hands storage are wall-clock values. An adapter driven by a fake clock would
have to overwrite them with its own -- at which point the library is no
longer making the protocol's timing decisions, and the test is not testing
the library's.

This matters beyond testing. #92 and #94 require exact-boundary behaviour --
`expires_in:600` exactly, no refresh issued inside the last access lifetime
of a family's absolute expiry, "pinned with exact-boundary tests that do not
sleep". None of that is expressible against a library that reads
`time.Now()` inline.

## 5. The storage contract does not fit the step-05 repositories

Issue #88's second criterion is that the adapter write "only through the
journal repositories from the persistence ticket". Method by method, against
`internal/journal/device_grants.go` and `internal/journal/plugin_credentials.go`:

| Fosite storage method | What it needs | What step 05 provides |
| --- | --- | --- |
| `CreateDeviceAuthSession(ctx, deviceCodeSig, userCodeSig, req)` | persist digests the *library* minted | `DeviceAuthorizations.Create` mints its own codes and returns the plaintexts; there is no digest-accepting entry point |
| `GetDeviceCodeSession(ctx, sig, session)` | rehydrate a full `fosite.DeviceRequester` | the projection `Grant`; no request id, requested/granted audience, or per-token-type expiry map |
| `InvalidateDeviceCodeSession(ctx, sig)` | invalidate the grant alone | `Consume`, which resolves the owner and is the same statement `Exchange` needs inside its transaction |
| `CreateAccessTokenSession(ctx, sig, req)` | insert an access digest alone | only `Exchange`/`Rotate`, which insert session + refresh + access together |
| `CreateRefreshTokenSession(ctx, sig, accessSig, req)` | insert a refresh digest alone | as above |
| `RotateRefreshToken(ctx, requestID, sig)` | mark a refresh spent, keyed by request id | `Rotate`, keyed by the presented token, which also mints and inserts the successor pair |
| `GetRefreshTokenSession` / `GetAccessTokenSession` | rehydrate a requester from a digest | no bearer lookup exists at all (that is #93's) |
| `RevokeRefreshToken(ctx, requestID)` / `RevokeAccessToken(ctx, requestID)` | revoke a family by *Fosite's request id* | `Revoke` takes `(UserID, SessionID)`; `plugin_sessions` has no column for a foreign request id |
| `storage.Transactional` (`BeginTX`/`Commit`/`Rollback` through `context`) | a transaction the library opens and the adapter finds in the context | every journal method owns its transaction (`withImmediateTx`) and no handle leaves the package (`internal/dbboundary` proves it) |

Three consequences, in increasing order of seriousness:

1. Every "create" method would need a new digest-accepting entry point in
   `internal/journal`. Acceptable in itself -- plaintext would live in the
   strategy instead of the repository, which is no worse.
2. The fields Fosite needs to rehydrate a requester, but the schema does not
   have, would go in `library_data_json`. That column exists for exactly
   this, but the result is that protocol state lives in a JSON bag rather
   than in typed columns, which is the shape the no-plaintext rule is
   hardest to keep.
3. Atomicity inverts. Fosite's token endpoint calls
   `InvalidateDeviceCodeSession` + `CreateAccessTokenSession` +
   `CreateRefreshTokenSession` as three writes inside a transaction *it*
   begins; if the adapter does not implement `storage.Transactional`,
   `MaybeBeginTx` is a silent no-op and those are three separate commits.
   Step 05 deliberately makes them one (`Exchange` consumes the grant and
   opens the family together, and rolls the consumption back on any later
   failure), and #92 restates that as an acceptance criterion: "Exchange runs
   in one transaction that rechecks … creates … marks the authorization
   consumed; and records a safe security event", with "no token-bearing
   response … emitted until that transaction commits, proven by failure
   injection after each intended write". Satisfying Fosite here means
   exposing a journal-owned unit of work and rewriting the step-05 layer
   around it, one day after it landed.

Independently: Fosite decides `authorization_pending` versus `access_denied`
by *reading* the grant (`token_handler.go`'s `session()` switches on
`GetUserCodeState()`), whereas step 05 exposes only the atomic
`Consume`. That difference is real work either way, and it is now pinned as a
test -- see below.

## 6. What would have been left of the library

After a custom `RFC8628CodeStrategy` and access/refresh strategies (forced by
`internal/auth`'s digest formats and by §4), a fully hand-enumerated storage
adapter (§5), journal-owned transactions (§5), our own lifetimes, scope
canonicalization, rate limits and security events (#89–#96), and our own
error translation (§7), Fosite would still supply: form parsing for two
endpoints, public-client authentication, the pending/denied/expired state
machine, and refresh-reuse detection. The last two `device_authorizations`
and `plugin_refresh_tokens` already implement, with the exactly-one-winner
and family-revocation tests to prove it.

## 7. What passed, recorded for the hand-rolled implementation

These findings are worth keeping because the hand-rolled code has to match
them, not because they rescue the dependency.

- **Storage never sees a raw credential.** Fosite passes storage the
  *signature*, never the code: `CreateDeviceAuthSession(ctx,
  deviceCodeSignature, userCodeSignature, …)`. Our equivalent is already
  stronger, since `internal/auth`'s types refuse to render or marshal a
  plaintext at all.
- **`Sanitize` is not a whitelist of nothing.** `Request.Sanitize`
  (`request.go:162-181`) always keeps `grant_type`, `response_type`, `scope`
  and `client_id` regardless of the argument, and copies the `Client` and
  `Session` pointers wholesale. A generic adapter that serialized the
  sanitized requester -- which is what `storage/memory.go` does -- would
  persist part of the request body and whatever the session type happens to
  carry. Enumerating columns by hand is what prevents that, in any
  implementation.
- **Errors are sanitizable.** Protocol failures are `*fosite.RFC6749Error`
  values with a stable `ErrorField` (`authorization_pending`, `slow_down`,
  `access_denied`, `expired_token`, `invalid_grant`, …), and the debug field
  is withheld unless `SendDebugMessagesToClients` is set. The hint field,
  however, interpolates request values (`WithHintf("… scope '%s' …")`), so
  the safe rule for our own errors is to map to a code and emit our own
  message -- which is what `internal/journal`'s typed errors already allow.

## 8. What this leaves the remaining tickets

`#89`–`#99` were written against our own storage semantics already (#92's
acceptance criteria describe `PluginCredentials.Exchange`, #94's describe
`Rotate`), so the re-plan is small in scope and specific in content:

1. **Implement RFC 8628 directly** in the web layer over
   `Journal.DeviceAuthorizations` and `Journal.PluginCredentials`. There is
   no adapter, no `library_data_json` payload, and no OAuth dependency;
   `plans/userlogin/README.md`'s library policy is updated to say so.
2. **Add a device-code-holder status read** (#92). `Consume` collapses
   pending, denied, expired, consumed, unknown and malformed into one error
   on purpose, so the token endpoint cannot derive RFC 8628's distinct
   answers from it. It needs a read that distinguishes them *for the holder
   of the device code only*, so the endpoint does not become an oracle for
   anybody else's grant. Pinned by
   `TestUnconsumableGrantReasonsAreIndistinguishableAtTheStorageLayer`.
3. **Add a bearer-validation read** (#93). Nothing in step 05 looks a Plugin
   access token up; the check must consult the access digest, its session's
   `revoked_at_ms` and absolute expiry, the Linked device, and the Account's
   status, per schema.md's "Check account, device, and family state on every
   bearer request".
4. **Keep `library_data_json` empty.** The column stays, with
   `normalizeEmptyLibraryData`'s "`{}` only" rule intact, because the only
   thing that would have written to it was the adapter this review rejected.
   Removing it is a schema change nothing currently needs; widening it still
   requires a deliberate migration, and
   `TestStepFiveTablesPersistOnlyEnumeratedNonSecretFields` now fails if
   either happens by accident.
5. **Keep the credential-containment and sanitization proofs** that the
   adapter's integration test was going to carry. They live in
   `internal/journal/device_grant_protocol_test.go` and
   `internal/auth/device_test.go`'s
   `TestDeviceCredentialsAndDigestsAreReproducibleFromAFixedEntropySource`:
   the full grant-to-rotation drive across multiple pools on a controllable
   clock, a schema-discovered scan proving no stored column anywhere holds a
   raw credential, the enumerated-field expectation for all four step-05
   tables, and the assertion that no storage error echoes a credential or an
   address.

## Limitations of this review

- No adapter was written. The §5 findings are derived from the pinned
  revision's interface definitions and handler bodies, cited by file and
  line so they can be checked without rebuilding the experiment; they are
  not the output of a compiled spike.
- The measurements in §2 and §3 were taken on darwin/arm64 with Go 1.26.7.
  Package counts and binary size will differ on another platform; the import
  chains will not.
- `govulncheck`'s database is a moving target. The counts above are from
  2026-09-26 and are evidence about the shape of the exposure, not a
  standing claim about any particular advisory.
