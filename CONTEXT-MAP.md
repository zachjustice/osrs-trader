# Context Map

## Contexts

- [Market intelligence and RuneLite interaction](./CONTEXT.md): derives market
  quotes and presents them without owning personal trading records.
- [Portfolio and trade record](./docs/contexts/portfolio/CONTEXT.md): records
  offers, their evidence, occupancy, realized flips, and operator decisions.
- [Accounts and access](./docs/contexts/accounts/CONTEXT.md): identifies the
  account that owns a portfolio and authorizes its browser and plugin access.
  Its own decisions are in [`docs/contexts/accounts/adr/`](./docs/contexts/accounts/adr/).

## Relationships

- **Market intelligence → Portfolio**: Market Snapshots produce Quotes; a
  Portfolio receives the resulting Suggestions and records Decisions.
- **Portfolio → Market intelligence**: portfolio evidence can calibrate market
  estimates, but never changes another portfolio's recommendations.
- **Accounts and access → Portfolio**: an Account owns exactly one Portfolio;
  its linked devices may capture its current trading state.
