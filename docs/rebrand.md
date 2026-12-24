# Quality Flipping Algorithm (QFA) cutover

The Go modules, issue links, ticket driver and publication checks target
`zachjustice/quality-flipping-algorithm`. Both Go modules build locally before
GitHub changes. The e2e module does not download the application.

1. Drain ticket workers and in-flight releases before switching. Keep the
   previous trusted driver checkout for the old origin until then. The new
   driver rejects the old origin. Never relax the publication check or replay
   pending approvals across repository identities.
2. Rename `zachjustice/osrs-trader` in GitHub, update each checkout's origin
   to `git@github.com:zachjustice/quality-flipping-algorithm.git`, and update
   external repository allowlists, CI integrations and Clove registrations.
   Verify the repository ID, branch rules, Actions secrets and deploy access.
   Run `ticket-afk.sh --check` from the updated trusted checkout before
   restarting workers. Keep the old repository name vacant for redirects.
3. Release the workflow and assembler together. Both use
   `quality-flipping-algorithm-<run>-<attempt>-<sha>`. Rebuild older artifacts
   with their matching workflow if needed. Check existing sign-in, journal
   history, a connected plugin and the subscription portal after deployment.
   Roll back with the previous application release if needed.

## Stable interfaces

- Keep `flip` as the executable and command, `FLIP_*` configuration, system
  users and units, `/opt/flip`, data paths, backup formats, object keys and
  export locks. No journal migration or data move is required.
- The [domain migration](deployment.md#production-domain) supersedes the
  earlier decision to keep the origin. Use https://qfaplugin.online. Keep
  the loopback callback, mail addresses,
  browser cookies and storage keys, authentication realm, token domains,
  recovery labels and the journal's `flip-runelite` client ID. Changing origins
  requires a separate sign-in and plugin reconnection plan.
- Retain Stripe customer, product, price and subscription IDs, metadata,
  and idempotency prefixes. Move the webhook URL with the site.
  Update display names in Stripe
  and the configured mail sender separately, then verify receipts and links.
- Preserve RuneLite's `flipcopilot` config group for settings. The Hub marker and
  descriptor use `quality-flipping-algorithm`. Drain queued offers before
  upgrading and reconnect from the new empty directory. Keep the legacy
  offer-history reader for old exports. See the [plugin release notes](../runelite-plugin/hub/README.md).
