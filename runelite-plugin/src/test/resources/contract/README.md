# Plugin wire contract fixtures

Golden request and response bodies for the authenticated Plugin routes
(the Portfolio routes `POST .../offers`, `POST .../offer-observations`,
`GET .../slots`, `POST .../recommendations`, `GET .../quote/{item_id}`,
`POST .../decisions`, `GET .../last-buy/{item_id}` and `GET .../flips` under
`/api/characters/{character_id}`, and `POST /api/character-detections`) and
the shared `{detail, code}` error body. Every Portfolio response names the
`character_id` it was served for, the detected Character of
`character-detection-response.json`.
Every side checks them, so none can drift alone. The Flips contract includes
the matched lots and, on unfiltered Plugin reads, outstanding purchases.
`FlipStats` reads the fields used by History, Stats and sale guidance.
The server owns the totals and matches.

- `FlipApiClientTest` (Java) asserts the plugin sends exactly each
  `*-request.json` and accepts each `*-response.json`.
- `PluginDtoContractTest` (Java) reflects over the response DTOs and asserts
  each declares exactly the members of its fixtures, with a type that holds
  every value the fixtures show and `@Nullable` wherever one is null.
- `internal/tradelog/web/plugin_contract_test.go` (Go) asserts the server's
  strict decoders accept each `*-request.json` and its response types encode
  exactly each `*-response.json`, and that the server's and the Plugin's
  checks accept each Quote fixture as exactly one variant.
- `e2e/cli_web_plugin_dto_contract_test.go` (Go) drives a compiled `flip web`
  over HTTPS as a bearer-authenticated Plugin and compares what the live
  recommendation, Quote, Decision and Character detection routes actually
  return with these fixtures: the same member set, the same JSON type per member, and null
  only where a fixture shows null.

A fixture spells a member that is a whole number without a fraction
(`"qty": 12000`) and one that may be fractional with one (`"net_unit": 2.5`);
both the Java DTO's type and the live comparison read that spelling.
A member that is `null` in any fixture of one response (the Quote has no
proposal, a capped proposal, one capped to zero quantity, a full proposal and
an exhausted sell-only variant; a detection is assigned, inactive, inactive in
a Reassignment cooldown or needs confirmation) is nullable in that response.

Change a fixture only together with every side.
