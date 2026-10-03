# Plugin wire contract fixtures

Golden request and response bodies for the authenticated Plugin routes
(`POST /api/offers`, `POST /api/offer-observations`, `GET /api/slots`).
Both sides check them, so neither can drift alone:

- `FlipApiClientTest` (Java) asserts the plugin sends exactly each
  `*-request.json` and accepts each `*-response.json`.
- `internal/tradelog/web/plugin_contract_test.go` (Go) asserts the server's
  strict decoders accept each `*-request.json` and its response types encode
  exactly each `*-response.json`.

Change a fixture only together with both sides.
