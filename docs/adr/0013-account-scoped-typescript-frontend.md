# 0013: Account-scoped TypeScript frontend

## Decision

React and Vite remain inside the Go-served application. Production and tests
use strict TypeScript. The frontend is replaced in stages: foundations and
sign-in (#281), Home (#273), supporting access (#274), Account (#275–#277),
then History (#278–#280). Unfinished routes explain availability; importing
the retired trading workspace would make the new boundaries optional.

TanStack Router owns typed navigation and access coordination. TanStack Query
owns server responses; loaders resolve Query without retaining personal
records in route context or loader data. Query reads refresh on entry, stale
tab return and reconnect, with explicit freshness and transient-read retries.
Writes require explicit actions and never get generic retries or offline queues.

Zod validates unknown success and error bodies in one fetch client and infers
wire types. The client owns cookies, CSRF, cancellation and safe errors.
Only a confirmed CSRF rejection permits one mutation retry. Credential forms
call Session directly, keeping passwords out of Query and mutation caches.

Session owns the Account generation. Retirement aborts in-flight work, clears
both caches and replaces protected UI lifetimes before exposing a new Account.
Transport checks the captured generation after response receipt, including
when an underlying request ignores abort. Identity is resolved through the
Account API, never accepted from a login response or a cookie. Browser page
cache retirement and stale identity refresh prevent another session's Account
from inheriting a frozen UI.

Application composition imports features and shared UI. Features consume the
session, safe API errors and navigation interfaces; UI never imports features
or infrastructure. Infrastructure imports neither. Type-aware ESLint and
behavioral lint fixtures enforce these directions, network ownership, handled
promises and effect restrictions. The only effect adapter is
BrowserLifecycle: external document events require subscriptions and cleanup.
Derived render values, events, callback refs and external-store subscriptions
cover the delivered feature behavior.

Tailwind expresses Landing C's semantic visual tokens. Native controls cover
the delivered forms and decisions; React Aria wrappers are added only when
complex controls need their interaction model. No complex interaction in
this slice justifies installing React Aria yet. Native forms, React state and
Zod provide accessible submission without another form or global state owner.
Prettier, ESLint, TypeScript, Vitest and Playwright provide one executable
verification path; browser projects include Firefox and real WebKit.

## Consequences

Personal investigation state will have one Account-scoped in-memory owner in
History's tickets. It must survive navigation within a document while staying
out of URLs, browser history payloads and persistent storage. No unused
History state scaffolding is introduced here.

The authorization referrer boundary requires full document navigation.
Native approval/denial still use the backend's CSRF fields and callback
redirects; opaque handle context retains its existing limited lifetime.
All other credentials, personal data and raw exceptions stay out of storage,
logs and error diagnostics. Recovery offers retry/reload using safe copy.
Hosted reporting relays a closed failure grammar through the Go server
([ADR 0014](0014-relay-browser-failures-to-sentry-eu.md)).

Backend contracts, fixture producers and security/Plugin journeys remain
independent of staged UI delivery. Browser tests for retired screens are
replaced by delivered-slice tests; their server contracts and fixtures remain.
