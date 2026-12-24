# Quality Flipping Algorithm (QFA)

**$1 a month or 100 free recommendations a week.** QFA suggests items,
prices and quantities in RuneLite. You place and confirm every offer.

One OSRS Character gets the free allowance. Each suggested buy you place
counts once. Browsing and skipping are free. The first recommendation or
quote request starts a seven-day window. At 100, new buy advice pauses until
reset. Sell guidance continues for those buys.

Use Billing on the website for unlimited recommendations on one Character
at $1 monthly or $10 annually. Paid membership replaces the free slot.
Each additional $1 monthly or $10 annually adds two Characters, up to seven.

## Connect

The server starts blank. Set **Server address** to
`https://qfaplugin.online` or a trusted development server. Choose
**Connect**, sign in through your browser and approve the device.

Changing servers or upgrading from a development build that used
`.runelite/plugin-data/flip-copilot`? Before upgrading, let all
queued offers upload and confirm their receipt in History. If any are
missing, keep the connection and queue intact until resolved. Then log out
of QFA in the sidebar, install the new build if needed, change **Server address** as above and choose
**Connect**. Sign in again and approve the same account. Never copy saved
credentials or move queued offers between servers. The new build leaves
the previous folder untouched. If uploads remain there, use the previous
build and original server to finish syncing before continuing.

QFA checks tax rules with the configured server even before you connect.
The server sees your IP address. During Connect, a temporary listener on
your computer (127.0.0.1 or ::1, random port) receives the browser's reply.
QFA exchanges the code using PKCE and closes the listener. This authorizes
your QFA account. Never enter Jagex credentials into QFA.

After authorization the server receives
your account hash, character name, membership, world type, gold balance,
GE slots, offers, transactions, item lookups and trading decisions. RuneLite
does not control this server. QFA detects your Character when you log in.
QFA saves a refresh credential per server and queues offer records on disk.
After restart it can resume automatically and detect other Characters.
Queued records can upload even at the game login screen. Log out of the
plugin to disconnect. To remove local data, close
all RuneLite windows and remove only `.runelite/plugin-data/quality-flipping-algorithm`.
This removes saved connections and queued offers for all users of that folder.

## Place an offer

Open a buy slot yourself. Click the suggested item in the native GE search
row or search normally. Open the price or quantity prompt and click the
suggestion in the chatbox to fill in the number. Check the value, press
Enter to accept it and confirm the offer yourself. For a sale, select
your item and review the suggested sell price the same way.

## Price history

After you choose an item in a buy or sell offer, the chatbox shows OSRS Wiki
insta-buy and insta-sell averages. Choose 1d, 1wk, 1mo or 1yr above
the graph. The last choice is remembered across items and client restarts. It works without a
connection or plan. The Wiki sees your IP address and the item. Set
**Enable page charts** off to hide it and stop those requests. Flip yields
to other offer graphs. To use Flip's graph with Flipping Utilities, disable
**Flipping Utilities → Charts → Offer page charts**. Flip detects other offer
graphs by overlay name and leaves them in place.

## For reviewers

The [main repository](https://github.com/zachjustice/quality-flipping-algorithm)
is the source of truth. Each mirror commit names its source revision.
For a development client, check out that revision in the main repository,
enter `runelite-plugin` and run `./gradlew clean build runClient` with JDK 11.
The mirror contains only the source for the Hub's standard build.

1. Start with a blank server address. Check price history with page charts enabled and disabled.
   Configure a trusted server. Cancel Connect, then approve it. Check that
   the callback closes both times. Restart to check saved authorization.
2. With a free Character, request advice, skip it and check the allowance.
   Place a suggested buy. Verify one use and test the search and Fill
   steps above. Change items and check stale suggestions cannot fill.
3. Ask the maintainer for capped and paid test accounts. Verify continued
   sell advice at the cap and unrestricted buys for a paid Character.
   Billing opens in the browser. No purchase is needed with test access.
4. Log out of QFA, restart and check that personal advice stays disconnected.
   Review `auth/ConnectionStore` for private file handling via
   `Filepath.Unchecked`, `auth/CallbackListener` for loopback handling and
   `offers/` for queued uploads.

## License and third-party references

The QFA plugin is available under the [BSD 2-Clause license](LICENSE).
This license covers the plugin only. The server and website are separate.

`GeSearchSuggestion` uses widget constants and script parameters from
Flipping Copilot's GePreviousSearch. `OfferFiller` references Flipping
Utilities' prompt handling. `SellOfferHighlighter` references both Flipping
Utilities and RuneLite's GrandExchangePlugin. These references came from
inspecting installed binaries. QFA is independent of these projects.
Keep [their notices](src/main/resources/META-INF/QFA-NOTICES.txt) with
source and binary distributions. Price history uses the
[OSRS Wiki real-time prices API](https://prices.runescape.wiki/osrs/).
