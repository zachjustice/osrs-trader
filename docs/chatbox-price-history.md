# Chatbox price history

The [Price History graph](../CONTEXT.md#runelite-plugin-ui) follows
[Flipping Utilities' display rules](https://github.com/Flipping-Utilities/rl-plugin/blob/56660b2812232ce4feb78bf4e746930bc42b94f5/src/main/java/com/flippingutilities/ui/widgets/OfferGraphChartOverlay.java#L201-L425).
Show it after item selection in buy or sell setup and while viewing an
occupied slot. Hide it during Item Search, Price and Quantity Prompts,
on the GE Overview and outside the GE. Restore it when eligible again.

Public market history is available for any GE item, even without a Flip
connection, a paid plan or remaining free suggestions. Fetch it
[directly from the Wiki](adr/0022-public-chatbox-price-history.md)
when Flip can show the graph, without a first-use prompt. Off and Auto
while yielding make no history requests.

One RuneLite setting selects Off, Auto or Override. Start in Auto on first
install and remember the player's choice. Auto yields to another
price graph. A disabled graph leaves the Chatbox available. Override gives
Flip priority only while the graph belongs on screen.

Support Flipping Utilities explicitly. In Auto, yield when it is running
with Offer page charts enabled. In Override, cover its chart and intercept
mouse presses inside Flip's graph without changing the other plugin's
settings. Other graph plugins get best-effort support. If a detected
conflict prevents safe input handling, yield and explain why.

Hovering shows the time and both prices in GP per item. Clicking the plot
must never change an offer, including through a graph underneath it.

Start at 1d. Remember the last selected range across items and RuneLite
restarts.

| Range | Trailing window | Average interval |
| --- | --- | --- |
| 1d | 24 hours | 5 minutes |
| 1wk | 7 days | 1 hour |
| 1mo | 30 days | 6 hours |
| 1yr | 365 days | 1 day |

Load each range once per offer view. Keep the snapshot and its time axis
fixed through Price and Quantity Prompts and switches back to that range.
There is no automatic or manual refresh. Discard snapshots when the item
changes or the player leaves the offer. Ignore late replies from a previous
view, even for the same item.

Keep the range controls available when a request fails or a range has no
trades. Show “History unavailable” for a failure and “No trades” when
both series are empty. Reopening the offer starts a fresh request.

Plot historical averages only, with no live quote markers. Insta-buy uses
the Wiki high average and insta-sell uses the low average. Keep the full
time window and break each line independently where its average is missing.
Show a dash for that value on hover.

Scale both lines together using all visible prices, including isolated
spikes. Pad each end by 10% of the spread, round outward to readable GP
ticks and never go below zero. For a flat series allow at least 1 GP on
each side where possible. Prices from 100 to 200 GP give a 90–210 GP axis.
