# Portfolio and trade record

This context is the operator's record of Grand Exchange activity. It preserves
what was observed, distinguishes that evidence from current state, and derives
realized trading outcomes from it.

## Trading record

**Offer History File**:
The compact current/final snapshot of every Offer that earlier plugin versions
wrote beside the plugin's data. Only the one-time import command reads it; the
current plugin neither reads, writes nor uploads it.
_Avoid_: trade log, offer log

**Offer Tracker**:
The plugin component that observes Offers and records append-only Offer
Observations for an identified Character under an authorized Account and
Linked device.

**Portfolio**:
The persistent trading record for one Character across Game sessions and
Linked devices.
An Account owns a separate Portfolio for each of its Characters.
_Avoid_: account, wallet

**Offer**:
One identified Grand Exchange buy or sell order. Its fill only grows, it ends
at most once, and once it leaves its slot it never returns. It is not a
suggested Quote.
_Avoid_: quote, trade

**Offer origin**:
How a linked device first saw an Offer: posted (watched it being placed),
adopted (found it already in a slot at login), or imported (from an Offer
History File).
_Avoid_: source, provenance

**Offer Observation**:
An immutable observation of an Offer's cumulative state at a client-observed
time. It is evidence, not an incremental fill and not the Offer's current state.
_Avoid_: fill event, offer state

**Current offer state**:
The merge of all trusted evidence for an Offer, from any linked device in any
order. Late evidence can advance it but never move it backward.
_Avoid_: latest state, offer history, observation

**Departure**:
The permanent fact that an Offer has left its slot. It says nothing about how
the Offer ended.
_Avoid_: collection, completion, removal

**Slot occupancy**:
The Offers believed to occupy a physical Grand Exchange slot: those placed or
found there with no Departure. It is independent of whether an Offer has a
known terminal outcome.
_Avoid_: offer history, slot state

**Active Offer**:
An Offer the game shows buying or selling right now, as the plugin reads it
in one complete Grand Exchange read. A finished or cancelled Offer awaiting
collection still fills a slot but is not active. Personal advice takes its
open Offers from active Offers, never from Slot occupancy, which can lag.
_Avoid_: open offer, standing offer, slot occupancy

**Holding**:
The unsold part of a tracked purchase, derived from this Portfolio's shared
Offer evidence: buys add units, later sales consume them. Collection,
banking, logout and absence from one device's files do not end it.
_Avoid_: inventory, position, held set

**Duplicate Offer**:
An Offer shown to be the same physical order as another, because one device
adopted what another posted. It keeps its evidence but is excluded from
occupancy and derived results; the Offer established first counts.
_Avoid_: alias, merged offer

**Unresolved evidence**:
An Offer Observation retained but not trusted, because it contradicts its
Offer's established identity or outcome, or cannot be paired with one Offer.
It is excluded from derived results.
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
item in this Character's Portfolio.
_Avoid_: suggested buy price, market buy price

## Operator feedback

**Decision**:
The operator's recorded acceptance or skip of a Suggestion, including the
values shown when that choice was made.
_Avoid_: recommendation, action
