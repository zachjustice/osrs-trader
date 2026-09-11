# OSRS Grand Exchange Flipping

`flip` is a CLI and RuneLite plugin that scores Grand Exchange items for
profitable buy/sell flips and helps the operator place and track the
resulting orders by hand.

## Language

### Trading model & scoring

**Slot**:
One Grand Exchange trade space. The operator holds a small, fixed number of
slots — the scarce resource the tool optimizes for, since gold is not the
bottleneck.
_Avoid_: GE slot, trade slot, position

**Buy limit**:
The largest quantity of one item purchasable in a rolling 4-hour window.
Selling has no equivalent limit.
_Avoid_: buy cap, GE limit

**gp/slot-hr**:
Expected gold per slot per hour of a trade. The value the shortlist is
ranked and sized by.
_Avoid_: profit per flip, gp/hr

**Margin / net_unit**:
The after-tax gold earned on one unit of an item. `min_net_margin` is this
same value expressed as a fraction of the buy price.
_Avoid_: spread, unit profit

**Prefilter**:
The cheap first pass run on every item, using recent history, that admits
only items worth a full evaluation.
_Avoid_: first-pass filter, pre-check

**Horizon (buy window)**:
The time allowed for a buy order to fill.
_Avoid_: buy horizon

**Sell window**:
The time allowed for a sell order to fill, after the buy order fills.

**Tax**:
The Grand Exchange's sale tax, subtracted from the sell price before margin
and profit are computed.

**Shortlist**:
The ranked list of items that passed every rule, sorted by gp/slot-hr, up
to a fixed size.
_Avoid_: recommendation list

**Capturable volume (full_flow)**:
The volume the tool estimates it could actually buy or sell at its price
within the buy window.
_Avoid_: available volume, liquidity

**queue_share**:
The share of the volume at the operator's price that the operator wins
from competing players, estimated separately for the buy leg and the sell
leg.
_Avoid_: capture rate

**Fill ladder**:
The per-leg model of how many units of a trade of a given size would fill
inside its window, and how long that would take.
_Avoid_: fill curve, fill model

**Order size**:
The quantity chosen for a suggested trade.
_Avoid_: order quantity, position size

**Recommendations**:
The live, per-request-resized shortlist the RuneLite plugin polls from
`flip web`, filtered against the operator's own gold, slots, and
held/skipped items.
_Avoid_: live shortlist

### Operator data capture

**Offer History File**:
The JSON file the Flip Copilot RuneLite plugin writes at
`~/.runelite/flipcopilot/trades.json`, recording the compact current/final
state of every GE offer it observes.
_Avoid_: trade log, offer log

**Offer Tracker**:
The plugin component that watches every GE offer in every slot and
produces the Offer History File, alongside a separate durable append-only
record of every observed change.

### RuneLite plugin UI

**GE Overview**:
The game's main Grand Exchange window, showing all 8 slots.

**Offer Setup screen**:
The game screen (titled "Set up offer") for entering an offer's price and
quantity, opened from a GE slot or an item pick.

**Chatbox**:
The game's single reusable dialog. The plugin reads its title text to tell
which job — Price Prompt, Quantity Prompt, bank entry, shop entry — it is
currently performing.

**Price Prompt**:
The Chatbox titled "Set a price for each item:", for both a buy and a sell
offer.

**Quantity Prompt**:
The Chatbox titled "How many do you wish to buy?", for both a buy and a
sell offer.

**Item Search screen**:
The game screen for typing an item name when starting a new buy offer.

**search-suggestion row**:
The one-click row in the Item Search screen that the game fills with the
user's last search; the plugin repaints it with the current candidate.

**Sidebar**:
The plugin's own panel in RuneLite's side panel area, holding the offline
notice, trade card (or message card), and Stats card.
_Avoid_: Plugin Panel

**Trade card**:
The Sidebar's main block for one item: its order-to-place values,
expected-fill values, live wiki prices, and the operator's own last
trades.

**Message card**:
The card that replaces the trade card when there is nothing to trade.

**Stats card**:
The Sidebar's block showing the operator's finished-flip totals — profit,
flips, ROI — over a selectable time range.

**Spread Rail**:
The bar drawn in the trade card from the suggested buy price to the
suggested sell price, ticked with the wiki's insta prices and the
break-even price.

**Offline notice**:
The line shown above the trade card only when `flip web` is unreachable.

**Trade horizon**:
The tiered duration (30, 60, 240, or 480 minutes) the server prices one
item's whole trade — buy leg and sell leg together — against. Distinct
from the buy window and sell window, which name the two phases inside one
trade horizon.

**Candidate**:
One item from the Recommendations.

**Skip pointer**:
The Sidebar's marker for the current candidate; advanced by the Skip
button, reset only when a new shortlist run arrives.

**Viewing item**:
The item ID of the Offer Setup screen currently open; may differ from the
skip pointer's candidate.

**Fill (plugin action)**:
Writing a suggested value into an open Price or Quantity Prompt, run only
from a hotkey press or button click. Distinct from an order "filling" on
the Grand Exchange.
_Avoid_: auto-fill

**Focus**:
Opening the Price or Quantity Prompt for the user, empty, so they type the
value by hand. Runs only from a hotkey press.

**Suggestion line**:
The text the plugin writes over a prompt's native title, e.g. "Suggested
price (E): 155", naming the fill hotkey.

**Break-even price**:
The sell price at which a sell offer nets zero profit after tax against
the last buy price.

**Last buy price**:
The most recent price the plugin observed the operator actually pay for
one unit of an item.
