# Swagger Runtime Reachability Test Plan

Status: CONFIRMED.

`internal/tradelog/web/docs_contract_test.go` verifies that checked-in `swagger.json`, `swagger.yaml`, and the document embedded in `docs.go` are valid and aligned. It does not invoke `Server.routes`. `internal/tradelog/web/web.go` registers `GET /swagger/` through `httpSwagger.WrapHandler` and relies on a blank import of the generated docs package for runtime registration. No black-box test requests `/swagger/index.html` or `/swagger/doc.json`. Removing the route, the handler dependency, or the side-effect import can therefore leave artifact tests green while the documented URLs fail in the compiled `flip web` binary.

The contract is runtime reachability, not another full OpenAPI conformance comparison. A real `flip web` process must answer `GET /swagger/index.html` with the Swagger UI and `GET /swagger/doc.json` with a parseable Swagger document containing documented paths. Detailed equality among generated files remains the responsibility of `TestSwaggerArtifactsAreValidAndAligned`.

Add one e2e test in `e2e/api_misc_test.go` or a focused `e2e/api_swagger_test.go`. Start the normal subprocess with `harness.Workdir.StartServer`; no market fixture or completed scheduler tick is required. Request `/swagger/index.html`, require status 200, and require a small stable UI marker such as `Swagger UI` in the HTML so an unrelated 200 response cannot satisfy the test. Request `/swagger/doc.json`, require status 200, decode it as JSON, require `swagger` to equal `2.0`, and require a nonempty `paths` object. Do not enumerate every route or compare the response byte-for-byte with the checked-in file; that would duplicate the package contract test and make generation formatting part of an e2e contract.

No production code should change if the finding is only a coverage gap. If the new test reveals that `httpSwagger` redirects one of these exact documented URLs, follow redirects through the existing HTTP client and assert the final response. Do not weaken the test to request only `/swagger/`, because the root instructions explicitly promise the index and raw document URLs.

Implement the single runtime test, run it against the harness-built binary, then run the existing docs artifact contract. No Swagger regeneration is expected because neither annotations nor response models change.

Validate with the targeted e2e Swagger test, `go test -count=1 ./internal/tradelog/web -run TestSwaggerArtifactsAreValidAndAligned`, the full e2e module, and `go vet ./...`.

Recommended assignment: `gpt-5.6-luna` at medium effort. This is a narrow black-box route-registration guard with no intended production or generated-code changes.
