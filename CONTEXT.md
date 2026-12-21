# Market intelligence and RuneLite interaction

This context estimates viable Grand Exchange trades from public market data
and presents them to an operator. It owns market-derived language and the
plugin interaction language, but not an operator's portfolio or identity.

## Language

### Trading model & scoring

**Slot**:
One Grand Exchange trade space. A Character holds a small, fixed number of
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
The conservative estimate of fillable units at a quote's prices over its
round-trip horizon, limited by the thinner market side.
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

**Quote**:
A concrete, market-derived proposal to buy and sell one item at stated prices
and quantity within a trade horizon. It is not a Grand Exchange Offer.
_Avoid_: order, trade

**Market snapshot**:
A time-indexed shared evaluation of market conditions with no operator-specific
budget or exclusions. It is the input to personal Recommendations.
_Avoid_: user run, personal shortlist

**Recommendations**:
The operator-specific result derived from a Market Snapshot using current
constraints and configured filters. It may be empty.
_Avoid_: global shortlist

**Personal context**:
What personal Recommendations and Quotes apply beyond the market: the
Character's membership, current world restrictions, spendable gold, free Slots
and Active Offers, plus Holdings and the buy-limit estimate from its Portfolio.
Both paths use the same one.
_Avoid_: portfolio state, live state

**Capacity reason**:
A stable name for one personal constraint that reduces a Quote's quantity
below its proposal: a Holding, an Active Offer, Slots, gold or the buy-limit
estimate. It says why this Character cannot take the whole Quote, not whether the
Quote is good; that is a rejection.
_Avoid_: rejection, filter

**Recommendation**:
One saved result shown to an Account for one Character. Its items are
Suggestions.
_Avoid_: run

**Suggestion**:
One Quote included in Recommendations. A Suggestion may later receive an
operator Decision.
_Avoid_: recommendation, offer

**Exposure**:
One independent test of the strategy against the market: for a
Recommendation served on request, one Character's Suggestion of one item, at
one Horizon and semantics, from one Market Snapshot. Repeated polls of that
snapshot save the same Suggestion again as polling copies; calibration counts
the Exposure once, from the earliest request. Decisions are never collapsed
this way -- each is its own choice.
_Avoid_: poll (for the counted unit)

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

**Price History graph**:
The Chatbox chart of an item's market prices over a selected period.
It shows what players paid to buy immediately (insta-buy) and received
for selling immediately (insta-sell), in GP per item.

**Price History mode**:
The player's preference for which graph occupies the Chatbox. Off keeps
Flip's graph hidden, Auto gives another plugin's graph priority, and
Override gives Flip's graph priority.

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
It shows only while the search box is empty: once the user types, the plugin
hides its row so it never covers a search result.

**Sidebar**:
The plugin's own panel in RuneLite's side panel area, holding the connection
card, offline notice, trade card (or message card), and Stats card.
_Avoid_: Plugin Panel

**Connection card**:
The Sidebar's top card: which Account, Linked device and Character this
RuneLite feeds, and the one control that moves its Plugin
session on (Connect, Cancel, Reconnect, a device choice, or Check again).
With no server address set it says so and offers nothing to press.
_Avoid_: login panel, account card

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
suggested sell price, ticked with the wiki's insta prices and the break-even
price: against the operator's last buy while they hold an unsold part of it,
else against the suggested buy price.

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
Writing a suggested value into an open Price or Quantity Prompt by clicking
the Suggestion line or pressing the optional Fill hotkey. The player accepts
the value and confirms the Offer. Distinct from an order "filling" on the
Grand Exchange.
_Avoid_: auto-fill

**Suggestion line**:
A clickable line alongside the prompt's native title, e.g. "Suggested price
(E): 155". It displays the suggested value and, if configured, the Fill hotkey.

**Break-even price**:
The sell price at which a sell offer nets zero profit after tax against
the operator's held buy price, or against the card's suggested buy price when
they hold nothing.
