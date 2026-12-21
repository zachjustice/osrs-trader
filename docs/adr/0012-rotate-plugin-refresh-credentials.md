---
status: accepted
---

# Keep the Plugin connected across restarts with recoverable refresh rotation

Closing RuneLite should not end an operator's connection. Loopback PKCE
approves Connect, but a bearer kept only in memory makes every restart need
another Browser approval. We keep PKCE for approval and add a persisted
refresh credential so ordinary restarts, access expiry and computer sleep
recover silently.

The decision includes recovery from interrupted rotation. The server can commit
a refresh before RuneLite receives or saves the result. Treating every retry
as theft would turn ordinary network failures and shutdowns into sign-outs.

## Session and lifetime

- **One Plugin session per connection.** The session is the credential family
  for a Linked device. Refreshing replaces its refresh credential and adds an
  access credential without creating another session or expanding its scope.
  The server derives the Account, Linked device and scope from that family;
  request input cannot select an owner. Reauthorizing a Linked device revokes
  its earlier sessions.
- **Access lasts 1 hour.** Access credentials stay in each process's memory.
  Rotation leaves earlier access credentials usable until their own expiry,
  so one RuneLite process does not disconnect another. Every API request still
  checks current Account, device and session state. Family revocation rejects
  all of its access credentials on the next request.
- **Refresh lasts 30 days without a successful new rotation, with a 90-day
  absolute session limit.** Each new rotation moves the idle deadline to
  `min(now + 30 days, created_at + 90 days)`. Retries of a completed rotation
  do not move either deadline. Neither refresh nor access can outlive the
  session. These are product choices, owned beside the journal's existing
  TTLs: regular users approve approximately quarterly; users returning after
  30 days of inactivity approve again.
- **Revocation applies to refresh and recovery too.** Logout, device
  revocation, password or identity changes, and an inactive or unverified
  Account prevent further access. Refresh and recovery check current
  eligibility, session revocation and both deadlines before issuing anything.

## Rotation and interrupted requests

`POST /api/auth/token` returns a `refresh_token` alongside the access credential
for the `authorization_code` grant. The new `refresh_token` grant uses the same
public client, `flip-runelite`, form encoding and sanitized errors. It refuses
a `scope` parameter. Refresh credentials are cryptographically random bearer
secrets; the public client ID and Linked device ID are not authentication.

Every new refresh operation also carries a cryptographically random, 256-bit
`refresh_request_id`. This is a private protocol extension for recovery, not a
second authentication factor. It is treated as secret and never logged.

1. Under the installation's exclusive lock, the Plugin reads the current
   credential and durably saves a fresh request ID alongside it **before**
   sending the request. An existing pending request is resumed with its saved
   ID; a timeout never causes a new ID to be generated for that credential.
2. The server atomically consumes the credential, records its digest and the
   request ID digest, creates the replacement pair, advances the idle
   deadline, and saves an encrypted recovery result. Only one rotation can
   consume a given credential. Rotation and revocation serialize so a
   concurrent revoke cannot be undone by refresh.
3. A repeat of the same consumed credential and request ID returns the same
   credential pair, provided its replacement refresh credential is still
   current and the recovery result is less than 24 hours old. Recovery never
   creates another branch or extends token or session expiry. Remaining access
   lifetime is recalculated; an expired access credential is not advertised
   as usable. The Plugin persists the recovered refresh credential and, if
   needed, performs a new rotation before binding through `/api/me`.
4. The Plugin durably replaces its local credential with the returned refresh
   credential and clears the pending request ID in the same file replacement.
   Only then does it release the lock. A crash before this write leaves the
   previous credential and its pending request ID available for recovery.
5. A recognized consumed credential presented with a different request ID
   revokes the whole family with `refresh_reuse` and returns `invalid_grant`.
   There is no time-based exception for an unrelated request. A matching
   request whose recovery window has ended, or whose successor is no longer
   current, also revokes the family and returns `invalid_grant`: it is unsafe
   to recover that old state. Unknown credentials reveal nothing and cannot
   revoke a family.

The journal keeps consumed digests for the family's remaining lifetime so
reuse remains detectable. It stores live credential digests for validation;
recoverable plaintext exists only inside authenticated encryption for the
recovery result. Encryption binds the result to its family and operation.
The encryption key is managed outside the journal and its backups, with key
versions retained for the recovery window. Results become unusable and are
scheduled for deletion when their successor is consumed, their family ends,
or the 24-hour window ends. Cleanup is bounded. A temporarily unavailable key
is a service failure, not `invalid_grant`.

This deliberately pays for short-lived recoverable server storage. A database
copy alone must not expose usable credentials. A server compromise that also
obtains the encryption key is outside that protection. A retry requires both
the old credential and the saved request ID, but theft of the entire pending
file can provide both; this is not proof of a particular physical device.

The 24-hour recovery window is a product choice distinct from the 30-day idle
window. An ordinary restart can recover for 30 days. A restart after an
interrupted, committed refresh can recover for 24 hours; after that it requires
Reconnect. Losing or corrupting the local file also requires Reconnect.

## Installation storage and concurrent clients

The Plugin keeps the refresh credential, verified Linked device ID, a local
revision and any pending refresh request ID in one private file per canonical
server origin beneath `RuneLite.RUNELITE_DIR`; access credentials stay in
memory. Credentials never enter RuneLite configuration or profile sync, logs,
telemetry, error messages or diagnostic exports. Storage that cannot be made
private is an actionable error, never a write with weaker permissions, and a
backup copy of the file is still a bearer secret. Shutdown keeps the file and
any pending operation and revokes nothing.

Every RuneLite process of one installation shares that file under a stable
sibling lock, so a second process joins by refresh rather than another
approval and resumes a pending operation the first left behind. Writes compare
the local revision, so a stale response cannot overwrite or delete a newer
connection, and a logout tombstone lets every process see an
installation-wide Log out. The mechanics are invariants of the Plugin's `auth`
package (`runelite-plugin/src/main/java/com/qualityflippingalgorithm/auth/package-info.java`).

The revision check cannot protect a newer connection from a reauthorization.
Reauthorization revokes the device's earlier sessions when the Browser approves
it, before the Plugin receives a callback. If two processes Connect at once
with the same device hint, and the earlier request is approved after the other
process has saved its connection, that approval revokes the saved connection.
The obsolete process then resumes it, so both processes are disconnected and
the next Connect restores them. Nothing crosses an Account or Linked device
boundary. We accept this. Operators ordinarily approve one client and then
Connect the next, which does not trigger it. Preventing it would mean
deferring revocation until the code exchange or adding a provisional approval
that the Plugin activates. Either would change the reauthorization and
session-capacity contract to cover a rare case.

We use a private file to keep the Java Plugin portable. OS credential stores
can reduce exposure from copied files and backups and remain a possible
improvement; they are not dismissed as useless. This choice accepts that a
readable file can be copied and redeemed elsewhere. File permissions do not
defend against all software running as the same OS user, and rotation cannot
secure an installation under persistent malware control.

## Startup, expiry and logout

Startup resumes a pending operation or refreshes the saved credential, then
enables personal traffic only after `/api/me` names the stored Linked device;
file contents alone authorize nothing. The Plugin renews before access expiry
and after sleep. A 401 triggers at most one silent refresh, and a late 401 for
a replaced credential cannot sign out its successor. Network failures,
timeouts, 429s, 5xx responses and unusable answers keep the saved credential
and pending request and retry with bounded, jittered backoff that honors
`Retry-After`; the UI distinguishes temporary connectivity failure from
Reconnect. Only a definitive `invalid_grant` or a verified identity mismatch
removes the saved connection. Recovery does not replay personal writes on its
own: retries follow each operation's idempotency contract. Token responses are
non-cacheable, and credentials travel only to their exact configured origin
over HTTPS (apart from explicit loopback), never following a redirect.

When `invalid_grant` refuses a saved pending refresh request, the Plugin says
interrupted recovery is no longer possible and offers Reconnect. The 24-hour
window is a maximum; Account, Linked device, or session revocation can end it
earlier, and the sanitized response does not identify which condition applied.

Log out is installation-wide: it stops personal traffic immediately, removes
the saved credential under the shared lock whatever its revision, and revokes
the family through `POST /api/auth/revoke`, RFC 7009 revocation for the public
client restricted to refresh credentials. The revoke needs no access
credential and accepts any refresh credential the family issued, so the
consumed predecessor of a lost refresh still works; every well-formed request
receives the same empty 200. An offline Log out cannot promise remote
revocation, so the UI reports the unconfirmed result and directs the operator
to revoke the Linked device on the website.

## Security limits and alternatives

Rotation follows the public-client replay-detection approach described in
[RFC 9700, section 4.14](https://datatracker.ietf.org/doc/html/rfc9700#section-4.14).
Recovery of an identical operation is an explicit extension, with the limits
above. Reuse signals possible compromise or stale restored state; it does not
prove theft. Revocation is the conservative response when those cannot be
distinguished.

A copied current credential can be used until expiry, revocation, or conflicting
reuse is detected. An attacker who wins a rotation may continue until the
legitimate client presents its conflicting operation; an absent legitimate
client provides no such detection. An attacker can also extend the idle deadline
up to the absolute cap. Copying pending recovery state or repeatedly reading
updated files further weakens detection. The credential grants the Plugin's
scoped read/write access to personal trading data, never Browser access or the
password. A one-hour access lifetime does not limit a stolen refresh
credential to one hour.

- **Long-lived access credential alone:** persistence could solve restarts,
  but exposes a long-lived API bearer without refresh reuse detection.
- **Rotation with rejection-only grace:** avoids some false revocations but
  cannot recover a lost replacement and can leave an attacker connected while
  the legitimate client discards its credential.
- **Return replacements to any recent predecessor:** possession of a copied
  predecessor would let an attacker follow the rotation. Recovery instead
  requires the matching persisted operation and never creates a new successor.
- **One approval per process:** avoids shared storage but adds Browser approvals
  and Linked devices for ordinary multi-client use.
- **Sender-constrained refresh credentials:** a possible later design, with
  additional device-key storage and lifecycle costs. A copied private key can
  still undermine its protection.

## Compatibility and limits

One operator runs both the Plugin and the server and upgrades them together,
so older Plugin builds are unsupported rather than given a compatibility path;
an older installation reconnects once after upgrading. Longer sessions occupy
`MaxActiveSessionsPerAccount` slots longer, but restarts and refreshes consume
no additional slots. Rate limits accommodate normal refresh and bounded
recovery while limiting unauthenticated abuse. Rotation, recovery, reuse and
revocation outcomes are recorded without recording secrets.
