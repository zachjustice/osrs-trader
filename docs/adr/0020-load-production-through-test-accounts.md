---
status: accepted
---

# Load the production deployment through Test Accounts

Load and QA runs measure the production host, the declared hardware the
service actually runs on, and sign in only as Test Accounts that live in the
production journal beside people's Accounts. A run never needs a person's
credentials, and the operator can tell its Accounts apart from theirs.

Each Test Account holds one granted Character slot outside any Subscription,
the one exception to purchasing capacity through a Subscription (ADR 0015).
Stripe never sees it, the billing sweep never selects it, and it never lapses.

## Considered options

- **A disposable rehearsal host.** It measures other hardware and data than
  production runs, and it is a second host to set up and keep in step.
- **Free tier Test Accounts.** The Recommendation allowance leaves them Sell
  guidance after ten ideas a day, so the load would describe a cheaper server
  than paying use.
- **A Subscription per Test Account.** One deployment holds one Stripe mode, so
  on production every run would carry live charges, webhooks and renewals.
- **An allowance bypass.** It changes the code path being measured, and a
  switch that grants unlimited recommendations is a liability on a public
  service.

## Consequences

- Load shares the journal and its write lock with real traffic, so a run during
  public use slows that use.
- Test Accounts are in every production backup, and deleting one is an Account
  deletion, with its downtime.
- A soak against the host starts its own flip-backup.service once, so a run
  publishes one real backup and pings the heartbeat.
- Drills that restore or replace a journal still work on copies, never on the
  live journal.
