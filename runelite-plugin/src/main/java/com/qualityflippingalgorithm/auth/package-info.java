/**
 * The Plugin session: Browser authorization for the public client
 * {@code flip-runelite} (Authorization Code + S256 PKCE through the external
 * Browser and one short-lived numeric-loopback callback), then the binding of
 * its credential to the Account and Linked device {@code GET /api/me} names.
 * {@link com.qualityflippingalgorithm.auth.PluginSession} is the entry point and the one
 * owner of the credential; {@link com.qualityflippingalgorithm.auth.BrowserAuthorization}
 * runs one Browser attempt for it.
 *
 * Invariants:
 * <ul>
 * <li>The server origin is {@link com.qualityflippingalgorithm.auth.ServerOrigin}: https,
 * or explicit http on {@code 127.0.0.1} or {@code [::1]}, with no user info,
 * query, fragment or path. Equivalent spellings are one origin. An empty
 * setting is no origin: the session stays disconnected and cannot Connect.</li>
 * <li>The listener binds only explicit {@code 127.0.0.1} then {@code [::1]},
 * port 0, never a wildcard or a name. It answers {@code GET /callback} only,
 * and only a callback with exactly {@code state} and one {@code code} or
 * {@code error} wins. Everything else gets a small generic answer and leaves
 * the attempt alive. It stops on every terminal outcome.</li>
 * <li>One attempt at a time, each with its own id, and one session generation
 * that connect, cancel, binding, a device change, an origin change, a 401 and
 * expiry all bump. Anything that arrives after its attempt or generation ended
 * does nothing: a late success after cancel or reconnect is ignored. An already
 * verified reply awaiting UI delivery can use the binding epoch, which survives
 * in-place renewal but changes on a replacement connection.</li>
 * <li>Shutdown is terminal: the session rests in {@code STOPPED} with no
 * credential or binding in its snapshot, and no later action or callback
 * leaves it.</li>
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
 * in the RuneLite plugin directory's {@code connections} folder. No legacy
 * directory is consulted. {@code ConnectionStore} uses POSIX 0700/0600 or a
 * Windows ACL, a sibling lock and atomic replacement. Connect and resume
 * abandon lock waits when superseded. Contention at the deadline defers
 * refresh without sending. Startup and an origin
 * change resume through one locked refresh and bind only if {@code /api/me}
 * names the saved device. Expiry and a current 401 pause personal traffic and
 * renew under the same persisted operation; a late 401 cannot remove a newer
 * bearer, and a 401 for the verified successor waits a growing backoff with
 * the saved credential kept. Unavailable answers, and refusals other than
 * invalid_grant, keep the saved credential and pending ID and retry with
 * bounded jittered backoff; Retry-After also holds back Check again. Renewal
 * verifies the original Account and device again, and its snapshots keep
 * naming them so the binding survives it. Shutdown keeps the file; Log out
 * removes it for the whole installation (below).</li>
 * <li>Every RuneLite process of one installation shares that file,
 * each with its own in-memory access credential; a peer's refresh never ends
 * another's, and a new process joins by refresh, never another approval or
 * family. The sibling lock file is never replaced or removed. Every
 * operation rereads the file once it holds the lock and runs whole under it
 * (a refresh from pending write to replacement, a Connect's save, a
 * cleanup); a lock held elsewhere defers the work, and a lock that cannot be
 * taken is a failure, never an unlocked refresh. A Connect reads its baseline
 * revision before the Browser opens and holds no lock while it is open. Its
 * credential is saved only if that revision is still current; otherwise its
 * own unused server session is ended with its own access credential and the
 * newer connection is resumed. Cleanup after a refusal or a device mismatch
 * removes only the revision it attempted and rereads a newer one. File and
 * network work runs on the storage executor, never the game or Sidebar
 * thread. The one exception is the logout tombstone's unlocked read
 * ({@code ConnectionStore#peekLogout}): non-secret, replaced atomically, and
 * one file-attribute read per personal request.</li>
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
 * {@link com.qualityflippingalgorithm.auth.PluginSession#authorization()}, only for the
 * configured origin, and no request carrying it follows a redirect. The
 * exchange sends the five grant fields and nothing else: no cookie, Account
 * id, client secret or requested owner. The refresh grant sends exactly
 * {@code grant_type}, {@code client_id}, {@code refresh_token} and
 * {@code refresh_request_id}, also without a cookie or redirect.</li>
 * <li>Apart from the saved connection file, the value kept between runs is the
 * non-secret Linked device ID
 * ({@link com.qualityflippingalgorithm.auth.LinkedDeviceHints}), per origin.
 * {@code PluginSession} writes it only after {@code /api/me} verified it, and
 * {@code BrowserAuthorization} only reads it. A hint the server refuses never
 * becomes the identity: the different device is surfaced and bound only when
 * the operator accepts it.</li>
 * <li>Operator actions, Browser statuses, the hint store and the expiry timer
 * run on the session's background executor; Sidebar snapshots go out on the
 * EDT. Nothing here reads the game or opens or writes a Grand Exchange
 * prompt.</li>
 * <li>Log out clears the bearer and Account locally and drops every
 * callback by bumping the generation. On the storage executor, under the
 * shared lock and after any refresh holding it, it durably writes a non-secret
 * logout tombstone whose revision is above every earlier one, then removes the
 * saved credential whatever its revision. Once the Sidebar shows the logout,
 * the removed refresh credential -- current, or the consumed predecessor of
 * an interrupted refresh -- revokes its family with
 * {@code POST /api/auth/revoke}, which needs no access credential; with
 * nothing saved, the captured bearer goes to {@code POST /api/auth/logout}
 * instead. No credential is kept to retry later. Failed shared removal, no
 * credential to send, or a failed server request shows
 * {@code LOGOUT_UNCONFIRMED} (revoke the Linked device on the website) but
 * never restores personal access.</li>
 * <li>Every process remembers the tombstone it last saw under the lock. A
 * different one means another process logged out; an unreadable tombstone
 * also blocks personal work, with a storage failure rather than a logout
 * claim or a bearer logout request. In either case, {@code authorization()}
 * returns null before any further personal request, binding refuses, and a
 * resume reports it before sending a refresh. A
 * request already in flight may finish, but its reply is no longer current.
 * A saved connection at or below the tombstone was ended by a logout that
 * stopped before removing it, and is removed unrefreshed. A Connect whose
 * baseline predates the tombstone saves nothing and ends its own server
 * session; one begun after it saves above the tombstone. Nothing a stale
 * callback holds can name the newer connection's family. The Linked device
 * hint remains for the next Connect.</li>
 * </ul>
 *
 * Deliberately not here yet: the personal features that will read through the
 * session.
 */
package com.qualityflippingalgorithm.auth;
