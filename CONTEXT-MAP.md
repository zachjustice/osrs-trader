# Context Map

## Contexts

- [Market intelligence and RuneLite interaction](./CONTEXT.md): derives market
  quotes and presents them without owning personal trading records.
- [Portfolio and trade record](./docs/contexts/portfolio/CONTEXT.md): records
  offers, their evidence, occupancy, realized flips, and operator decisions.
- [Accounts and access](./docs/contexts/accounts/CONTEXT.md): identifies the
  Account and its Characters, and governs browser, plugin and paid access.

## Relationships

- **Market intelligence → Portfolio**: Market Snapshots produce Quotes; a
  Portfolio receives the resulting Suggestions and records Decisions.
- **Portfolio → Market intelligence**: portfolio evidence can calibrate market
  estimates, but never changes another portfolio's recommendations.
- **Accounts and access → Portfolio**: an Account owns Characters, each with
  its own Portfolio; linked devices supply evidence for each Character's
  current trading state.
