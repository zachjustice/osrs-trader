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
One identified Grand Exchange buy or sell order. Its item, side, price, total
quantity, and slot never change; its fill only grows, it ends at most once, and
once it leaves its slot it never returns. It is not a suggested Quote.
_Avoid_: quote, trade

**Offer origin**:
How a linked device first saw an Offer: posted (it watched the Offer being
placed), adopted (it first found the Offer already in a slot at game login), or
imported (carried over from an Offer History File).
_Avoid_: source, provenance

**Offer Observation**:
An immutable observation of an Offer's cumulative state at a client-observed
time. It is evidence, not an incremental fill and not the Offer's current state.
_Avoid_: fill event, offer state

**Current offer state**:
The merge of all trusted evidence for an Offer, from any linked device in any
order. Late evidence can advance it but never move it backward, so its value
does not depend on delivery order.
_Avoid_: latest state, offer history, observation

**Departure**:
The permanent fact that an Offer has left its slot. It says nothing about how
the Offer ended: a departed Offer can still learn its terminal outcome later.
_Avoid_: collection, completion, removal

**Slot occupancy**:
The Offers believed to occupy a physical Grand Exchange slot: those placed or
found there that have no Departure. It is independent of whether an Offer has a
known terminal outcome. More than one occupant means a Departure has not yet
been observed.
_Avoid_: offer history, slot state

**Duplicate Offer**:
An Offer that the evidence shows to be the same physical order as another
Offer, because one device adopted what another device posted. It keeps its
evidence but is excluded from occupancy and derived results; the Offer
established first is the one that counts.
_Avoid_: alias, merged offer

**Unresolved evidence**:
An Offer Observation retained but not trusted, because it contradicts its
Offer's established identity or outcome, or its Offer could not be paired
unambiguously. It is excluded from derived results.
_Avoid_: invalid event, discarded observation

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

## Operator feedback

**Decision**:
The operator's recorded acceptance or skip of a Suggestion, including the
values shown when that choice was made.
_Avoid_: recommendation, action
