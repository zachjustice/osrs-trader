# HTTP contracts

Reference, not an executable plan. Describes the target API, including deliberate breaks from proof-of-concept behavior.

## Common rules and types

HTTPS, same-origin deployment, JSON unless stated otherwise. Unlisted query parameters are rejected. `user_id` or `device_id` in a body or query never supplies authority; only administrator paths carry a user ID. UUIDs are strings; run IDs are safe JSON integers. Fields are required unless marked `optional`; `T|null` is present and nullable. Empty lists are `[]`.

Auth levels: `Public` (none), `Browser` (live cookie session), `Verified` (active, email-verified Account), `Plugin` (bearer credential with the route's scope). Account management is Browser-only. A request with both a cookie and a bearer header is 400. API errors are JSON, never redirects.

Errors are `{detail:string, code:string}`. Statuses: 400 malformed/ambiguous transport, 401 bad or revoked authentication, 403 verification/CSRF/scope, 404 missing or foreign (indistinguishable), 409 version/idempotency conflict, 413 oversized, 422 invalid fields, 429 with `Retry-After`, 500 generic, 503 unavailable dependency. Never leak SQL or personal values. Login failure is identical for absent, wrong-password, disabled, and deactivated Accounts; valid pending credentials get a restricted session. Public recovery never reveals Account existence.

Cookie mutations require `X-CSRF-Token` from `GET /api/auth/csrf`. Form-encoded token exchange refuses cookies. No credential in URLs. Personal/auth responses are `Cache-Control: no-store` with `Vary: Cookie, Authorization`. All GETs are read-only.

```text
User = {user_id:string, email:string, display_name:string,
        email_verified:boolean, status:pending|active|deactivated|disabled,
        role:user|admin}
Message = {message:string}
Session = {id:string, kind:browser|plugin, device_id:string|null,
           label:string, created_at_ms:int, last_seen_at_ms:int|null,
           expires_at_ms:int, current:boolean}
Device = {id:string, name:string, created_at_ms:int,
          last_seen_at_ms:int|null, revoked_at_ms:int|null}
```

## Step 03: browser authentication and personal reads

| Method/path | Auth | Body | Success |
| --- | --- | --- | --- |
| GET /api/auth/csrf | Public | none | 200 `{csrf_token}` |
| POST /api/auth/login | Public + CSRF | `{email,password}` | 200 `{user:User}`, rotated cookie |
| POST /api/auth/logout | Browser + CSRF, or Plugin | none | 204; ends only the presenting session |
| GET /api/me | Browser or Plugin | none | 200 `{user:User,auth_kind:browser|plugin,device_id:string|null}` |
| GET /api/sessions | Browser | none | 200 `{sessions:Session[]}`, Browser and Plugin, newest first |
| DELETE /api/sessions/{id} | Browser + CSRF | none | 204; foreign/missing 404 |

Cookie: `__Host-flip_session`, Secure, HttpOnly, SameSite=Lax, Path=/; 24h idle, 30d absolute. At most 20 live sessions per Account. Pending Accounts may use account, profile, password, email, session, and logout routes; everything else is 403 `email_verification_required`, re-evaluated on every request.

Personal routes below need a Verified Browser or the listed Plugin scope. `/api/import` and `GET /api/recommendations` do not exist.

| Method/path | Parameters | 200 response |
| --- | --- | --- |
| GET /api/offers | none | `Offer[]` |
| GET /api/flips | optional `item`, `start_ms`, `end_ms` | `{items:ItemSummary[],totals:Totals}` |
| GET /api/timeseries | optional `start_ms`, `end_ms` | `{days:Day[],unrecognized_income:int,unrecognized_spend:int}` |
| GET /api/top-items | optional `start_ms`, `end_ms` | `{items:TopItem[]}` |
| GET /api/last-buy/{item_id} | positive path int | `{item_id:int,last_buy_price:int|null}` |
| PUT /api/overrides/{uuid} | `{override:not_flip|force_flip|null}` | `{uuid,override}` |

Intervals are half-open `[start_ms,end_ms)`; invalid bounds are 422. Unknown-time cashflow stays separate. Scope before FIFO matching. Duplicate Offers and unresolved evidence never count. Plugin `trades:read` grants reads, `decisions:write` grants overrides.

```text
Offer = {uuid:string,item_id:int,item_name:string,is_buy:bool,price:int,
 qty_filled:int,qty_total:int,slot:int|null,state:string,
 completed_at_ms:int|null,posted_at_ms:int|null,imported_at_ms:int,spent:int|null,
 override:not_flip|force_flip|null}
Lot = {item_id:int,item_name:string,qty:int,buy_price:int,sell_price:int,
 buy_posted_at_ms:int|null,buy_completed_at_ms:int|null,sell_completed_at_ms:int,
 buy_uuid:string,sell_uuid:string,buy_cost:int,tax:int,sell_revenue_net:int,
 profit:int,standing_ms:int|null}
Totals = {qty:int,profit:int,buy_cost:int,tax:int,lot_count:int}
ItemSummary = Totals + {item_id:int,item_name:string,lots:Lot[]}
Day = {date:string [YYYY-MM-DD],flip_profit:int,non_flip_income:int,non_flip_spend:int}
TopItem = Totals + {item_id:int,item_name:string,roi:number|null,
 profit_per_unit:number|null}
```

## Step 04: registration, email, passwords

No query parameters; public routes need CSRF. One-time tokens arrive in link fragments and are submitted in POST bodies; no GET consumes one. Passwords are 15–128 characters, untrimmed, byte-capped before hashing. Verification lasts 24h; reset and email change 30m. A resend supersedes older tokens of the same purpose.

| Method/path | Auth and body | Success |
| --- | --- | --- |
| POST /api/auth/register | Public `{email,password,display_name}` | 202 Message, same for new or existing address |
| POST /api/auth/email/verification | Public `{email}` | 202 generic Message |
| POST /api/auth/email/verify | Public `{token}` | 200 Message; any invalid token 422 `invalid_action` |
| POST /api/auth/password/reset-request | Public `{email}` | 202 generic Message |
| POST /api/auth/password/reset | Public `{token,new_password}` | 204; revokes all sessions |
| PUT /api/me/password | Browser `{current_password,new_password}` | 204; revokes all sessions, clears cookie |
| PUT /api/me/profile | Browser `{display_name}` (1–80) | 200 `{user:User}` |
| POST /api/me/email | Browser `{new_email,current_password}` | 202 generic Message |
| POST /api/auth/email/change-confirm | Public `{token}` | 204; revokes all sessions, notifies old address |

Links use the configured origin, not the request Host. Without mail configuration these routes return 503.

## Step 05: Plugin authorization and Linked devices

Authorization Code + S256 PKCE for the fixed public client `flip-runelite`, with an ephemeral numeric-loopback callback (`http://127.0.0.1:<port>/callback` or `[::1]`). Fixed scopes: `recommendations:read trades:read offers:write decisions:write`. Device names are untrusted labels.

| Method/path | Auth and parameters | Success |
| --- | --- | --- |
| GET /api/auth/authorize | Public; query `response_type=code`, `client_id`, `redirect_uri`, `code_challenge`, `code_challenge_method=S256`, `state`, `device_name`, optional `scope`, optional `requested_device_id` | 200 `{request_id,expires_at_ms}`; a browser navigation redirects to `/authorize` with only `request_id` |
| GET /api/auth/authorize/preview | Verified Browser; query `request_id` | 200 preview of device name, scope, and whether it reauthorizes an owned device |
| POST /api/auth/authorize/approve | Verified Browser + CSRF; `{request_id}` | 303 to the loopback callback with `code` and `state` |
| POST /api/auth/authorize/deny | Verified Browser + CSRF; `{request_id}` | 303 to the loopback callback with `error=access_denied` and `state` |
| POST /api/auth/token | Public; form `grant_type=authorization_code`, `code`, `code_verifier`, `client_id`, `redirect_uri` | 200 TokenResponse; one use per code |
| GET /api/devices | Browser | 200 `{devices:Device[]}` |
| DELETE /api/devices/{id} | Browser + CSRF | 204; soft-revokes the device and all its sessions |

```text
TokenResponse = {access_token:string,token_type:"Bearer",expires_in:43200,
 scope:string}
```

Pending requests live 30 minutes and are rate-limited per client address. The token route refuses cookies, `Authorization`, query strings, JSON, repeated parameters, and any `scope`, `client_secret`, `refresh_token`, or device/owner field; every code-holder failure is one sanitized `invalid_grant`. No refresh token is issued. The credential lives only in Plugin memory; after expiry or restart the Plugin repeats browser authorization with `requested_device_id`. The hint grants nothing: it resolves only within the approving Account, and approval of an owned device restores it. Logout ends one session, never the device.

Every bearer request reloads its access row, session, device, and Account; revocation applies on the next request. Wrong scope is 403 `insufficient_scope`.

## Step 06: Offer ingestion and slots

An Offer's current state is a monotonic merge of all evidence from any of the Account's Linked devices, in any order:

- item, side, typed price, and total quantity are fixed, and slot is set once from null;
- cumulative fill and spend take their furthest value;
- the state moves from open to terminal at most once, and terminal is final;
- `posted_at_ms` and `completed_at_ms` keep their first non-null value;
- departure is permanent and separate from the outcome.

Evidence at or behind current state is acknowledged and changes nothing. Contradicting evidence is stored but unresolved, and excluded from every derived result. No device holds write authority, and late delivery is never rejected for being late.

| Method/path | Auth | Body | 200 response |
| --- | --- | --- | --- |
| POST /api/offers | Plugin `offers:write` | `{offers:Parent[]}` | `{accepted:int,unresolved:int}` |
| POST /api/offer-observations | Plugin `offers:write` | `{batch_id:string,sent_at_ms:int,offers:Parent[],observations:Observation[]}` | `{batch_id,acknowledged_event_ids:string[],unresolved_events:Result[],rejected_events:Result[]}` |
| GET /api/slots | Plugin `trades:read` | none | `{slots:{slot:int,offers:Parent[]}[]}`, exactly 8, ordered 0–7 |

```text
Parent = {uuid:string,origin:posted|adopted|imported,item_id:int,item_name:string,
 is_buy:bool,price:int,qty_filled:int,qty_total:int,slot:int|null,state:string,
 completed_at_ms:int|null,posted_at_ms:int|null,spent:int|null (optional)}
Observation = {event_id:string,offer_uuid:string,offer_seq:int,observed_at_ms:int,
 kind:posted|fill_change|snapshot|terminal|departed,state:string,
 qty_filled:int (optional for departed),spent:int|null (optional)}
Result = {event_id:string,reason:string}
```

**Limits and validation**
- Uploads are limited to 1 MiB, 1,000 Parents, and 5,000 Observations, with no query parameters and no unknown fields.
- Rate limits are 12/min per device (burst 4) and 60/min per Account, shared across both upload routes.
- A malformed envelope or Parent is 422 with nothing committed. A malformed Observation goes in `rejected_events` and is not stored.

**Identity and acknowledgement**
- Each Observation's `offer_uuid` must name a Parent in the same envelope or an Offer the Account already has.
- Event IDs are idempotent per Account. Sequences are device-local, per (Account, device, Offer).
- An identical retry is acknowledged. Reusing an event ID or sequence with different content is rejected and nothing is overwritten.
- Acknowledgement happens after commit and means the evidence was retained, not that it counts toward totals.
- An unresolved event is in both `acknowledged_event_ids` and `unresolved_events`, with reason `identity_mismatch`, `inconsistent_progress`, or `ambiguous_duplicate`.
- 401, 403, 429, and 5xx fail the whole request with no acknowledgements.

**Slot occupancy and pairing**
- An Offer occupies its slot while it has a slot, has not departed, and is not a duplicate. More than one occupant in a slot means a Departure is missing; the reading device observes the slot and reports it.
- `origin=adopted` means the device first found the Offer in a slot at game login and could not continue any listed Offer. The server pairs an adopted Offer one-to-one with a posted or imported Offer that has:
  - the same slot and fixed identity;
  - progress at or behind the adopted Offer's first progress;
  - no departure reported by the device that posted it.
- The earlier-established Offer stays counted, and the other gets `duplicate_of`. With more than one candidate, the new Offer is `ambiguous_duplicate`.
- Two posted Offers, or two adopted Offers, are never paired.

**Timing**
- Timing uses only trusted observations from one device with non-regressing timestamps.
- Raw `observed_at_ms` is preserved, and receipt time is never substituted.
- Cumulative observations are not additive: two observations of 50 filled mean 50 units.

**No local files**
- The shared server reads no local files, and website Refresh only re-issues the caller's GETs.
- The operator's Offer History File is carried over once by a throwaway `go run` script with an explicit Account ID; it has no CLI or HTTP equivalent.

## Step 07: preferences

`GET /api/preferences` (Verified Browser or Plugin `recommendations:read`) returns Preferences. `PUT` (Verified Browser + CSRF) takes a complete PreferencesWrite and returns Preferences; missing or unknown fields are 422, a stale version is 409. Saving does not trigger a pipeline tick.

```text
PreferencesWrite = {version:int,default_horizon_minutes:int,members:bool,
 blacklist_ids:int[],min_profit_per_slot:int,min_net_margin:number,
 display:{theme:system|light|dark,timezone:string},
 notifications:{fills:bool,sound:bool}}
Preferences = PreferencesWrite + {available_horizons:int[],updated_at_ms:int}
```

The horizon must be a configured tier (30/60/240/480). The blacklist holds unique positive IDs, at most 1,000. Profit is 0..2^31-1, and margin is a finite number in 0..1. The timezone must be a valid IANA name. `version` starts at 1. Personal floors may be stricter than global safety floors, never weaker.

## Step 08: recommendations, quotes, decisions

Verified Browser or Plugin. `recommendations:read` covers recommendations and quotes; `decisions:write` covers decisions. Allocation counts current Slot occupancy (terminal-but-uncollected included, duplicates and departed Offers excluded) and known holdings.

`POST /api/recommendations` requires an `Idempotency-Key` UUID header and, from a browser, CSRF.

- **Body:** `{gold:int,slots:int,skip:int[] (optional),holding:int[] (optional),horizon_minutes:int (optional)}`.
  - `gold` is spendable gold after existing commitments, and `slots` is the number of free slots.
  - Never subtract existing commitments twice.
- **Shortlist:** merges the caller's open, held, and recently bought items with the request's exclusions. An empty shortlist still persists a run.
- **Idempotency:** keys are scoped per Account.
  - An identical retry returns the journaled response.
  - Reusing a key with different inputs is 409.
- **Unavailable:** with no fresh tier, or scores older than twice the scheduler interval, return 503 and record no run.

```text
{user_id:string,run_id:int,score_generated_at_ms:int,
 requested_at_ms:int,horizon_minutes:int,preferences_version:int,
 items:ShortlistItem[],remaining_gold:int,remaining_slots:int,open_offers:int}
ShortlistItem = {item_id:int,name:string,buy:int,sell:int,qty:int,
 net_unit:number,e_profit:number,score:number,insta_buy:int|null,insta_sell:int|null,
 last_buy_price:int|null,last_sell_price:int|null,full_qty:int|null,
 remaining_buy_limit:int}
```

`GET /api/quote/{item_id}?horizon=&gold=&slots=` returns a Quote.

- **Inputs:** the bounds match recommendations, and quotes use personal history and preferences.
- **Evaluation:** a per-tick item/tier cache with singleflight and bounded concurrency. A quote never runs the full pipeline.
- **Errors:** 404 for an unknown item, 422 for invalid parameters, 429 for quota, 503 when unavailable.

```text
Quote = {user_id:string,score_generated_at_ms:int,item_id:int,name:string,
 buy:int|null,sell:int|null,qty:int|null,net_unit:number|null,
 e_profit:number|null,score:number|null,full_qty:int|null,live_capped:bool,
 rejected:string|null,insta_buy:int|null,insta_sell:int|null,
 last_buy_price:int|null,last_sell_price:int|null,remaining_gold:int,
 remaining_slots:int,open_offers:int,remaining_buy_limit:int}
```

`POST /api/decisions` takes `{decision_id,run_id,item_id,action:accept|skip,buy,sell,qty,net_unit}`.

- **Success:** 200 `{recorded:bool}`, where `recorded` is false for an identical retry.
- **Conflicts:** reusing an ID with a different payload is 409. An unknown or foreign run, or an item not in that run, is 404.
- **Values:** on-screen values are kept as submitted. Time and provenance are set by the server.

## Steps 09–10: pages and Plugin

No new APIs. Public shells: `/login`, `/register`, `/verify-email`, `/forgot-password`, `/reset-password`, `/confirm-email`, `/reactivate`. `/authorize` requires login before preview or decision. Authenticated: `/`, `/account`, `/account/sessions`, `/account/devices`, `/settings`. Protected navigation redirects 303 to `/login?return_to=<same-origin relative path>`. Login and authorization pages set no-referrer and load no third-party scripts.

At game login, after the eight slots load, the Plugin reads `GET /api/slots` and, per slot:

1. continues the listed compatible Offer with the furthest progress;
2. otherwise continues its own local Offer;
3. otherwise records an `adopted` Offer.

Listed or local Offers it did not continue get `departed`. If the slot read fails, adoption and departures wait for a successful retry. Collection is recorded as `departed` with the final state; game logout records nothing.

## Step 11: personal lifecycle

No query parameters. Mutations are Browser + CSRF; Plugin credentials are denied.

| Method/path | Auth/body | Success |
| --- | --- | --- |
| POST /api/auth/reauth | Browser `{password}` | 204; rotates session; failure 401 generic |
| GET /api/me/export | Verified Browser, reauth within 5m | 200 `application/x-ndjson` attachment `flip-export.ndjson` |
| POST /api/me/deactivate | Verified Browser `{current_password}` | 204; revokes every session, retains data |
| POST /api/auth/reactivation | Public + CSRF `{email}` | 202 generic Message; 30m action |
| POST /api/auth/reactivate | Public + CSRF `{token,password}` | 204; deactivated only; no login; invalid 422 |
| DELETE /api/me | Verified Browser `{current_password,confirmation:"DELETE"}` | 200 `{deleted:true,receipt_id,backup_expiry_at_ms}` |

The export is a manifest record `{type:"manifest",schema_version,exported_at_ms,user_id}`, followed by `{type:<table>,data:<row>}` records:

- users, preferences, runs, suggestions, decisions;
- ge_offers and ge_offer_observations, including unresolved evidence and duplicates;
- flip_overrides and notified_fills;
- device and session metadata.

No hashes, credentials, other Accounts' data, or market data are included. The export streams from one snapshot, at most one per Account at a time. Disabled Accounts cannot self-reactivate. The last active admin cannot deactivate or delete itself (409).

## Step 12: administration

Admin Browser with reauthentication within 5 minutes, and CSRF on mutations. Admins get no implicit access to other Accounts' trades.

| Method/path | Parameters/body | Success |
| --- | --- | --- |
| GET /api/admin/users | optional `limit` 1..100 (50), `cursor` | 200 `{users:User[],next_cursor:string|null}` |
| POST /api/admin/users/{id}/disable | `{reason}` 1..200 | 204; revokes sessions |
| POST /api/admin/users/{id}/enable | `{reason}` | 204; restores active/pending; sessions stay revoked |
| POST /api/admin/users/{id}/revoke-sessions | `{reason}` | 204 |
| GET /api/admin/security-events | optional `limit`, `cursor`, `start_ms`, `end_ms` | 200 `{events:SecurityEvent[],next_cursor:string|null}` |

`SecurityEvent={event_id,occurred_at_ms,actor_user_id|null,subject_user_id|null,event_type,outcome,request_id|null,metadata}`. Metadata is an allowlist. Cursors are validated keyset tokens bound to their filters. An unknown target is 404, an unsafe self or last-admin transition is 409, and a non-admin is 403.

## Step 13: health and release

| Method/path | Auth | Success |
| --- | --- | --- |
| GET /health/live | Public | 200 `{status:"ok"}` |
| GET /health/ready | Public | 200 `{status:"ready"}` or 503 `{status:"not_ready"}` |
| GET /api/admin/health | Admin Browser | 200 `{database:ok|error,scheduler:ok|stale|error,last_score_at_ms:int|null,market_latest_at_ms:int|null,mail_configured:bool}` |
| GET /api/tax-config | Public | 200 `{tax_rate:number,tax_cap_per_item:number,tax_min_price:number,exempt_item_ids:int[]}` |

Readiness requires a migrated database, a fresh scorer, and fresh market data. Health routes never trigger scoring or fetching. Swagger is admin-only. It documents the cookie and bearer alternatives and the CSRF header, and tests verify that the middleware actually enforces them.
