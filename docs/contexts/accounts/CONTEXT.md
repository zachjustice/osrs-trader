# Accounts and access

This context identifies the person who owns Characters and their Portfolios,
and governs access to their trading records and paid features. It does not
define market strategy or trade facts.

## Identity and authorization

**Account**:
The website identity through which a person manages their Characters, trading
records, and Subscription.
_Avoid_: OSRS account, character, portfolio

**Test Account**:
An Account the operator provisions for load and QA traffic against a running
deployment, never one a person registered. It holds one granted Character slot
and no Subscription.
_Avoid_: fake account, demo account, administrator

**Character**:
An individual OSRS identity with its own Portfolio, unchanged by a display-name
change.
An Account's plan determines how many Characters it can use with the app.
_Avoid_: website account, linked device

**Character link**:
The lasting association between an Account and a Character, established by
the first automatic connection or a confirmed additional connection.
_Avoid_: device connection, subscription

**Character slot**:
One unit of app capacity assignable to one Character: included by the Free
tier, purchased through a Subscription, or granted to a Test Account.
_Avoid_: slot, Grand Exchange slot, linked device

**Additional character pack**:
Two Character slots added to a Subscription beyond its included first slot.
_Avoid_: additional subscription, linked device

**Character assignment**:
The allocation of a Character slot to a linked Character for use of the app.
It persists across Game sessions; ending it preserves the Character link and
Portfolio.
_Avoid_: character link, device connection

**Inactive Character**:
A linked Character without an assignment, whose history remains accessible
while new recommendations and live tracking are unavailable.
_Avoid_: deleted character, disconnected device

**Reassignment cooldown**:
The wait after a purchased Character slot is reassigned before it may be
reassigned again. Initial assignment and reconnection of the same Character
do not start this wait. At a paid reduction boundary, a scheduled selected
Character overrides a running cooldown and starts a new wait when it takes a
slot last held by another Character. When paid capacity had lapsed before the
boundary, the same selection is an initial assignment and starts no wait.
_Avoid_: billing period, session expiry

**Subscription**:
An Account's recurring purchase of one Character slot and any Additional
character packs under one shared monthly or annual billing schedule.
_Avoid_: OSRS membership, character link

**Renewal grace**:
The seven days of continued Paid access after a Subscription's renewal
payment first fails, ending at a deadline the app fixes from that renewal
invoice. Paying afterwards restores the Character assignments that were paid
when it ended, except Characters the user released meanwhile.
_Avoid_: dunning, retry period

**Primary character**:
The Character selected to retain free access when an Account's paid access
ends.
_Avoid_: currently logged-in character

**Free tier**:
App access for one Character with a Recommendation allowance and full access
to trading history.
_Avoid_: trial, F2P

**Recommendation allowance**:
An Account can use 100 recommendations per week on its one free Character.
A buy Offer based on a Suggestion counts once across Browser and Plugin
sessions. Browsing, Skips, polling and retries are free.
_Avoid_: request limit, viewing limit

**Usage window**:
An Account's fixed seven-day (168-hour) allowance period, starting with its first
Recommendation or Quote request on the free slot when no window is open.
Later requests do not extend it.
_Avoid_: calendar day, sliding window

**Sell guidance**:
The only advice a free slot Character receives once its Account's Usage window
holds the whole Recommendation allowance: how to sell the units of buys counted
against the allowance, in any later window, until those units are sold.
_Avoid_: free advice, sell recommendation

**Paid access**:
Unlimited recommendations for a Character assigned to a purchased or granted
Character slot.
_Avoid_: OSRS membership, trial

**OSRS membership**:
A Character's access to members-only OSRS content, independent of its Account's
app Subscription.
_Avoid_: Paid access, Free tier

**Game session**:
One Character's logged-in presence in OSRS, limited to one device at a time.
An Account may have none, one, or several of its Characters in Game sessions
at once, independently of their Character assignments.
_Avoid_: Plugin session, Browser session, Character assignment

**Linked device**:
A registered RuneLite installation authorized to act for an Account across
one or several concurrent Characters.
It may be revoked without deleting its historical provenance.
_Avoid_: account, client

**Browser session**:
An authenticated browser access period for an Account.
_Avoid_: account, device

**Plugin session**:
An authenticated access period for a Linked device. Revoking it does not remove
the device's recorded provenance.
_Avoid_: linked device

**Account action**:
A single-use permission, proven by a link sent to an email address, that
authorizes one Account transition: verifying an address, resetting a
forgotten password, adopting a proposed address. It has one purpose and
authorizes nothing else, it can be redeemed at most once, and it expires.
_Avoid_: token, session, invitation

**Competing signups**:
Registrations of one pending address from more than one browser. The service
cannot tell which password is the mailbox owner's, so activation asks whoever
opens the link to choose one.
_Avoid_: duplicate Account, conflict

**Supersession**:
What issuing a replacement Account action does to the Account's older live
actions of the same purpose: it ends them. A person who asks for a second
verification link has exactly one usable link afterwards, not two.
_Avoid_: revocation, expiry

**Deletion receipt**:
The minimal retained record that an Account was deleted, used to prevent a
restore from resurrecting it.
_Avoid_: account archive, backup

**Cancellation obligation**:
The Stripe Customer and Subscription references kept after an Account is
deleted, until Stripe confirms that nothing can charge the deleted Account.
_Avoid_: pending refund, billing archive
