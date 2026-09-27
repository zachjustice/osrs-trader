---
status: accepted
---

# Hand-roll the device grant instead of depending on Fosite

The RFC 8628 device-authorization grant and the Plugin credential families it
mints are implemented directly over `internal/journal`'s step-05
repositories. `flip` takes no OAuth server dependency.

`plans/userlogin/README.md` originally selected `ory/fosite`, and issue #88
gated that choice on evidence. The gate failed. No tagged Fosite release
implements RFC 8628; the only revision that does is an unreleased `master`
snapshot with no clock seam, whose storage contract wants per-artifact writes
inside a transaction the library opens, keyed by its own request identifier --
none of which the journal's atomic, self-transacting, session-keyed
repositories can supply without being rewritten. It also links `testing`, a
mocking framework, gRPC and two tracing exporters into the `flip` binary.
[`docs/device-grant-library-review.md`](../../../device-grant-library-review.md)
records the measurements, the source citations, and the two questions the
library did pass.

What the library would have supplied and we now owe ourselves: the
pending/denied/expired distinction the token endpoint must report (the storage
layer collapses it on purpose), a bearer-validation read, and translation of
every storage error into a sanitized OAuth code. The credential-containment
guarantees the adapter's integration test was meant to prove are kept as
tests over the storage layer instead.

Revisit only if Fosite releases the device grant in a tagged version that
takes its time from an injectable source and whose device-flow handlers do not
import its mock package.
