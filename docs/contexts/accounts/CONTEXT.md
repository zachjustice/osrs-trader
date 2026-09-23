# Accounts and access

This context identifies the person who owns a Portfolio and governs access to
that person's trading record. It does not define market strategy or trade facts.

## Identity and authorization

**Account**:
The service identity that owns one Portfolio, its preferences, and its personal
trading record.
_Avoid_: portfolio, character

**Linked device**:
A registered RuneLite installation authorized to act for an Account. It is not
the Account and it may be revoked without deleting its historical provenance.
_Avoid_: account, client

**Browser session**:
An authenticated browser access period for an Account.
_Avoid_: account, device

**Plugin session**:
An authenticated access period for a Linked device. Revoking it does not remove
the device's recorded provenance.
_Avoid_: linked device, capture epoch

**Account action**:
A single-use permission, proven by a link sent to an email address, that
authorizes one Account transition: verifying an address, resetting a
forgotten password, adopting a proposed address. It has one purpose and
authorizes nothing else, it can be redeemed at most once, and it expires.
_Avoid_: token, session, invitation

**Supersession**:
What issuing a replacement Account action does to the Account's older live
actions of the same purpose: it ends them. A person who asks for a second
verification link has exactly one usable link afterwards, not two.
_Avoid_: revocation, expiry

**Personal preferences**:
The Account's saved choices for how market results are filtered or displayed.
They are distinct from global market strategy and from live session inputs.
_Avoid_: strategy configuration, live budget

**Deletion receipt**:
The minimal retained record that an Account was deleted, used to prevent a
restore from resurrecting it.
_Avoid_: account archive, backup

## Ownership conversion

**Ownership conversion**:
The one-time, deliberate operation that gives an existing unowned trading
record an Account owner. It is an operator action with a backup and a report,
never a startup upgrade, and it runs once per journal. The command that
performs it is named `accounts migrate-owner` and reports itself as an
"ownership migration"; that spelling is the shipped interface, not a second
term for a second thing.
_Avoid_: upgrade, schema migration

**Verified backup**:
The copy of the pre-conversion record that an Ownership conversion writes and
then independently reopens to confirm. It stays in the legacy shape on
purpose: that is what makes it a restore path.
_Avoid_: snapshot, export

**Conversion report**:
The external record of what an Ownership conversion planned, did, and could
not do — including the mapping from each replaced legacy identifier back to
its source row. It is the only surviving record of the identifiers the
converted record no longer stores, and its status is read together with the
record's own schema version to establish an interrupted attempt's outcome.
_Avoid_: log, receipt
