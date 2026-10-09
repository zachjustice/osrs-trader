/**
 * The Plugin session: Browser authorization for the fixed public client
 * {@code flip-runelite} (Authorization Code + S256 PKCE through the external
 * Browser and one short-lived numeric-loopback callback), then the binding of
 * its credential to the Account and Linked device {@code GET /api/me} names.
 * {@link com.flipcopilot.auth.PluginSession} is the entry point and the one
 * owner of the credential; {@link com.flipcopilot.auth.BrowserAuthorization}
 * runs one Browser attempt for it.
 *
 * Invariants:
 * <ul>
 * <li>The server origin is {@link com.flipcopilot.auth.ServerOrigin}: https,
 * or explicit http on {@code 127.0.0.1} or {@code [::1]}, with no user info,
 * query, fragment or path. Equivalent spellings are one origin. An empty
 * setting is local mode, which this package leaves exactly as it was.</li>
 * <li>The listener binds only explicit {@code 127.0.0.1} then {@code [::1]},
 * port 0, never a wildcard or a name. It answers {@code GET /callback} only,
 * and only a callback with exactly {@code state} and one {@code code} or
 * {@code error} wins. Everything else gets a small generic answer and leaves
 * the attempt alive. It stops on every terminal outcome.</li>
 * <li>One attempt at a time, each with its own id, and one session generation
 * that connect, cancel, binding, a device change, an origin change, a 401 and
 * expiry all bump. Anything that arrives after its attempt or generation ended
 * does nothing: a late success after cancel or reconnect is ignored.</li>
 * <li>Identity comes only from {@code /api/me}: a complete Plugin identity
 * ({@code user_id}, Account status, a canonical-UUID {@code device_id},
 * {@code auth_kind:"plugin"}) or nothing is bound. A pending or disabled
 * Account binds paused.</li>
 * <li>The verifier, code and bearer token are never logged, printed, written
 * to configuration or a file, or put in a status, and neither is state outside
 * the authorization URL. RuneLite's own {@code LinkBrowser} logs that URL, so
 * state and the S256 challenge can reach the RuneLite log. That is accepted:
 * state is a two-minute CSRF nonce and local logs are outside this threat
 * model. The access credential lives in {@code PluginSession} memory only.
 * The refresh credential, verified Linked device, revision and pending
 * {@code refresh_request_id} are kept in one private file per canonical origin
 * ({@code SavedConnections}/{@code ConnectionStore}: POSIX 0700/0600 or a
 * Windows ACL, a sibling lock, atomic replacement). Startup and an origin
 * change resume through one locked refresh and bind only if {@code /api/me}
 * names the saved device. Expiry and a current 401 pause personal traffic and
 * renew under the same persisted operation; a late 401 cannot remove a newer
 * bearer, and a 401 for the verified successor waits a growing backoff with
 * the saved credential kept. Unavailable answers, and refusals other than
 * invalid_grant, keep the saved credential and pending ID and retry with
 * bounded jittered backoff; Retry-After also holds back Check again. Renewal
 * verifies the original Account and device again, and its snapshots keep
 * naming them so the binding survives it. Shutdown keeps the file; Log out removes
 * this process's revision and revokes using the held access credential.
 * Refresh-only logout is owned by #236.</li>
 * <li>An interrupted refresh is recovered, not repeated: a pending
 * {@code refresh_request_id} on disk is resent unchanged until the server
 * answers definitively, and the server returns the same successor for 24
 * hours. No request is sent unless its ID is durable first; an unusable
 * answer, a 429, a 5xx and a failed local read or write keep the credential
 * and its pending ID. A recovered answer without an access credential is
 * saved, then rotated once more under a fresh ID before {@code /api/me}.
 * {@code invalid_grant} for a resumed pending operation is reported as
 * recovery no longer being possible; the window lasts at most 24 hours.</li>
 * <li>A personal request gets its bearer only from
 * {@link com.flipcopilot.auth.PluginSession#authorization()}, only for the
 * configured origin, and no request carrying it follows a redirect. The
 * exchange sends the five grant fields and nothing else: no cookie, Account
 * id, client secret or requested owner. The refresh grant sends exactly
 * {@code grant_type}, {@code client_id}, {@code refresh_token} and
 * {@code refresh_request_id}, also without a cookie or redirect.</li>
 * <li>Apart from the saved connection file, the value kept between runs is the
 * non-secret Linked device ID
 * ({@link com.flipcopilot.auth.LinkedDeviceHints}), per origin.
 * {@code PluginSession} writes it only after {@code /api/me} verified it, and
 * {@code BrowserAuthorization} only reads it. A hint the server refuses never
 * becomes the identity: the different device is surfaced and bound only when
 * the operator accepts it.</li>
 * <li>Operator actions, Browser statuses, the hint store and the expiry timer
 * run on the session's background executor; Sidebar snapshots go out on the
 * EDT. Nothing here reads the game or opens or writes a Grand Exchange
 * prompt.</li>
 * <li>Log out clears the bearer and Account locally, delivers the cleared
 * Sidebar view, then uses the captured bearer for one best-effort
 * {@code POST /api/auth/logout}. A failed server response may show an
 * unconfirmed logout but never restores personal access. The Linked device
 * hint remains for the next Connect.</li>
 * </ul>
 *
 * Deliberately not here yet: the personal features that will read through the
 * session.
 */
package com.flipcopilot.auth;
