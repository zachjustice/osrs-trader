# Domain Docs

How the engineering skills should consume this repo's domain documentation when exploring the codebase.

## Before exploring, read these

- **`CONTEXT-MAP.md`**: it identifies the context that owns the work. Read
  that context's `CONTEXT.md`; read another context only when the change
  crosses the relationship named in the map.
- **`docs/adr/`**: read root ADRs that affect the work. Also read a context's
  `docs/adr/` when that context has one.

If any of these files don't exist, **proceed silently**. Don't flag their absence; don't suggest creating them upfront. The `/domain-modeling` skill (reached via `/grill-with-docs` and `/improve-codebase-architecture`) creates them lazily when terms or decisions actually get resolved.

## File structure

This repository has a root market-intelligence context and separate Portfolio
and Accounts contexts:

```
/
├── CONTEXT-MAP.md
├── CONTEXT.md                         ← market intelligence and RuneLite UI
├── docs/
│   ├── adr/                           ← root decisions
│   └── contexts/
│       ├── portfolio/CONTEXT.md
│       └── accounts/
│           ├── CONTEXT.md
│           └── adr/               ← accounts decisions
└── internal/
```

## Use the glossary's vocabulary

When your output names a domain concept (in an issue title, a refactor proposal, a hypothesis, or a test name), use the term as defined in the owning context's `CONTEXT.md`. Don't drift to synonyms the glossary explicitly avoids.

If the concept you need isn't in the owning glossary yet, that's a signal:
either you're inventing language the project doesn't use (reconsider) or
there's a real gap (note it for `/domain-modeling`).

## Flag ADR conflicts

If your output contradicts an existing ADR, surface it explicitly rather than silently overriding:

> _Contradicts ADR-0007 (event-sourced orders), but worth reopening because…_
