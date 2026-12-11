# Domain Docs

How to use this repo's domain documentation when exploring the codebase.

## Before exploring, read these

- **`CONTEXT-MAP.md`**: it identifies the context that owns the work. Read
  that context's `CONTEXT.md`; read another context only when the change
  crosses the relationship named in the map.
- **`docs/adr/`**: read the ADRs that affect the work.

## Use the glossary's vocabulary

When your output names a domain concept (in an issue title, a refactor
proposal, a hypothesis, or a test name), use the term the owning context's
`CONTEXT.md` defines, not a synonym it lists under _Avoid_.

A concept missing from the owning glossary is a signal: either you're
inventing language the project doesn't use (reconsider) or there's a real gap
(note it for `/domain-modeling`).

## Flag ADR conflicts

When your output contradicts an existing ADR, say so explicitly:

> _Contradicts ADR-0009 (separate browse and live allocation), but worth reopening because…_
