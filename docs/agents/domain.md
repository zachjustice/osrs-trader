# Domain

## OSRS and RuneLite constraints

An OSRS account plays on one device at a time; switching between mobile and
desktop means logging out, usually 30+ seconds. Only the RuneLite desktop
client runs plugins.

The game fixes Grand Exchange Slots: 3 for free-to-play Characters, 8 for
members even on free-to-play worlds (world type restricts items, not Slots).
`flip` reads game state; it cannot change Slots.

## Vocabulary

[`CONTEXT-MAP.md`](../../CONTEXT-MAP.md) names the contexts; each has a
`CONTEXT.md` glossary. Read the owning context's glossary when naming a domain
concept (issue title, proposal, test name) and use its term, never one under
_Avoid_. Open another context's glossary only when the change crosses a
relationship in the map. A missing term means invented language or a real gap
(note it for `/domain-modeling`).

## ADRs

Read an ADR in [`docs/adr/`](../adr/) when the work touches its decision;
`docs/model.md` and `docs/architecture.md` link many where they apply. When
your output contradicts one, say so:

> _Contradicts ADR-0009 (separate browse and live allocation), but worth reopening because…_
