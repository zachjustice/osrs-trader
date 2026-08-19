# CLAUDE.md (runelite-plugin/)

## What this is

Flip Copilot is a RuneLite plugin. RuneLite is a third-party OSRS game
client. The plugin shows the `flip` CLI's live shortlist inside the game
client. The plugin reads Grand Exchange offer data from the game. The
plugin fills the price box or the quantity box only when the user presses a
hotkey or clicks a button. The plugin never fills a box on its own.
`plans/runelite-plugin.md` is the spec for this plugin. Read it before you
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
Panel"). The Sidebar shows the current candidate and 3 buttons: Skip,
Fill price, Fill qty.

## Behavior terms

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
and gold at this price.

**Last buy price.** The last buy price is the most recent price the plugin
saw the user pay for one unit of an item. The plugin uses the last buy
price to compute the break-even price.

**Live shortlist.** The live shortlist is the shortlist the plugin polls
from the `flip web` server every 12 seconds. The live shortlist differs
from the CLI's own journaled shortlist from `flip run`.

**Offer Tracker.** The Offer Tracker watches every GE offer in every GE
slot. The Offer Tracker writes each finished offer to the Offer History
File. See the root `CLAUDE.md` for the Offer History File.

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
