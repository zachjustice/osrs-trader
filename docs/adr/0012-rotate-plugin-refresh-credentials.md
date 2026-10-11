---
status: accepted
---

# Keep the Plugin connected across restarts with recoverable refresh rotation

Closing RuneLite should not end an operator's connection. Issue #6 chose
loopback PKCE for Connect, but its first release keeps the bearer only in
memory and ends the Plugin session after 12 hours. Every restart therefore
requires another Browser approval. We retain PKCE for approval and introduce a
persisted refresh credential so ordinary restarts, access expiry and computer
sleep recover silently.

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

The Plugin stores one credential file per canonical server origin beneath its
directory in `RuneLite.RUNELITE_DIR`. It contains the origin, verified Linked
device ID, refresh credential, a local revision, and any pending refresh
request ID. The non-secret device hint may remain in RuneLite configuration;
credentials must never enter configuration or profile sync, logs, telemetry,
error messages or diagnostic exports. Access credentials remain in memory.

The credential directory, lock file and temporary files are private from
creation. POSIX directories use `0700` and files `0600`; Windows uses an ACL
that excludes unrelated users. Writes flush the temporary file and atomically
replace the destination, with directory durability where supported. Symlinks
and unexpected ownership or permissions are rejected. Unsupported private
storage produces an actionable error rather than silently writing a secret
with weaker permissions. Backup copies remain bearer secrets.

All clients use a stable sibling lock file, which is never replaced or removed
while clients may be running. The lock covers rereading state, saving a pending
operation, the bounded network exchange, and saving its result. A second
process resumes a pending operation if the first process exits. Failure to
obtain a lock defers the operation; an unlocked refresh is never attempted.
Supported storage must provide reliable local locking and atomic replacement.

Connect completion, refresh, logout and terminal cleanup use the same lock
and compare the local revision before writing or deleting. A stale response
cannot overwrite or delete a newer connection. Each process also rejects
callbacks from an earlier in-memory generation. Browser interaction does not
hold the filesystem lock; completion checks that its original revision is
still current before installing credentials.

An obsolete completion installs nothing. It ends the server session it created
with that session's own access credential, which can end only its own family,
and the process resumes the newer saved connection instead. A Connect that
could not read its original revision treats any saved connection as newer.
The first revision of a new saved connection is random, so a removed file
saved again does not repeat a revision another process still holds.

The revision check cannot protect a newer connection from a reauthorization.
Reauthorization revokes the device's earlier sessions when the Browser approves
it, before the Plugin receives a callback. If two processes Connect at once
with the same device hint, and the earlier request is approved after the other
process has saved its connection, that approval revokes the saved connection.
The obsolete process then resumes it, so both processes are disconnected and
the next Connect restores them. Nothing crosses an Account or Linked device
boundary. We accept this (issue #256). Operators ordinarily approve one client
and then Connect the next, which does not trigger it. Preventing it would mean
deferring revocation until the code exchange or adding a provisional approval
that the Plugin activates. Either would change the reauthorization and
session-capacity contract to cover a rare case.

We use a private file for the first release to keep the Java Plugin portable.
OS credential stores can reduce exposure from copied files and backups and
remain a possible improvement; they are not dismissed as useless. This choice
accepts that a readable file can be copied and redeemed elsewhere. File
permissions do not defend against all software running as the same OS user,
and rotation cannot secure an installation under persistent malware control.

## Startup, expiry and logout

Startup silently resumes a pending operation or refreshes the saved credential,
then checks `/api/me` against the stored Linked device before enabling personal
traffic. No identity or authorization is inferred from file contents alone.
Normal shutdown preserves the file and pending operation; it does not revoke
the session. Closing RuneLite during refresh must not discard recovery state.

The Plugin refreshes before access expiry and checks expiry again before use
and after sleep. Concurrent callers share one refresh operation within a
process, with the filesystem lock coordinating processes. A 401 from the
current access credential triggers at most one immediate silent refresh; if
the verified successor is refused too within a minute, personal traffic pauses
with the saved credential kept and the next check waits a growing, bounded
backoff, because neither `invalid_grant` nor an identity mismatch has occurred.
A late 401 for a replaced credential cannot sign out its successor.
Successful recovery does not blindly replay personal writes: retries follow
each operation's existing idempotency contract.

Network failures, timeouts, 429s and 5xx responses preserve the saved credential
and pending request. They use bounded exponential backoff with jitter and
honor `Retry-After`. An unusable success response also preserves pending state
for recovery. Personal traffic pauses when no valid access credential exists;
the UI distinguishes temporary connectivity failure from Reconnect. Refresh
requests have bounded timeouts so an unavailable server cannot hold the shared
lock indefinitely. Token responses are non-cacheable, credentials travel only
to their exact configured origin over HTTPS (apart from explicit loopback
local development), and token requests never follow redirects.

A definitive `invalid_grant` or verified identity mismatch stops personal
traffic and removes only the matching local revision under the lock. Changed
state is reread rather than deleted. File errors and protocol/configuration
errors are surfaced without repeatedly sending the user through Browser
approval when approval cannot fix them.

When `invalid_grant` refuses a saved pending refresh request, the Plugin says
interrupted recovery is no longer possible and offers Reconnect. The 24-hour
window is a maximum; Account, Linked device, or session revocation can end it
earlier, and the sanitized response does not identify which condition applied.

Explicit Log out stops personal traffic immediately and prevents any pending
callback from restoring the connection. Under the shared lock it records the
local logout revision and removes the saved credential. The server must
support family revocation using a refresh credential even when no access
credential is available, including a recognized predecessor from an interrupted
refresh; this operation can only revoke that credential's own family. Successful
revocation ends access for all processes sharing the connection. An offline
logout cannot promise remote revocation: the UI reports the unconfirmed result
and directs the operator to revoke the Linked device on the website. Other
processes observe local logout before refreshing or starting further personal
work; an already in-flight request may complete.

The family revocation is `POST /api/auth/revoke`, RFC 7009 revocation for the
public client restricted to refresh credentials. Any refresh credential the
family ever issued names it, so the consumed predecessor of a lost refresh
works; every well-formed request receives the same empty 200 whether or not it
revoked anything. Locally, Log out writes a non-secret tombstone holding a
revision above every earlier one before it removes the credential. Revisions
saved later are numbered above it, a saved connection at or below it is one a
logout ended before removing it, and a process seeing a tombstone other than
the one it last saw has been logged out. Log out removes the installation's
current credential whatever its revision: it ends the shared connection, not
one process's view of it. A Connect whose baseline predates the tombstone
installs nothing and ends its own session.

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
  still undermine its protection. We choose rotation and explicit recovery
  for this release.

## Delivery and acceptance

Ship server support and Plugin persistence, recovery, expiry handling and
logout before reducing access lifetime to one hour. One operator runs both the
Plugin and the server and upgrades them together, so older Plugin builds are
unsupported rather than given a compatibility path; an older installation
reconnects once after upgrading.

Implementation updates the journal schema and goldens, token and revocation
contracts, Swagger, Plugin auth invariants and documentation. Longer sessions
occupy `MaxActiveSessionsPerAccount` slots longer, but restarts and refreshes
must not consume additional slots. Rate limits must accommodate normal refresh
and bounded recovery while limiting unauthenticated abuse. Record rotation,
recovery, reuse and revocation outcomes without recording secrets.

Acceptance covers the production path and fault injection at the persistence
boundaries:

- Close and reopen RuneLite, including two concurrent clients, without Browser
  interaction inside the applicable deadlines.
- Lose the response after server commit; crash before local replacement;
  recover the same successor after process and server restart within 24 hours.
- Resume after access expiry, tolerate 429s and outages, and ignore stale 401s
  without losing a recoverable connection or duplicating personal writes.
- Reject mismatched reuse immediately, including within 30 seconds; revoke
  the family and reject every access credential on subsequent requests.
- Exercise matching recovery before/after its deadline, after successor use,
  and against revoked, expired or ineligible families without extending access.
- Race refresh with Connect, logout and device revocation; prove stale work
  cannot restore a connection, delete newer state or undo revocation.
- Verify private storage on supported operating systems, failed locks and
  writes, encrypted recovery records, cleanup, and absence of secret logging.
