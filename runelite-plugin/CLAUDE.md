# CLAUDE.md (runelite-plugin/)

## What this is

Flip Copilot is a RuneLite plugin. RuneLite is a third-party OSRS game
client. The plugin shows the `flip` CLI's live shortlist inside the game
client. The plugin reads Grand Exchange offer data from the game. The
plugin fills the price box or the quantity box only when the user presses a
hotkey or clicks a button. The plugin never fills a box on its own.
`plans/done/2026_08_16-runelite-plugin.md` is the spec for this plugin. Read it before you
change plugin behavior.

## Rule: no automatic fills

Auto-fill without a user action can break the Grand Exchange rules of the
game. Fill and Focus must run only after a hotkey press or a button click.
Do not add code that fills a box or opens a prompt without a direct user
action.

## Screens and UI parts

Use these names for game screens and plugin UI parts. Do not use other
names for these same parts.

**GE Overview.** The GE Overview is the main Grand Exchange window. The GE
Overview shows 8 GE slots.

**GE slot.** A GE slot is one trade space on the GE Overview. The game has
8 GE slots. Each GE slot holds one offer or stays empty.

**Offer Setup screen.** The Offer Setup screen opens after the user clicks
a GE slot or picks an item to trade. The game itself labels this screen
"Set up offer". The Offer Setup screen shows the offer type, the price, and
the quantity.

**Chatbox.** The Chatbox is one game dialog. The game reuses the Chatbox
for many jobs: the Price Prompt, the Quantity Prompt, bank text entry, and
shop text entry. Read the Chatbox title text to tell these jobs apart.

**Price Prompt.** The Price Prompt is the Chatbox when its title reads "Set
a price for each item:". The Price Prompt opens for a buy offer and for a
sell offer.

**Quantity Prompt.** The Quantity Prompt is the Chatbox when its title
reads "How many do you wish to buy?". The game shows this same title for a
buy offer and for a sell offer.

**Item Search screen.** The Item Search screen opens when the user starts a
new buy offer. The user types an item name into the Item Search screen.

**search-suggestion row.** The search-suggestion row is a one-click row
inside the Item Search screen. The game fills this row with the last item
the user searched. The plugin repaints this row with the current candidate
instead.

**Sidebar.** The Sidebar is the plugin's own panel, shown in RuneLite's side
panel area (RuneLite's generic term for this kind of panel is "Plugin
Panel"). The Sidebar shows an offline notice, one trade card, the Skip and
Refresh buttons, the trade-horizon picker, and a Stats card. Skip and Refresh are the only buttons,
because both only ask the server for a fresh shortlist -- neither writes to
a live Grand Exchange box. Filling a price or a quantity stays hotkey-only:
a button that writes into a live Grand Exchange box is one stray click from
a real offer. Do not add a fill button. `ui/PanelTheme.java` holds the
Sidebar's colours and fonts and states the two rules every widget follows:
blue always marks the low side of a spread and orange the high side, and
gold always marks money the operator is being asked to commit. Read it
before you add a widget.

**Trade card.** The trade card is the Sidebar's main block. It shows the item
icon, the item name, the Spread Rail, and then four groups of label/value
rows: the order to place (buy at, sell at, quantity, max buy limit, total
cost), what the model expects if it fills (profit each, ROI, expected
profit, gp/slot-hr), the wiki's live prices, and the operator's own last
trades. Every group shares one horizontal gutter (`GUTTER_PX`) so all values
right-align to a single column. Put one value on one row. Do not put two
values on one row.

The card also renders for an item with no fitted buy/sell plan at all (too
little price history, or genuinely no profitable spread) -- the order-to-place
and if-it-fills rows show a dim dash instead of hiding the whole card, so the
operator viewing an unprofitable item's offer still sees its insta prices,
their own last trades, and (if the item fails a shortlist check) the
rejection reason. Max buy limit does not depend on a fitted plan and always
shows a real number.

The "Buy at" row's colour carries a second meaning beyond the buy/sell-side
rule below: blue when the trade is estimated profitable, gold (`EVEN`) at
breakeven, red (`LOSS`) when unprofitable -- the same colours
`SellOfferHighlighter` already paints in-game against break-even, reused here
against the current recommended sell price instead. See `ui/PanelTheme.java`'s
rule 1 for why this doesn't conflict with "blue always means the buy side."

**Stats card.** The Stats card is the last block in the Sidebar. It shows
what the operator's finished flips made: profit, flips, and ROI. A picker at
the right of its header sets the time range. The ranges are All, Session,
1hr, 12hr, 24hr, and 1 week. Session starts at each login. A world hop does
not start a new session.

The card counts flips only. A flip is one buy matched to one sell of the
same item. The server does this match and the plugin does not repeat it: the
plugin reads `GET /api/flips` and keeps the lots in `ui/StatsLedger.java`,
sorted by sell time with running totals. A range is then a search, not a
scan, so a change of range makes no request. The plugin reads the server
again only after the server accepts a finished offer
(`OfferTracker.setOnOffersPushed`). A sale of an item the operator did not
buy, such as loot, is not a flip. The card does not count it.

**Spread Rail.** The Spread Rail is the drawn bar in the trade card
(`ui/SpreadRail.java`). The bar runs from the suggested buy price to the
suggested sell price. Grey ticks mark the wiki's insta-buy and insta-sell
prices. A gold tick marks the Break-even price. The rail paints a legend
below itself that names each tick it drew, and only the ticks it drew.

**Help text.** Every label, value, and section header in the Sidebar carries
a tooltip. Write each tooltip in ASD-STE100 Simplified Technical English:
one idea to a sentence, active voice, present tense, common words. Pass the
text through `PanelTheme.tooltip`, which puts each sentence on its own line.
Give a new row help text when you add it.

**Message card.** The message card replaces the trade card when there is
nothing to trade: no candidates, no quote for the open offer, or a quote
still loading. It shows a title and one line that tells the operator what to
do next.

**Offline notice.** The offline notice is a red line above the trade card.
It appears only when `flip web` is unreachable. A healthy connection shows
no badge. A failed poll only shows this notice; it never blanks the trade
card, because the operator may still be reading those numbers.

Run `./gradlew panelPreview -Pout=<file>.png -Pmode=candidate|quote|empty|slots-filled|offline|stats`
to paint the Sidebar to a PNG and check a layout change without a game
client.

## Behavior terms

**Trade horizon.** The trade horizon is the time for the whole trade: the
buy and then the sell. The server prices every item for one horizon. The
horizon is stated in minutes and covers both legs. The tiers are 30, 60,
240, and 480 minutes (`ui/TradeHorizonTier.java`). The picker sits in the
actions row, next to Refresh, because the pick changes what the trade card
shows. It is not in the Stats card header: the Stats range only changes how
you read what already happened.

The plugin holds the tier list as constants. The server has no endpoint that
lists its tiers. A tier the server does not have gets a 422. This is on
purpose. Do not make the plugin pick a near tier instead.

A tier change is a new question, so the plugin drops the whole showing
session before it asks again: the skip set, the pin, the shortlist, the run
id, the viewing item's quote, and the quote cache. The plugin also bumps the
session generation (`RecommendationSession.generation()`). A reply that was
already in flight under the old tier is then dropped when it lands, instead
of writing the old tier's numbers under the new tier's label.

**Candidate.** A candidate is one item from the live shortlist.

**Skip pointer.** The skip pointer marks the current candidate in the
Sidebar. The Skip button moves the skip pointer to the next candidate. The
skip pointer resets to the first candidate only when a new shortlist run
arrives.

**Viewing item.** The viewing item is the item ID of the Offer Setup screen
the user has open right now. The viewing item can differ from the skip
pointer's candidate. Open an Offer Setup screen for an item and the plugin
does not move the skip pointer.

**Fill.** To fill means to write a suggested value into an open Price
Prompt or Quantity Prompt. A fill runs only after a hotkey press or a
button click.

**Focus.** To focus means to open the Price Prompt or the Quantity Prompt
for the user, without a value in it. A focus runs only after a hotkey
press. The user then types the value by hand.

**Suggestion line.** The suggestion line is the text the plugin writes in
place of a prompt's native title, for example "Suggested price (E): 155".
The letter in parentheses is the fill hotkey. The plugin drops the
parentheses when the user has not set a fill hotkey.

**Break-even price.** The break-even price is the sell price at which a
sell offer makes no profit and no loss, after tax, against the item's last
buy price. The plugin colors game text blue above this price, red below it,
and gold at this price. `SellOfferHighlighter` and `GeOverviewHighlighter`
paint this on the Offer Setup screen and the GE Overview's 8 slots.

On the buy side there is no cost basis yet, so the same colors mark a
different price: `BuyOfferHighlighter` colors the buy price on the Offer
Setup screen against the after-tax proceeds of the algorithm's current
recommended sell price for that item (`GET /api/quote/{item_id}`, cached by
`QuoteCache`) -- blue below that price, red above, gold at it, no color if
the algorithm has no live quote for the item. Lower is the profitable
direction for a buy price, so the color rule is the mirror image of the
sell side's.

**Last buy price.** The last buy price is the most recent price the plugin
saw the user pay for one unit of an item. The plugin uses the last buy
price to compute the sell-side break-even price.

**Live shortlist.** The live shortlist is the shortlist the plugin polls
from the `flip web` server every 12 seconds. The live shortlist differs
from the CLI's own journaled shortlist from `flip run`.

**Offer Tracker.** The Offer Tracker watches every GE offer in every GE slot.
It keeps `trades.json` as the compact current/final parent-offer snapshot used
for FIFO matching. Separately, it appends every observed cumulative
fill/spent/state change to a durable outbox. On each fixed UTC five-minute
boundary, it snapshots every active offer on the client thread and triggers one
shared batch for all slots. These are client observation times, not exact
game-server fill times. Only a server acknowledgement removes an outbox event;
a permanent rejection is written in full to the dead-letter JSONL first. See
the root `CLAUDE.md` for the Offer History File and observation ledger.

## Thread rules

The game runs its own events on one thread: the client thread. RuneLite
fires `GameTick` and `VarClientIntChanged` on the client thread. Swing runs
on a different thread: the EDT (Event Dispatch Thread). Hotkey presses and
button clicks arrive on the EDT.

Move code from the EDT to the client thread with `ClientThread.invokeLater`
before you read or change game state, such as a widget or a varc value.
Move code from the client thread to the EDT with
`SwingUtilities.invokeLater` before you read or change Sidebar state, such
as the skip pointer or the candidate list.
