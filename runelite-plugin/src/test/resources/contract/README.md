# Plugin wire contract fixtures

Golden request and response bodies for the authenticated Plugin routes
(the Portfolio routes `POST .../offers`, `POST .../offer-observations`,
`GET .../slots`, `POST .../recommendations`, `GET .../quote/{item_id}`,
`POST .../decisions`, `GET .../last-buy/{item_id}` and `GET .../flips` under
`/api/characters/{character_id}`, `POST /api/character-detections` and
`GET /api/preferences`) and the shared `{detail, code}` error body. Every
Portfolio response names the `character_id` it was served for, the detected
Character of `character-detection-response.json`.
Every side checks them, so none can drift alone. `last-buy-response*.json`
and `flips-response.json` have no Java DTO yet; the Go server
and the live e2e comparison hold them. `preferences-response.json` has none
either: the plugin reads only `default_horizon_minutes`, and the Go server
holds the rest:

- `FlipApiClientTest` and the other client tests beside it (Java) assert the
  plugin sends exactly each `*-request.json` and accepts each
  `*-response.json`.
- `PluginDtoContractTest` (Java) reflects over the response DTOs and asserts
  each declares exactly the members of its fixtures, with a type that holds
  every value the fixtures show and `@Nullable` wherever one is null.
- `internal/tradelog/web/plugin_contract_test.go` (Go) asserts the server's
  strict decoders accept each `*-request.json` and its response types encode
  exactly each `*-response.json`.
- `e2e/cli_web_plugin_dto_contract_test.go` (Go) drives a compiled `flip web`
  over HTTPS as a bearer-authenticated Plugin and compares what the live
  recommendation, Quote, Decision, Character detection and preferences routes
  actually return with these fixtures: the same member set, the same JSON
  type per member, and null only where a fixture shows null.

A fixture spells a member that is a whole number without a fraction
(`"qty": 12000`) and one that may be fractional with one (`"net_unit": 2.5`);
both the Java DTO's type and the live comparison read that spelling.
A member that is `null` in any fixture of one response (the Quote has a
plan and a no-plan variant; a detection is assigned, inactive, inactive in
a Reassignment cooldown or needs confirmation) is nullable in that response.

Change a fixture only together with every side.
