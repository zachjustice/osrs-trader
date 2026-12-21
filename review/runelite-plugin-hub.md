# Quality Flipping Algorithm (QFA) · Plugin Hub review · 20 December 2026

**Hold submission until the confirmed blockers are fixed.** Keep the current pricing model, native GE search suggestions and clickable price and quantity links. Remove the four `Client.menuAction` calls and address packaging and forbidden Java APIs. Players must still submit their own offers. Paid access remains the largest discretionary review risk.

For current packaging, storage and pricing see the [QFA submission guide](../runelite-plugin/README.md). The findings below reference the reviewed revisions.

Reviewed local `c5fd9578` and [public main at a7069d50](https://github.com/zachjustice/quality-flipping-algorithm/tree/a7069d50dcae6d36f331a1ec44089048c5a78683/runelite-plugin). The branches diverge. References below use the public revision, with Java paths relative to [com/qualityflippingalgorithm](https://github.com/zachjustice/quality-flipping-algorithm/tree/a7069d50dcae6d36f331a1ec44089048c5a78683/runelite-plugin/src/main/java/com/qualityflippingalgorithm). The blockers apply to both.

## Spec

### 1. Retain paid access and disclose the limits

Current terms are $1 a month or 100 free recommendations a week for one Character. Only suggested buys you place count. Additional Characters require paid capacity. Viewing an idea alone does not spend the allowance. Sell guidance for allocated holdings continues. Purchased slots have unmetered advice. See `internal/access/policy.go:13–28,91–100`, `internal/tradelog/web/recommendations_api.go:142`, `billing_api.go:60` and `ui/AccessGuide.java:113–128`, where the sidebar offers an upgrade.

[RuneLite’s rule for new plugins since October 14, 2026](https://github.com/runelite/runelite/wiki/Rejected-or-Rolled-Back-Features#plugins-which-interface-with-paid-external-services) leaves significance to reviewers. A RuneLite member [told another GE suggestion plugin to keep everything free](https://github.com/runelite/plugin-hub/pull/20305#issuecomment-6903026592). This is strong evidence about review practice, though nobody has ruled on this plugin. Moving checkout to the web or hiding the upgrade button leaves the server limit intact.

**Submission plan.** Keep monetization and describe both tiers, the reset window and the upgrade flow in the README and submission PR. [Flipping Copilot has a premium account interface](https://github.com/cbrewitt/flipping-copilot/blob/bae6c6814dc0287a95c1a3ffac0ab8f2fc8dbf56/src/main/java/com/flippingcopilot/ui/PremiumInstancePanel.java#L94-L126) and [was already listed in September](https://github.com/runelite/plugin-hub/commit/77144b785677d452541cbea231578984b058b924). RuneLite allows some older plugins to retain exceptions. I found no equivalent approval of this allowance for a new submission under the October rule.

### 2. Explicitly forbidden GE actions

`QfaPlugin.java:552–635,735` registers the key handler even when disconnected. The following calls dispatch widget operations through `Client.menuAction`.

| Default | Effect | Call site under `fill/` |
| --- | --- | --- |
| Enter | Confirms a prepared offer when the numeric prompt is closed | `GeOfferConfirmer.java:89` |
| B or S | Selects Buy or Sell | `GeOfferTypeClicker.java:112` |
| Tab | Selects a suggested or previous item | `GeSearchSuggestion.java:266` |
| Unbound | Opens price or quantity | `OfferFocuser.java:151` |

[RuneLite permits one unrelated collection-log operation](https://github.com/runelite/runelite/wiki/Rejected-or-Rolled-Back-Features#sensitive-apis). A reviewer [closed Grand Exchange Hotkeys for this API use](https://github.com/runelite/plugin-hub/pull/15549#issuecomment-5442619888). Remove these calls, their key bindings and hints. In `GeSearchSuggestion`, remove the Tab shortcut and retain the interactive row. Disabling the defaults leaves forbidden code in the JAR. [Jagex also restricts generated input](https://legal.jagex.com/docs/rules/macro-and-client-features-not-permitted).

### 3. Keep native search suggestions and click-to-fill

[Flip Assistant was merged as a new plugin on December 14, 2026](https://github.com/runelite/plugin-hub/pull/21370). Its [submitted revision](https://github.com/runelite/plugin-hub/blob/633abb7f50bdf56fe88671ce8d9d028ab6b1c714/plugins/flip-assistant) includes both behaviors. That gives these features direct precedent under recent review practice.

- **Search.** `fill/GeSearchSuggestion.java:301–328,440–442` rewrites the previous item and binds selection script 754 on the row. [Flip Assistant uses the same script and listener parameters](https://github.com/JohnFok119/flip-assistant/blob/269e59c961a2ee783783bb086482aba225e315ff/src/main/java/com/flipassistant/controller/GePreviousSearch.java#L67-L107). One difference deserves a check. Our lines 312–315 call `setHidden(false)` unconditionally on four native children. Only restore visibility that the plugin itself changed. [Jagex prohibits revealing game-hidden components](https://secure.runescape.com/m=news/third-party-client-guidelines?oldschool=1).
- **Fill.** Keep the clickable price and quantity suggestions in `fill/OfferFiller.java:236–241,280–290`. The merged plugin also [attaches click handlers](https://github.com/JohnFok119/flip-assistant/blob/269e59c961a2ee783783bb086482aba225e315ff/src/main/java/com/flipassistant/ui/OfferEditor.java#L89-L110) and [writes the numeric prompt](https://github.com/JohnFok119/flip-assistant/blob/269e59c961a2ee783783bb086482aba225e315ff/src/main/java/com/flipassistant/controller/OfferHandler.java#L188-L193). Its PR also describes an optional fill key. Verify at click time that the matching GE prompt and item are still active. A stale link must never write to chat, a different prompt or another item. Leave accepting the number and confirming the trade to the player.

### 4. Packaging and licensing blockers

The public repository has no root `runelite-plugin.properties` or `LICENSE`. Sources sit under `runelite-plugin/`. The [Hub’s v6 packager](https://github.com/runelite/plugin-hub-tooling/blob/v6/package/src/main/java/net/runelite/pluginhub/packager/Plugin.java) reads from the repository root and accepts no marker key for a subdirectory. The [standard build](https://github.com/runelite/plugin-hub#build-type) replaces Gradle build files.

Publish a plugin-only revision with root `src/main/java`, `src/main/resources`, properties, player README and a license allowing standalone JAR redistribution. [BSD 2-Clause is recommended](https://github.com/runelite/plugin-hub#licensing-your-repository). Scope that choice to the code the owner intends to license. Audit provenance first. `fill/GeSearchSuggestion.java:23–27,67–80` mentions constants from decompiled [Flipping Copilot](https://github.com/cbrewitt/flipping-copilot/blob/bae6c6814dc0287a95c1a3ffac0ab8f2fc8dbf56/LICENSE). Check any retained third-party material and preserve applicable notices. Those comments alone do not establish infringement.

### 5. Forbidden Java calls

- `offers/EvidenceBatch.java:22`, `offers/OfferObservationOutbox.java:57` and `offers/PartitionedOfferEvidence.java:101` instantiate Gson. The [Hub disallowed API list](https://github.com/runelite/plugin-hub-tooling/blob/v6/package/src/main/resources/net/runelite/pluginhub/packager/disallowed-apis.txt) checks this. Pass in the client’s injected Gson, deriving any necessary settings with `newBuilder()`. Verify existing saved files and wire fixtures still round-trip.
- `auth/ConnectionStore.java:238,346,350` calls [forbidden thread methods](https://github.com/runelite/runelite/wiki/Rejected-or-Rolled-Back-Features#forbidden-language-features) during lock contention. Return busy on a failed nonblocking attempt and schedule a bounded retry. Preserve cancellation and cross-process exclusion.

### 6. Network disclosure and consent

`QfaConfig.java:25–33` defaults to blank. Configuring an origin enables public tax requests before Connect and on a 60-second schedule (`QfaPlugin.java:737–739,2103–2111`). The server sees the IP address. After approval, a saved connection can resume across runs and detect subsequent characters. The approval text in `web/src/features/authorization/Authorize.tsx:90–97` omits much of the data below.

| Purpose | Information to disclose | Evidence |
| --- | --- | --- |
| Character detection | Account hash as a decimal string, display name when available, profile and membership | `QfaPlugin.java:1991–1996`, `api/CharacterDetectionRequest.java:26–46` |
| Recommendations | Spendable gold, slots, active offers, membership, world type, skips and horizon | `api/RecommendationRequest.java:30–41` |
| History and pricing | Item lookups, offers, prices, quantities, fills, timestamps and decisions | `api/FlipApiClient.java`, `offers/OfferObservation.java:45–73` |

Use an accurate Hub marker warning. A [RuneLite reviewer explained that the marker can cover networking](https://github.com/runelite/plugin-hub/pull/20305#issuecomment-6873040841). The alternative is [default-off settings with the prescribed warning](https://github.com/runelite/example-plugin/blob/master/AGENTS.md#config) and checks before every request. Explain the destination, automatic detection, saved authorization, queue retention, logout and deletion before approval. Minimize identifiers and update frequency.

**Logging out of OSRS can trigger uploads.** While the plugin remains connected, it drains queued offers across the connected account’s characters, even at the game login screen. Routine checks wait five minutes plus up to 30 seconds. Completion, cancellation, login, logout and reconciliation can prompt earlier delivery. Explain how to disconnect in the plugin (`offers/EvidenceDelivery.java:29–54`).

Document the short-lived loopback-only callback (`auth/CallbackListener.java:120–142`) for manual review. It is a listener. Outgoing requests use injected OkHttp. The application’s refresh credential is distinct from a Jagex login. The source shows HTTPS for remote origins and disabled redirects on authenticated requests.

## Standards

### 1. Align the repository guidance with click-to-fill

`fill/OfferFiller.java:203–209,238` describes a click exception and installs it even with the Fill hotkey unset. [ADR 0004](../docs/adr/0004-never-auto-fill-a-ge-box.md) and [the plugin guide](../runelite-plugin/AGENTS.md) only mention hotkey-triggered filling. Record the user-approved exception for direct clicks on the suggestion in an open GE number prompt. Preserve the restrictions on unattended fills and sidebar actions.

### 2. Storage may stall the game client

`offers/OfferTracker.java:444–462,529–531` calls the recorder on GE callbacks and ticks. `offers/PartitionedOfferEvidence.java:598–605,890–897` can synchronously persist changes. `offers/OfferObservationOutbox.java:69,82,304` takes blocking locks and flushes data. Another RuneLite process or slow disk can stall the client. Capture immutable state on the client thread and serialize disk work on a worker, retaining event order, account boundaries and durability. Test contention with two clients. See [RuneLite’s threading guidance](https://github.com/runelite/example-plugin/blob/master/AGENTS.md#threading--concurrency).

`QfaPlugin.java:114–118,1016–1019` builds a path under `user.home` and omits `internalName`. The [official template](https://github.com/runelite/example-plugin/blob/master/AGENTS.md#file-io) calls for a matching internal name and [Filepath](https://static.runelite.net/runelite-client/apidocs/net/runelite/client/util/Filepath.html) from `getPluginDirectory()`. Current storage uses Java NIO directly. Confirm how to preserve private permissions, atomic updates and locking with reviewers. `Filepath.Unchecked` requires manual review. Document the existing refresh file and the authorization URL logging exception consistently in the plugin guide and `auth/package-info.java`.

## Verification and release checklist

| Check | Result |
| --- | --- |
| Local `c5fd9578`, JDK 11 Gradle build | 759 passed, 2 integration probes skipped |
| Clean archive of public `a7069d50`, JDK 11 Gradle build | 789 passed, 2 integration probes skipped |
| Public revision, disposable compiled server | Session transport, plugin response contracts and TLS runtime probe all passed separately. TLS used the installed macOS RuneLite Java 17 runtime. |
| RuneLite dependency | 1.13.10 matched the [Hub pin](https://github.com/runelite/plugin-hub/blob/master/runelite.version) at review time |
| Outside this review | Live game behavior, other launcher platforms, Hub CI and maintainer approval |

- [ ] Remove the four GE `menuAction` calls and fix the Java API, storage and disclosure findings. Describe paid limits explicitly.
- [x] Choose a distinctive display name to reduce confusion with [Flipping Copilot](https://github.com/runelite/plugin-hub/blob/master/plugins/flipping-copilot). This is a recommendation.
- [x] Include `displayName`, `author`, `description`, `tags`, `plugins=com.qualityflippingalgorithm.QfaPlugin` and `build=standard` in the root properties if the class stays unchanged. Match the descriptor and marker name. A root listing icon is optional, at most 48 × 72 px. Keep the runtime icon resource.
- [ ] Give reviewers a short map of the roughly 26,600 production Java lines, setup instructions, expected server address and steps to test both allowance states. Keep developer diagnostics out of the release where practical.
- [ ] Test the search row with remembered search on and off, a typed query, an item change and a cleared suggestion. Verify that clicking a price or quantity only fills the matching open prompt, even with no Fill key set. The plugin must never confirm the offer.
- [ ] Manually check a fresh install, approval and denial, an account switch, slow storage, offline recovery, logout and disabling. Confirm no gameplay data goes out before authorization or after plugin logout.
- [ ] Follow the [submission guide](https://github.com/runelite/plugin-hub#submitting-a-plugin). Open one PR adding only `plugins/<unique-slug>` with the public HTTPS clone URL ending in `.git`, the full 40-character commit and a disclosure matching the final implementation. Check both Hub CI and Plugin Hub Checks. Update the same PR for fixes.

Suggested warning for the reviewed data flows, to revise after changes

```properties
warning=The configured third-party server receives your IP address and, after connection, your account hash, character name, membership, world type, gold balance, GE slots, offers, transactions, item lookups and trading decisions. RuneLite does not control or verify this server.
```
