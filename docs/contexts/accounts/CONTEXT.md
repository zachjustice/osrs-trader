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

**Personal preferences**:
The Account's saved choices for how market results are filtered or displayed.
They are distinct from global market strategy and from live session inputs.
_Avoid_: strategy configuration, live budget

**Deletion receipt**:
The minimal retained record that an Account was deleted, used to prevent a
restore from resurrecting it.
_Avoid_: account archive, backup
