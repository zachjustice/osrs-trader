# Portfolio and trade record

This context is the operator's record of Grand Exchange activity. It preserves
what was observed, distinguishes that evidence from current state, and derives
realized trading outcomes from it.

## Trading record

**Offer History File**:
The compact current/final snapshot of every Offer observed by the RuneLite
plugin. It complements, but does not replace, Offer Observations.
_Avoid_: trade log, offer log

**Offer Tracker**:
The plugin component that observes Offers and produces both the Offer History
File and append-only Offer Observations.

**Portfolio**:
One account's trading record for one RuneScape character and its single active
game session.
_Avoid_: account, wallet

**Offer**:
One identified Grand Exchange buy or sell order. An Offer has a current state
derived from its observations; it is not a suggested Quote.
_Avoid_: quote, trade

**Offer Observation**:
An immutable observation of an Offer's cumulative state at a client-observed
time. It is evidence, not an incremental fill and not the Offer's current state.
_Avoid_: fill event, offer state

**Current offer state**:
The latest authoritative state of an Offer for operating the Portfolio. It is a
projection of evidence and may differ from late historical evidence.
_Avoid_: offer history, observation

**Slot occupancy**:
The Offer currently occupying a physical Grand Exchange slot, if any. It is
independent of whether that Offer has a known terminal outcome.
_Avoid_: offer history, slot state

**Flip**:
A realized trading outcome made by matching acquired buy units to later sold
units. A proposed buy/sell Quote is not a Flip.
_Avoid_: trade, recommendation

**Matched lot**:
The quantity of one buy that is paired with a later sell to derive part of a
realized Flip.
_Avoid_: position, order

**Last buy price**:
The most recent price the operator was observed to pay for one unit of an
item.
_Avoid_: suggested buy price, market buy price

## Operator feedback and capture

**Decision**:
The operator's recorded acceptance or skip of a Suggestion, including the
values shown when that choice was made.
_Avoid_: recommendation, action

**Capture**:
The authority for one linked device to update a Portfolio's current Offers and
Slot occupancy.
_Avoid_: ownership, lock

**Capture epoch**:
One continuous version of Capture by a linked device. Evidence from an older
epoch remains historical evidence but cannot update current state.
_Avoid_: session, generation

**Unresolved evidence**:
An Offer Observation retained without a trustworthy association to an Offer.
It is excluded from derived trade totals until its identity is known.
_Avoid_: invalid event, discarded observation
