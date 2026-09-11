# HTTP contracts

Reference, not an executable plan. Numbered plans identify which contracts they implement. This file describes the final API, including deliberate changes from existing behavior.

## Common rules and types

HTTPS and same-origin web deployment. JSON bodies/responses unless explicitly form-encoded or downloadable. Unlisted query parameters are not supported; `user_id` or `device_id` in a body/query never supplies authority. Reject them on new write DTOs. Path user IDs exist only in administrator endpoints. UUID identifiers are strings; run IDs remain JSON integers, bounded to the JavaScript safe-integer range. All schema fields are required unless marked `optional`; `T|null` is a present nullable field. Empty lists are `[]`.

`Public` means no login; `Browser` means a live cookie session; `Verified` means a verified active account; `Plugin` means bearer access token with endpoint scope. Account management is browser-only. Reject requests supplying both cookie authentication and bearer authentication, even for the same user, with 400. A public endpoint must not infer account identity from untrusted parameters. API errors are JSON, never redirects.

For non-OAuth failures use `{detail:string, code:string}`: detail is a safe human-readable message and code is the machine-readable discriminator. Port all clients to this contract. Standard statuses: 400 ambiguous/malformed transport, 401 invalid/expired/revoked authentication, 403 verified account/CSRF/scope required, 404 missing or foreign-owned object (indistinguishable), 409 version/idempotency conflict, 413 oversized body, 422 invalid fields, 429 rate limit with `Retry-After` seconds, 500 generic internal error, 503 unavailable dependency/cache. Do not expose SQL/errors containing personal values. Absent accounts, wrong passwords, disabled accounts and deactivated accounts receive the same login failure. Valid credentials for pending accounts create a restricted browser session. Public recovery requests never reveal account existence or status. Field errors may explain syntax.

Cookie mutations including login, logout, registration, token approval, and recovery require `X-CSRF-Token` from `GET /api/auth/csrf`. Token acquisition endpoints using form-encoded public-client grants do not accept browser cookies and do not use cookie identity. No credential in URLs. Set `Cache-Control: no-store` on personal/auth responses and `Vary: Cookie, Authorization` as applicable. No shared proxy cache for personal APIs. Recommendation creation uses POST because it writes the journal; all GET routes are read-only. Only `/assets/*`, account page shells, `/api/tax-config`, explicit auth entry points, and liveness are public.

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

## Step 03: browser authentication and existing personal routes

| Method/path | Auth | Query/body | Success |
| --- | --- | --- | --- |
| GET /api/auth/csrf | Public | No query/body | 200 `{csrf_token:string}`; secure pre-auth CSRF cookie |
| POST /api/auth/login | Public + CSRF | No query; `{email:string,password:string}` | 200 `{user:User}` and rotated browser cookie |
| POST /api/auth/logout | Browser + CSRF; later Plugin | No query/body | 204; invalidate current browser session and expire cookie, or current plugin family |
| GET /api/me | Browser; later Plugin | No query/body | 200 `{user:User,auth_kind:browser|plugin,device_id:string|null}` |
| GET /api/sessions | Browser | No query/body | 200 `{sessions:Session[]}`; only active sessions of caller |
| DELETE /api/sessions/{id} | Browser + CSRF | `id` path string, no query/body | 204; revoke own browser session or plugin family; foreign/missing 404 |

Browser session defaults: Secure, HttpOnly, SameSite=Lax, Path=/, `__Host-flip_session`, no Domain; 24h idle and 30d absolute expiry. Session management never returns tokens. Login rotates pre-auth state and clears any previous account's client data. CSRF cookie is separately named/configured by the CSRF library. Limit session lists by a maximum 20 active browser/plugin families per account; reject new sessions at the limit with a generic recoverable message after valid credentials, rather than returning an unbounded list.

Pending accounts may use browser account/profile/password/email/session endpoints and logout. Personal trading APIs, preferences, device approval and administrative actions require an active verified account and return 403 `email_verification_required` for a pending session. Successful verification upgrades access on the next request by reading current account status.

Target read/write contracts below require Verified Browser auth, or Plugin scopes once step 05 is installed. During development, target uploads and recommendation/quote routes may return authenticated 503 until steps 06/08 implement them. Remove /api/import and GET /api/recommendations; do not retain compatibility handlers. Port clients and tests to the target contracts before release.

| Method/path | Parameters and request | 200 response |
| --- | --- | --- |
| GET /api/offers | No query/body | `Offer[]`, caller's records only |
| GET /api/flips | Optional `item` exact-name string, `start_ms`/`end_ms` Unix milliseconds; no body | `{items:ItemSummary[],totals:Totals}` |
| GET /api/timeseries | Optional `start_ms`/`end_ms` Unix milliseconds; no body | `{days:Day[],unrecognized_income:int,unrecognized_spend:int}` |
| GET /api/top-items | Optional `start_ms`/`end_ms` Unix milliseconds; no body | `{items:TopItem[]}` |
| GET /api/last-buy/{item_id} | Positive integer path; no query/body | `{item_id:int,last_buy_price:int|null}` |
| PUT /api/overrides/{uuid} | Nonempty path UUID; no query; `{override:not_flip|force_flip|null}` | `{uuid:string,override:not_flip|force_flip|null}` |

History filters use half-open intervals [start_ms,end_ms), with omitted bounds unbounded; validate nonnegative safe integers and start_ms <= end_ms, otherwise 422. Unknown-time cashflow totals remain explicitly separate from dated totals. All matching inputs and derived data must be scoped before FIFO matching. No ownership fields need to be added to each history row because `/api/me` identifies context. Plugin scope `trades:read` grants reads; `decisions:write` grants overrides. Browser writes need CSRF.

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

These are target wire fields. Expose stored `spent` directly and port clients to millisecond timestamps; do not retain old timestamp spellings or abbreviated offer aliases. Step 11's export also includes the raw stored facts.

## Step 04: registration, email, passwords

All rows have no query parameters. Public requests require CSRF. One-time tokens are delivered in link fragments, read by the SPA, stripped from browser history, and submitted in POST bodies. No GET consumes a token. Passwords accept 15–128 Unicode characters, permit spaces/paste, and are not trimmed; cap encoded bytes before hashing. Check current password for password/email changes. Verification lasts 24h, resets 30 minutes, email change 30 minutes. Resending supersedes older unconsumed tokens of the same purpose.

| Method/path | Auth and body | Success |
| --- | --- | --- |
| POST /api/auth/register | Public `{email,password,display_name}` strings | 202 Message, same for a new or existing valid address; no login cookie |
| POST /api/auth/email/verification | Public `{email:string}` | 202 generic Message |
| POST /api/auth/email/verify | Public `{token:string}` | 200 Message; invalid/used/expired all 422 `invalid_action` |
| POST /api/auth/password/reset-request | Public `{email:string}` | 202 generic Message |
| POST /api/auth/password/reset | Public `{token:string,new_password:string}` | 204; invalid action 422; all sessions revoked |
| PUT /api/me/password | Browser `{current_password:string,new_password:string}` | 204; revoke all sessions including caller; clear cookie |
| PUT /api/me/profile | Browser `{display_name:string}` (1–80 chars) | 200 `{user:User}` |
| POST /api/me/email | Browser `{new_email:string,current_password:string}` | 202 generic Message; old email stays authoritative |
| POST /api/auth/email/change-confirm | Public `{token:string}` | 204; transactional uniqueness check; invalid/conflicting action gets generic 422 |

On successful email change revoke all sessions and notify the old address. Never expose whether a proposed new address is already registered. Public auth sends use deployment-configured origin, not request Host. SMTP configuration is mandatory for registration to become available; missing transport gives uniform 503.

## Step 05: plugin authorization and credentials

Use the [RFC 8628 device flow](https://datatracker.ietf.org/doc/html/rfc8628). `client_id=flip-runelite` is a public identifier, not a client secret. Fixed allowed scopes: `recommendations:read trades:read offers:write decisions:write`. Device names are untrusted display text (1–80 chars), never identity. Grant expires in 10 minutes; initial polling interval 5 seconds. Browser preview and approval require a verified account and CSRF on mutations.

| Method/path | Auth and parameters | Success |
| --- | --- | --- |
| POST /api/auth/device | Public, reject cookies; form body `client_id`, `device_name`, `scope` (optional, defaults to fixed scopes), `requested_device_id` (optional UUID); no query | 200 `{device_code:string,user_code:string,verification_uri:string,verification_uri_complete:string,expires_in:int,interval:int}` |
| GET /api/auth/device/status | Verified Browser; query `user_code` required string; no body | 200 `{device_name:string,device_id:string|null,reauthorization:bool,revoked:bool,scope:string,status:pending|approved|denied,expires_at_ms:int}`; unknown/expired/foreign device hint 404 |
| POST /api/auth/device/approve | Verified Browser + CSRF; JSON `{user_code:string,approve:bool}`; no query | 204; consumes browser decision once; race/reuse 409 |
| POST /api/auth/token | Public, reject cookies; form `grant_type=urn:ietf:params:oauth:grant-type:device_code`, `device_code`, `client_id`; no query | 200 TokenResponse; consumes approved grant once |
| POST /api/auth/refresh | Refresh credential, reject cookies; form `grant_type=refresh_token`, `refresh_token`, `client_id`; no query | 200 TokenResponse; atomic rotation |
| GET /api/devices | Browser; no query/body | 200 `{devices:Device[]}`; caller's devices only |
| DELETE /api/devices/{id} | Browser + CSRF; path id; no query/body | 204; soft revoke device and all its families immediately; foreign/missing 404 |

```text
TokenResponse = {access_token:string,token_type:"Bearer",expires_in:600,
 refresh_token:string,scope:string}
OAuthError = {error:string,error_description:string (optional)}
```

Token protocol errors use OAuthError: 400 `authorization_pending`, `slow_down`, `access_denied`, `expired_token`, `invalid_grant`, `invalid_request`, `unsupported_grant_type`; abuse limits may return 429 with Retry-After. Library errors must be sanitized. `slow_down` increases polling interval by at least 5s. Device code stays with the plugin; only user code appears in the browser flow. The verification URI is `/auth/device`, with a user-code fragment in the complete URI. Redact user-code query parameters on the status endpoint from application/proxy logs.

Refresh families expire absolutely after 30d; each child token has no later expiry. Access expiry is 10m. Refresh reuse revokes the entire family, including issued access tokens. Serialize refresh in the plugin. Expiry or a lost refresh response starts browser reauthorization using the persisted requested_device_id. The hint alone grants nothing: preview and approval check ownership against the signed-in account. Approval explicitly restores that device's access and creates a new family, preserving device ID, capture ownership and outbox identity; previously revoked families remain invalid. Foreign/unknown hints return 404 and never create a replacement. Omit the hint only for a new installation/account binding. Logout revokes the current family, not the device identity.

## Step 06: uploads and Refresh

All uploads require Verified Plugin scope `offers:write`; identity/provenance come from the access session. No query parameters. Maximum encoded body 1 MiB; at most 1,000 parents and 5,000 observations per batch. Validate semantic numbers, nonnegative sequence/timestamps, supported GE states, 0..7/null slots, qty_filled <= qty_total, and finite prices/counts; do not change cumulative spent semantics. Reject identity-changing parent updates. Existing partial batch acknowledgements remain.

| Method/path | Body | Success |
| --- | --- | --- |
| POST /api/offers | `{capture_version:int,offers:Parent[]}` | 200 `{accepted:int}` |
| POST /api/offer-observations | `{capture_version:int,batch_id:string,sent_at_ms:int,offers:Parent[],observations:Observation[]}` | 200 `{batch_id:string,acknowledged_event_ids:string[],rejected_events:{event_id:string,reason:string}[]}` |
| POST /api/offer-observations/history | `{capture_version:int,batch_id:string,sent_at_ms:int,offers:Parent[],observations:Observation[]}` | 200 `{batch_id:string,acknowledged_event_ids:string[],unresolved_events:{event_id:string,reason:string}[],rejected_events:{event_id:string,reason:string}[]}` |

Capture endpoints have no query parameters. GET `/api/capture` requires Verified Plugin `trades:read`, has no body, and returns 200 `CaptureState`. POST `/api/capture/claim` requires Verified Plugin `offers:write`, body `{version:int}` with the last observed portfolio version, and returns 200 `CaptureState`. In one transaction, compare that version, assign the token's device and increment version when the owner changes. A matching-version claim by the current owner is a no-op. An outdated version returns 409 `capture_version_conflict`; another owner and active offers do not block a claim. Concurrent claims against the same version have one winner. There is no release endpoint. Limit claims to 10/min/user.

```text
CaptureState = {device_id:string|null,version:int,slots_revision:int,
 slots:{slot:int,offer:Parent|null,next_offer_seq:int|null}[]}
```

Version starts at 1. slots always contains all eight slots, including terminal-but-uncollected occupants; an empty slot has null offer and next_offer_seq. next_offer_seq is one greater than the maximum committed sequence for that offer in the current epoch, or 0 without observations in that epoch. Claim returns occupancy and sequence high-water marks from the same transaction; GET provides the same versioned state. B strictly matches slot/item/side/typed price/total quantity and compatible cumulative quantities/state, retaining the server UUID when fill or state advances to terminal. It starts sequences at max(server next_offer_seq, local high-water mark for this offer/epoch + 1). Pending events retain their original sequences and capture version.

PUT `/api/capture/slots` requires Verified Plugin `offers:write`, no query parameters, and body `{capture_version:int,revision:int,slots:{slot:int,offer:Parent|null}[]}`; success is 200 CaptureState. Require exactly one entry for every slot 0..7, unique nonnull UUIDs, and each Parent.slot equal to its enclosing slot. Apply the upload body limits and Parent validation. In one transaction check account/device/epoch, compare revision against slots_revision, upsert the supplied parents without regressing historical facts, replace occupancy, and increment slots_revision. Epoch failure is 409 `stale_capture`; revision mismatch is 409 `slots_revision_conflict`; invalid snapshots are 422. Neither failure writes anything. slots_revision starts at 0 and remains monotonic across claims. Serialize slot updates; after a lost response/conflict fetch state and reconcile the latest game snapshot before retrying. This endpoint shares upload rate limits.

After game slots are initialized, the plugin submits a complete observed slot snapshot, then keeps occupancy synchronized on slot changes. Clearing or replacing a slot detaches its previous occupant without deleting its history or asserting cancellation, completion, fill quantity or collection time. A genuinely different observed offer gets a new UUID even when the detached parent remains nonterminal. An uncertain identity is not guessed: pause reconciliation/upload for that snapshot and surface the unresolved match. Empty login/loading placeholders are not authoritative snapshots. Only this endpoint changes occupancy; delayed offer/observation uploads cannot restore an old occupant. Parent.slot records the offer's last observed slot, not current occupancy.

Before any upsert, event deduplication or acknowledgement, each current-state upload transaction verifies that the authenticated device owns capture and capture_version equals the current portfolio version. Failure returns whole-batch 409 `stale_capture`, with no effects, including for identical retries. B may continue A's same-user offer under its new epoch. Versions never reset or get reused on A → B → A switches.

The history endpoint uses the same authentication, body limits and upload rate limits, but verifies the supplied epoch belonged to the authenticated user/device using capture_epochs, not current ownership. Unknown/foreign epochs return whole-batch 409 `capture_epoch_conflict`; revoked credentials remain invalid. Parents supply original evidence only: this endpoint never upserts ge_offers, changes occupancy, emits fill notifications or changes trade totals. Every observation must reference a supplied Parent. Preserve original payloads and deduplicate event IDs across both ingestion paths; identical retries acknowledge the existing row, changed immutable payloads are rejected.

Associate historical evidence only with an established same-user server UUID whose identity and cumulative progression are consistent in epoch/sequence order. Unknown UUIDs and contradictory evidence are stored as unresolved, not merged by slot/item/price/quantity or timestamps. Unresolved events are included in acknowledged_event_ids once durable and additionally listed in unresolved_events with reason `unknown_offer` or `inconsistent_history`. Malformed events or changed-ID/sequence collisions go in rejected_events and are not stored. Acknowledgement means evidence retained, not inclusion in totals. Automatic cross-UUID reconciliation is outside this feature. Timing queries use only consistent associated evidence and never sum cumulative snapshots as separate purchases.

The plugin claims on an active game login for the bound character, then reconciles before recording current observations. On stale_capture it stops current-state delivery and routes unchanged pending observations to history while authenticated. It never reclaims merely to upload or relabels events. Historical delivery does not require an active game session. Same-device reauthorization checks capture state to choose the delivery path; auth refresh alone does not claim capture.

```text
Parent = {uuid:string,item_id:int,item_name:string,is_buy:bool,price:int,
 qty_filled:int,qty_total:int,slot:int|null,state:string,
 completed_at_ms:int|null,posted_at_ms:int|null,spent:int|null (optional)}
Observation = {event_id:string,offer_uuid:string,offer_seq:int,
 observed_at_ms:int,qty_filled:int,spent:int|null (optional),state:string,
 kind:posted|fill_change|snapshot|terminal}
```

All offer upload paths use the normalized Parent type. Invalid envelopes/parents return 422 with no commit; ownership/device conflicts return generic 409 before any write. Per-event permanent validation/conflict errors appear in rejected_events. Ownership conflicts reject the whole transaction, never acknowledge somebody else's event. 401/403/429/5xx are retry/pause conditions, not permanent per-event rejections. An acknowledged event always means durable committed data. Abbreviated proof-of-concept JSON is accepted only by the offline converter, never by a live API.

Order associated network observations by (capture_version, offer_seq); sequences are local to an offer and epoch. Preserve client observation timestamps, including clock regressions. Capture epochs order authorized sessions, not trusted wall-clock occurrence times. The plugin assigns the epoch at capture and stops recording on game-session loss; server authorization cannot prove a client's claimed observation time. Use timestamps for timing analysis only within a clock-continuous epoch, excluding and counting samples spanning epochs or clock regressions. Server receipt time is not a fill timestamp. Imported null-epoch records retain their original sequence ordering separately. Two cumulative observations of 50 filled represent 50 purchases, not 100.

Website Refresh reissues its own history GETs. It cannot read a server file or force a plugin to upload immediately. Local import is CLI-only, `flip import-offers --user <id> --file <path> --dry-run`, then explicit execution without `--dry-run`, with no default owner. Import/linking must reconcile null-device legacy UUIDs without fabricating device provenance. No remote filesystem path is accepted.

The explicit provenance-link command is `flip accounts link-legacy-offers --user <id> --device <id> --file <manifest.json> --dry-run`, then execution without dry-run. The manifest is `{offer_uuids:string[]}`. Verify device ownership and that selected parents are unclaimed; refuse conflicting manifests atomically. For an initial conversion with open offers, assign capture to this device and link all open parents in the same transaction, requiring no other capture owner. Historical null-device observations stay null. Report counts/UUIDs. This is an operator migration command, never an HTTP endpoint.

## Step 07: preferences

GET `/api/preferences` (Verified Browser or Plugin `recommendations:read`), no query/body: 200 Preferences. PUT same path (Verified Browser + CSRF), no query: complete PreferencesWrite body, 200 Preferences. Omitted required fields/unknown settings => 422; stale version => 409. Changing settings does not trigger a pipeline tick.

```text
PreferencesWrite = {version:int,default_horizon_minutes:int,members:bool,
 blacklist_ids:int[],min_profit_per_slot:int,min_net_margin:number,
 display:{theme:system|light|dark,timezone:string},
 notifications:{fills:bool,sound:bool}}
Preferences = PreferencesWrite + {available_horizons:int[],updated_at_ms:int}
```

Tier must be in the server's configured tier list (shipped 30/60/240/480); no new score tier from a user request. Blacklist: unique positive IDs, maximum 1,000. Profit: integer 0..2^31-1; margin: finite 0..1. Validate timezone through the platform's timezone database. `version` starts at 1 and increments atomically. Profit/margin floors may be stricter than global strategy safety floors; they never weaken fixed market safety checks.

## Step 08: recommendations, quotes, decisions

Verified Browser or Plugin with `recommendations:read` for recommendations/quotes, `decisions:write` for decisions. POST recommendation requires `Idempotency-Key` UUID header and, for browsers, CSRF. Keys are scoped by user; repeated identical requests return the original journaled response, changed inputs/preferences with the same key return 409. Every logical poll uses a fresh key. Inputs have no authority fields.

For allocation, current offers and the occupied-slot cap come from ge_slot_occupancy, including terminal-but-uncollected occupants. Historical nonterminal parents detached by reconciliation do not reserve slots or count toward response open_offers; known acquired inventory remains part of holdings.

POST `/api/recommendations`: no query; JSON `{gold:int,slots:int,skip:int[] (optional),holding:int[] (optional),horizon_minutes:int (optional)}`. Gold is a nonnegative safe integer, slots 0..8, item arrays contain positive IDs (each max 1,000), horizon is a configured tier defaulting to personal preference. Invalid fields return 422. Gold means spendable gold after existing commitments; slots means currently free slots. Never subtract those commitments twice. Merge server-observed open/held items and recent buys from the caller's journal with request exclusions, and cap slots conservatively against known open offers. No excluded-item fallback. 200:

```text
{user_id:string,run_id:int,score_generated_at_ms:int,
 requested_at_ms:int,horizon_minutes:int,preferences_version:int,
 items:ShortlistItem[],remaining_gold:int,remaining_slots:int,open_offers:int}
ShortlistItem = {item_id:int,name:string,buy:int,sell:int,qty:int,
 net_unit:number,e_profit:number,score:number,insta_buy:int|null,insta_sell:int|null,
 last_buy_price:int|null,last_sell_price:int|null,full_qty:int|null,
 remaining_buy_limit:int}
```

`remaining_gold`/`remaining_slots` retain the pre-allocation available-context meaning, not leftovers after the returned portfolio. Returned total cost never exceeds that gold. Return empty items with a persisted run for zero budget/slots/no eligible candidates. No fresh cached tier, scheduler unavailable, or scores older than twice the scheduler interval => 503 and no successful run. Database failure => generic 500 and no unjournaled 200.

GET `/api/quote/{item_id}`: required positive integer item_id path, required `horizon`, `gold`, `slots` queries with the same bounds; no body. 200 Quote. Account context uses personal history/preferences, never server YAML gold. Preserve explicit on-demand quote behavior using a per-tick item/tier evaluation cache, singleflight, and bounded concurrency; it must not execute a full pipeline or alter the recommendation pool. 404 unknown item; 422 invalid params; 429 quota; 503 unavailable.

```text
Quote = {user_id:string,score_generated_at_ms:int,item_id:int,name:string,
 buy:int|null,sell:int|null,qty:int|null,net_unit:number|null,
 e_profit:number|null,score:number|null,full_qty:int|null,live_capped:bool,
 rejected:string|null,insta_buy:int|null,insta_sell:int|null,
 last_buy_price:int|null,last_sell_price:int|null,remaining_gold:int,
 remaining_slots:int,open_offers:int,remaining_buy_limit:int}
```

POST `/api/decisions`: no query; `{decision_id:string,run_id:int,item_id:int,action:accept|skip,buy:int,sell:int,qty:int,net_unit:number}`. decision_id required nonblank UTF-8 <=128 bytes; finite numeric values and nonnegative prices/qty. 200 `{recorded:bool}` (false for identical retry); 409 if ID reused with a different payload; 404 unknown/foreign run or absent suggestion. Timestamp/provenance are server-owned. Preserve actual on-screen values; validate their relation to the owned returned suggestion without silently re-deriving them. In shared mode decisions must name an item in that user's recommendation response; arbitrary quote acceptance is not silently attributed to a recommendation run.

## Step 09–10: page and plugin consumers

No new HTTP APIs. Public page shells: `/login`, `/register`, `/verify-email`, `/forgot-password`, `/reset-password`, `/confirm-email`, `/reactivate`, `/auth/device`. `/auth/device` requires login before preview/approval. Authenticated pages: `/`, `/account`, `/account/sessions`, `/account/devices`, `/settings`. GET navigation to protected pages redirects 303 to `/login?return_to=<relative-path>`; validate return_to as a same-origin relative path, reject protocol-relative/external URLs. SPA router also enforces session state. Public assets contain no personal state. Login and token pages set no-referrer policy and load no third-party analytics.

## Step 11: personal lifecycle

All rows have no query. Mutations use Browser + CSRF; plugin tokens are denied.

| Method/path | Auth/body | Success |
| --- | --- | --- |
| POST /api/auth/reauth | Browser `{password:string}` | 204; rotate session, record recent authentication; failed 401 generic |
| GET /api/me/export | Verified Browser, reauthenticated within 5 minutes; no body | 200 application/x-ndjson, attachment `flip-export.ndjson`, no-store |
| POST /api/me/deactivate | Verified Browser `{current_password:string}` | 204; revoke every session, disable trading, retain data |
| POST /api/auth/reactivation | Public + CSRF `{email:string}` | 202 generic Message; email action expires after 30m |
| POST /api/auth/reactivate | Public + CSRF `{token:string,password:string}` | 204; deactivated accounts only; no automatic login; invalid 422 generic |
| DELETE /api/me | Verified Browser `{current_password:string,confirmation:"DELETE"}` | 200 `{deleted:true,receipt_id:string,backup_expiry_at_ms:int}` after durable deletion |

Export records: first `{type:"manifest",schema_version:int,exported_at_ms:int,user_id:string}`; then `{type:<table-name>,data:<owned-row-object>}` for users (omit role/internal fields if not needed), preferences, runs, suggestions, decisions, ge_offers, ge_offer_observations, flip_overrides, notified_fills, and device/session **metadata only**. Include nulls and exact stored timestamps/spent. Exclude hashes, passwords, token/library/session payloads, raw security metadata, other users, and global market data. Stream from one consistent read snapshot, honor cancellation, and bound concurrent exports to one per user. A deactivated user cannot log in to trade; email reactivation is the self-service recovery path. Disabled accounts cannot self-reactivate. Last active administrator cannot deactivate/delete themselves (409).

## Step 12: administration

Browser admin role and recent reauth within 5 minutes; CSRF on mutations. Do not grant admins implicit access to trade-history APIs for other users.

| Method/path | Parameters/body | Success |
| --- | --- | --- |
| GET /api/admin/users | Optional `limit` 1..100 default 50; optional opaque `cursor`; no body | 200 `{users:User[],next_cursor:string|null}` |
| POST /api/admin/users/{id}/disable | User-id path; no query; `{reason:string}` 1..200 chars | 204; all target sessions revoked |
| POST /api/admin/users/{id}/enable | User-id path; no query; `{reason:string}` | 204; restore active/pending according to email verification; sessions stay revoked |
| POST /api/admin/users/{id}/revoke-sessions | User-id path; no query; `{reason:string}` | 204 |
| GET /api/admin/security-events | Optional limit/cursor as above, optional `start_ms`/`end_ms` nonnegative ordered integers; no body | 200 `{events:SecurityEvent[],next_cursor:string|null}` |

`SecurityEvent={event_id:string,occurred_at_ms:int,actor_user_id:string|null,subject_user_id:string|null,event_type:string,outcome:string,request_id:string|null,metadata:object}`. Metadata is the persisted safe allowlist. Keyset cursors must be validated and bound to sort/filter inputs; never interpreted as SQL. Unknown target 404; last active admin/self-disable unsafe transition 409; nonadmin 403. Security reasons are deliberately supplied audit text, bounded/sanitized and never logged as raw HTTP bodies.

## Step 13: health and release

GET `/health/live`, Public, no query/body: 200 `{status:"ok"}` when HTTP process is alive. GET `/health/ready`, Public, no query/body: 200 `{status:"ready"}` or 503 `{status:"not_ready"}`; no internal diagnostics leaked. GET `/api/admin/health`, Browser admin, no query/body: 200 `{database:ok|error,scheduler:ok|stale|error,last_score_at_ms:int|null,market_latest_at_ms:int|null,mail_configured:bool}`. Readiness requires migrated database, initialized fresh scorer, and market freshness; mail configuration is reported and validated at production startup. Health routes never trigger scoring/fetching.

`GET /api/tax-config` remains public, no query/body, 200 `{tax_rate:number,tax_cap_per_item:number,tax_min_price:number,exempt_item_ids:int[]}`. `/swagger/index.html` and `/swagger/doc.json` become browser-admin-only; authentication does not require exposing the operational Swagger UI publicly. Represent cookie and bearer alternatives correctly in Swagger 2.0, using cookie header apiKey documentation if cookie security is not expressible natively, and separate CSRF header documentation. Test actual middleware enforcement in addition to generated JSON.
