package com.flipcopilot;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.FlipStats;
import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.LiveShortlist;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.fill.GeOfferConfirmer;
import com.flipcopilot.fill.GeOfferTypeClicker;
import com.flipcopilot.fill.GeSearchSuggestion;
import com.flipcopilot.fill.OfferFiller;
import com.flipcopilot.fill.OfferFocuser;
import com.flipcopilot.highlight.GeOverviewHighlighter;
import com.flipcopilot.highlight.SellOfferHighlighter;
import com.flipcopilot.highlight.ShiftedOfferOverlay;
import com.flipcopilot.offers.OfferTracker;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.flipcopilot.ui.StatsLedger;
import com.flipcopilot.ui.StatsView;
import com.flipcopilot.ui.StatsWindow;
import com.google.inject.Provides;
import java.awt.event.KeyEvent;
import java.io.IOException;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.swing.SwingUtilities;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.InventoryID;
import net.runelite.api.ItemContainer;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GameTick;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.api.events.ItemContainerChanged;
import net.runelite.api.events.VarClientIntChanged;
import net.runelite.api.widgets.Widget;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.config.Keybind;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;
import net.runelite.client.game.ItemManager;
import net.runelite.client.input.KeyListener;
import net.runelite.client.input.KeyManager;
import net.runelite.client.plugins.Plugin;
import net.runelite.client.plugins.PluginDescriptor;
import net.runelite.client.ui.ClientToolbar;
import net.runelite.client.ui.NavigationButton;
import net.runelite.client.ui.overlay.OverlayManager;
import net.runelite.client.util.ImageUtil;
import net.runelite.client.util.LinkBrowser;

@Slf4j
@PluginDescriptor(
	name = "Flip Copilot",
	description = "Live sidebar and break-even highlighting for the osrs-trader flip strategy",
	tags = {"grand exchange", "flipping", "trading"}
)
public class FlipCopilotPlugin extends Plugin
{
	// Polls /api/live-shortlist. The server's own scheduler only refreshes
	// its cache every 5 minutes (flip/tradelog/web.py's
	// LIVE_SHORTLIST_INTERVAL_SECONDS), so this just needs to be fast enough
	// to feel live without hammering the local server.
	private static final int SHORTLIST_POLL_SECONDS = 12;

	// Redraws the Stats card so its rolling ranges (1hr and up) keep moving
	// as time passes. Purely local -- it re-slices the ledger already in
	// memory and never touches the network, so the interval only has to be
	// short enough that a stale figure is never worth noticing.
	private static final int STATS_REDRAW_SECONDS = 30;

	private static final String WIKI_ITEM_URL_PREFIX = "https://prices.runescape.wiki/osrs/item/";

	// GE "Set up offer" screen -- same ids OfferFiller/SellOfferHighlighter
	// already use (live-verified there) for reading the open item and
	// buy/sell type.
	private static final int GE_GROUP = 465;
	private static final int GE_OFFER_CONTAINER_CHILD = 26;
	private static final int GE_OFFER_TYPE_CHILD = 20;
	private static final String BUY_OFFER_LABEL = "Buy offer";
	private static final String SELL_OFFER_LABEL = "Sell offer";
	private static final int VARP_CURRENT_GE_ITEM = 1151;
	private static final int NO_ITEM = -1;

	// The "Coins" item id, stable across the game's whole item namespace.
	// ItemContainer.count(int) sums every stack of this id in the inventory,
	// which is what the server's remaining-gold math wants -- see
	// FlipApiClient.pushGold and POST /api/gold (flip/tradelog/web.py).
	private static final int COINS_ITEM_ID = 995;

	// GE "Offer status" screen -- opens when the player clicks an
	// already-placed offer's GE slot (InterfaceID.GeOffers.DETAILS), as
	// opposed to GE_OFFER_CONTAINER_CHILD above (the pre-placement "Set up
	// offer" screen, InterfaceID.GeOffers.SETUP). The two are mutually
	// exclusive and share the same GE_GROUP.
	private static final int GE_OFFER_DETAILS_CHILD = 15;
	// Which of the 8 GE slots (0-7) the Offer status screen is currently
	// showing (VarbitID.GE_SELECTEDSLOT) -- read instead of
	// VARP_CURRENT_GE_ITEM, which tracks the item-search box and is never
	// updated by this screen, so the item id always matches the slot's own
	// GrandExchangeOffer instead of a stale search.
	private static final int VARBIT_GE_SELECTED_SLOT = 4439;

	// Chatbox dialog-state varc -- same as OfferFiller/SellOfferHighlighter.
	// Any nonzero value other than the numeric-entry prompt (7, e.g. the GE
	// item-search text prompt) means the player is typing free text into
	// some other in-game box right now, so single-letter hotkeys (like the
	// default "O" for openWikiHotkey) must not fire -- see keyPressed.
	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	private static final int VARC_CHATBOX_STATE_NUMERIC_PROMPT = 7;
	// The Item Search screen (the one that opens when starting a new buy
	// offer) -- same varc index as the numeric prompt above, different
	// value. Drives when GeSearchSuggestion should (re)paint its row; see
	// onVarClientIntChanged below.
	private static final int VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT = 14;

	@Inject
	private Client client;

	@Inject
	private ClientToolbar clientToolbar;

	@Inject
	private FlipApiClient apiClient;

	@Inject
	private TaxConfigCache taxConfigCache;

	@Inject
	private SellOfferHighlighter sellOfferHighlighter;

	@Inject
	private GeOverviewHighlighter geOverviewHighlighter;

	@Inject
	private ShiftedOfferOverlay shiftedOfferOverlay;

	@Inject
	private OverlayManager overlayManager;

	@Inject
	private OfferFiller offerFiller;

	@Inject
	private OfferFocuser offerFocuser;

	@Inject
	private GeSearchSuggestion geSearchSuggestion;

	@Inject
	private GeOfferTypeClicker geOfferTypeClicker;

	@Inject
	private GeOfferConfirmer geOfferConfirmer;

	@Inject
	private OfferTracker offerTracker;

	@Inject
	private EventBus eventBus;

	@Inject
	private ScheduledExecutorService executor;

	@Inject
	private KeyManager keyManager;

	@Inject
	private FlipCopilotConfig config;

	// Only used to write the Stats card's picked range back, so it survives a
	// client restart -- everything else here reads config through `config`.
	@Inject
	private ConfigManager configManager;

	// Only the Sidebar uses this, to draw each candidate's item sprite --
	// OfferTracker injects its own copy for name resolution.
	@Inject
	private ItemManager itemManager;

	private FlipCopilotPanel panel;
	private NavigationButton navButton;
	private ScheduledFuture<?> shortlistPollTask;
	private ScheduledFuture<?> statsRedrawTask;

	// The Stats card's data, all owned here so the panel stays a renderer.
	// The ledger is swapped whole on each fetch (built off-thread, in the
	// OkHttp callback) and only ever read to slice a range, so a reader can
	// never see a half-built one. statsWindow is written on the EDT (the
	// picker) and read wherever a redraw starts; sessionStartMs is written
	// on the client thread at login. volatile on all three for the same
	// reason as currentItems below: several threads, one writer each.
	private volatile StatsLedger statsLedger = StatsLedger.empty();
	private volatile StatsWindow statsWindow = StatsWindow.SESSION;
	private volatile long sessionStartMs;

	// Previous GameState, so a world hop (LOGGED_IN -> HOPPING -> LOADING ->
	// LOGGED_IN) does not read as a new login and reset the session range
	// under the operator mid-flip. Client thread only.
	private GameState lastGameState;

	// Session-only skip pointer into the latest cached shortlist. WRITES
	// happen ONLY on the Swing EDT (every write below is inside a Runnable
	// passed to SwingUtilities.invokeLater), same discipline as
	// LastBuyPriceCache's client-thread-only rule, so button clicks, hotkey
	// presses, and poll results never race each other. `volatile` because
	// onGameTick (below) also READS currentItems/candidateIndex, but from
	// the client thread -- matching a shortlisted item against whatever
	// offer screen is open can't itself hop to the EDT and back without
	// the whole GameTick handler turning into a multi-tick state machine,
	// so this makes the EDT's writes visible to that one other reader
	// instead. currentRunId has no cross-thread reader, so it stays plain.
	private volatile List<ShortlistItem> currentItems = Collections.emptyList();
	private Long currentRunId;
	private volatile int candidateIndex;
	// Same EDT-write discipline as currentItems above -- lets renderCurrentCandidate
	// tell "no candidates because every slot is busy" from "no candidates, shortlist
	// came back empty" without a client-thread reader, so plain volatile is enough.
	private volatile int currentRemainingSlots = Integer.MAX_VALUE;

	// Written only from the client thread (GameTick always fires there), but
	// read from the EDT too: renderCurrentCandidate() (below) checks it on
	// every shortlist poll so a poll landing while a "Set up offer" screen
	// is open doesn't clobber the "Viewing" display back to the
	// recommendations view -- a sell offer typed by hand routinely stays
	// open longer than SHORTLIST_POLL_SECONDS, which is what made this
	// visible. volatile makes the client thread's writes visible to that
	// EDT reader. Distinct from candidateIndex/currentItems: opening an
	// offer screen must never move the skip pointer, it only changes what
	// the sidebar displays and which item's numbers the fill hotkey/prompt
	// suggestion label use.
	private volatile int viewingItemId = NO_ITEM;

	// On-demand quote for viewingItemId, fetched via FlipApiClient.fetchQuote
	// when the open offer screen's item ISN'T one of the current shortlist
	// candidates (e.g. birdhouse loot the operator is offloading) -- lets the
	// sidebar show a suggested price/quantity for it anyway, see
	// FlipCopilotPanel.showViewingQuote. Reset to null (both fields) every
	// time viewingItemId changes (onGameTick), so a stale quote from a
	// previously viewed item can never linger into a new one. Written only on
	// the EDT (the fetch callback hops there before touching either field,
	// same discipline as currentItems/candidateIndex), read from the client
	// thread by onGameTick to label the price/quantity prompt -- volatile
	// makes those EDT writes visible there, mirroring viewingItemId's own
	// comment but in the opposite write/read direction.
	private volatile ItemQuote viewingItemQuote;
	private volatile boolean viewingItemQuoteFailed;

	// Item ids with a standing (state == BUYING, i.e. posted but not yet
	// fully filled) buy offer in any of the 8 GE slots right now -- a
	// shortlist candidate matching one of these gets skipped by
	// ensureCandidateEligible() below, since a second buy suggestion for an
	// item the operator is already mid-buying on is not useful. Recomputed
	// every GameTick (collectStandingBuyItemIds(), client thread, cheap: 8
	// slots) and only ever written when it actually changed, mirroring
	// viewingItemId's cross-thread discipline -- written on the client
	// thread, read from the EDT (ensureCandidateEligible, called from
	// renderCurrentCandidate), volatile makes those writes visible there.
	private volatile Set<Integer> standingBuyItemIds = Collections.emptySet();

	// The last coin count actually POSTed to /api/gold, so onItemContainerChanged
	// (client thread) can skip a push when the inventory event fired for some
	// other reason (an unrelated item moved) and the coin count didn't
	// actually change. -1 (impossible for a real count) until the first push.
	// Client-thread-only: every read/write happens inside
	// onItemContainerChanged, which RuneLite always fires there.
	private int lastReportedGold = -1;

	private final KeyListener hotkeyListener = new KeyListener()
	{
		@Override
		public void keyTyped(KeyEvent e)
		{
		}

		@Override
		public void keyPressed(KeyEvent e)
		{
			if (config.selectPreviousSearchHotkey().matches(e))
			{
				// Deliberately checked BEFORE the isNonNumericPromptOpen()
				// guard below, not after: this hotkey exists specifically
				// FOR the Item Search screen, one of the "other in-game
				// text box" states that guard exists to protect against.
				// The default (Tab) can't collide with typed item-name
				// characters the way a letter or spacebar would, and
				// geSearchSuggestion.selectPrevious() no-ops on its own
				// unless that screen is actually open with a row to
				// select -- so checking it unconditionally, on every
				// keypress, is still safe.
				geSearchSuggestion.selectPrevious();
			}
			if (isNonNumericPromptOpen())
			{
				// Some other in-game text box (e.g. the Item Search
				// screen) currently has keyboard focus -- none of our
				// remaining hotkeys should fire while the player is just
				// typing a name into it. The numeric price/quantity
				// prompt is deliberately excluded from this guard:
				// fillHotkey is specifically meant to fire while that one
				// is open.
				return;
			}
			if (config.skipHotkey().matches(e))
			{
				skip();
			}
			else if (config.fillHotkey().matches(e))
			{
				// Exactly one of the two is ever open at a time (they're
				// mutually exclusive prompts), and both fillPrice()/
				// fillQuantity() already no-op via OfferFiller's own
				// isPricePromptOpen()/isQuantityPromptOpen() checks when
				// their prompt isn't the one showing -- so firing both here
				// is safe and needs no extra "which one is open" branch.
				fillPrice();
				fillQuantity();
			}
			else if (config.confirmOfferHotkey().matches(e))
			{
				// GeOfferConfirmer no-ops on its own unless the "Set up
				// offer" screen is open with no price/quantity prompt
				// showing -- see its class doc comment -- so this hotkey is
				// never effective while either prompt is open, matching the
				// default binding of Enter without colliding with it.
				geOfferConfirmer.confirm();
			}
			else if (config.focusPriceHotkey().matches(e))
			{
				offerFocuser.focusPrice();
			}
			else if (config.focusQuantityHotkey().matches(e))
			{
				offerFocuser.focusQuantity();
			}
			else if (config.buyHotkey().matches(e))
			{
				geOfferTypeClicker.clickBuy();
			}
			else if (config.sellHotkey().matches(e))
			{
				geOfferTypeClicker.clickSell();
			}
			else if (config.openWikiHotkey().matches(e))
			{
				openWiki();
			}
		}

		@Override
		public void keyReleased(KeyEvent e)
		{
		}
	};

	/**
	 * True while some in-game text/numeric entry box other than the
	 * Price Prompt / Quantity Prompt has keyboard focus (the Item Search
	 * screen being the one that actually prompted this check -- typing "o" while
	 * searching an item name was popping the wiki-link hotkey). KeyManager
	 * delivers keyPressed on the AWT event thread, not the client thread
	 * this codebase otherwise always hops to before touching Client -- but
	 * this decision has to be made synchronously to decide whether to
	 * handle the keystroke at all, and a single varc int read is the kind
	 * of cheap, non-compound read plugins across the ecosystem do make
	 * directly from listener callbacks like this one.
	 */
	private boolean isNonNumericPromptOpen()
	{
		int chatboxState = client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX);
		return chatboxState != 0 && chatboxState != VARC_CHATBOX_STATE_NUMERIC_PROMPT;
	}

	@Provides
	FlipCopilotConfig provideConfig(ConfigManager configManager)
	{
		return configManager.getConfig(FlipCopilotConfig.class);
	}

	@Override
	protected void startUp()
	{
		sessionStartMs = System.currentTimeMillis();
		// RuneLite stores an enum by name and falls back to the interface's
		// default when the stored name no longer resolves, so a range dropped
		// in a later build cannot break startup. The null check is only for
		// the case where that fallback itself is bypassed.
		StatsWindow saved = config.statsWindow();
		statsWindow = saved != null ? saved : StatsWindow.SESSION;
		panel = new FlipCopilotPanel(this::skip, this::selectStatsWindow, itemManager, taxConfigCache);
		panel.setHotkeys(hotkeyLabel(config.skipHotkey()), hotkeyLabel(config.fillHotkey()));
		panel.setStatsRange(statsWindow);

		navButton = NavigationButton.builder()
			.tooltip("Flip Copilot")
			.icon(ImageUtil.loadImageResource(getClass(), "icon.png"))
			.priority(5)
			.panel(panel)
			.build();

		clientToolbar.addNavigation(navButton);
		sellOfferHighlighter.register(eventBus);
		geOverviewHighlighter.register(eventBus);
		overlayManager.add(shiftedOfferOverlay);
		// Set before register(), which can replay a crashed session's WAL and
		// push it straight away.
		offerTracker.setOnOffersPushed(this::fetchFlipStats);
		offerTracker.register(eventBus);
		keyManager.registerKeyListener(hotkeyListener);

		fetchTaxConfig();
		fetchFlipStats();
		shortlistPollTask = executor.scheduleWithFixedDelay(
			this::fetchLiveShortlist, 0, SHORTLIST_POLL_SECONDS, TimeUnit.SECONDS);
		statsRedrawTask = executor.scheduleWithFixedDelay(
			this::renderStats, STATS_REDRAW_SECONDS, STATS_REDRAW_SECONDS, TimeUnit.SECONDS);
	}

	/**
	 * Refetches the whole flip log. Called at startup and then only when the
	 * server has just accepted a batch of finished offers (see
	 * {@link com.flipcopilot.offers.OfferTracker#setOnOffersPushed}) -- that
	 * is the only moment the answer can have changed, so there is no poll.
	 */
	private void fetchFlipStats()
	{
		apiClient.fetchFlips(new FlipApiClient.FlipStatsCallback()
		{
			@Override
			public void onSuccess(FlipStats flipStats)
			{
				statsLedger = StatsLedger.of(flipStats);
				renderStats();
			}

			@Override
			public void onFailure(IOException e)
			{
				// The last good ledger is kept and stays on screen; only the
				// card's note degrades, same rule as the offline notice.
				SwingUtilities.invokeLater(() -> {
					if (panel != null)
					{
						panel.showStatsUnavailable("The plugin cannot read your flip log. Check that `flip web` runs.");
					}
				});
			}
		});
	}

	/**
	 * Picker callback. Slicing is local, so a range change costs no request.
	 * The pick is written back to the config so the card comes up on the same
	 * range next session -- an operator who watches one range wants it, not a
	 * default, every time they log in.
	 */
	private void selectStatsWindow(StatsWindow window)
	{
		statsWindow = window;
		configManager.setConfiguration(FlipCopilotConfig.GROUP, "statsWindow", window);
		renderStats();
	}

	/**
	 * Re-slices the ledger for the current range and draws it. Safe to call
	 * from any thread -- it hops to the EDT itself, because its three callers
	 * (an OkHttp callback, the redraw timer, and the picker) each arrive on a
	 * different one.
	 */
	private void renderStats()
	{
		StatsWindow window = statsWindow;
		long startMs = window.startMs(System.currentTimeMillis(), sessionStartMs);
		StatsView view = statsLedger.slice(startMs);
		SwingUtilities.invokeLater(() -> {
			if (panel != null)
			{
				panel.showStats(window, view);
			}
		});
	}

	/**
	 * Starts the "Session" range at each login. A world hop passes through
	 * LOGGED_IN too, so only a transition out of the login screen counts --
	 * hopping worlds mid-session must not zero the operator's numbers.
	 */
	@Subscribe
	public void onGameStateChanged(GameStateChanged event)
	{
		GameState previous = lastGameState;
		GameState current = event.getGameState();
		lastGameState = current;
		if (current == GameState.LOGGED_IN
			&& (previous == GameState.LOGIN_SCREEN || previous == GameState.LOGGING_IN))
		{
			sessionStartMs = System.currentTimeMillis();
			renderStats();
		}
	}

	private void fetchTaxConfig()
	{
		apiClient.fetchTaxConfig(new FlipApiClient.TaxConfigCallback()
		{
			@Override
			public void onSuccess(TaxConfig taxConfig)
			{
				taxConfigCache.set(taxConfig);
			}

			@Override
			public void onFailure(IOException e)
			{
				// No panel feedback here -- the live-shortlist poller (also
				// started at startup) reports "server unreachable" on its
				// own cadence, so a second copy of that message would just
				// be redundant.
			}
		});
	}

	private void fetchLiveShortlist()
	{
		apiClient.fetchLiveShortlist(new FlipApiClient.LiveShortlistCallback()
		{
			@Override
			public void onSuccess(LiveShortlist liveShortlist)
			{
				Long runId = liveShortlist.getRunId();
				Double generatedAt = liveShortlist.getGeneratedAt();
				List<ShortlistItem> items = liveShortlist.getItems();
				SwingUtilities.invokeLater(() -> {
					// The operator may be reading the candidate currently on
					// screen (or about to act on it) when a poll lands -- a
					// refresh must never yank the display to a different item
					// on its own. If that item is still somewhere in the
					// fresh list (even under a new run_id, just re-ranked),
					// follow it to its new position instead of resetting.
					// Only fall back to #1 when there's no previous candidate
					// to preserve (first poll) or it has genuinely dropped
					// out of the shortlist.
					Integer previousItemId = currentItems.isEmpty() ? null : currentItems.get(candidateIndex).getItemId();
					currentRunId = runId;
					currentItems = items;
					currentRemainingSlots = liveShortlist.getRemainingSlots();
					Integer preservedIndex = previousItemId != null ? indexOfItemId(items, previousItemId) : null;
					candidateIndex = preservedIndex != null ? preservedIndex : 0;
					panel.setShortlistAge(generatedAt);
					renderCurrentCandidate();
				});
			}

			@Override
			public void onFailure(IOException e)
			{
				SwingUtilities.invokeLater(() -> panel.showShortlistUnreachable());
			}
		});
	}

	private void skip()
	{
		SwingUtilities.invokeLater(this::advanceCandidate);
	}

	// EDT-only, like every other read/write of currentItems/candidateIndex
	// (see the field comment above) -- callers hop over via
	// SwingUtilities.invokeLater before calling this.
	private void advanceCandidate()
	{
		if (!currentItems.isEmpty())
		{
			candidateIndex = (candidateIndex + 1) % currentItems.size();
			renderCurrentCandidate();
			showSuggestedSearchItem();
		}
	}

	/**
	 * Repaints the Item Search screen's search-suggestion row with the
	 * current candidate -- a no-op (via GeSearchSuggestion's own check) if
	 * that screen isn't open right now. Reads currentItems/candidateIndex
	 * directly rather than hopping to the EDT: safe from either thread, see
	 * the field comment on currentItems above.
	 */
	private void showSuggestedSearchItem()
	{
		if (!currentItems.isEmpty())
		{
			geSearchSuggestion.show(currentItems.get(candidateIndex));
		}
	}

	/**
	 * Fires the moment the Item Search screen opens (among other varc-5
	 * transitions) -- (re)paints its search-suggestion row with the current
	 * candidate so it shows our recommendation instead of whatever the
	 * player last actually searched for. Fires on the client thread, same
	 * as onGameTick, so reading currentItems/candidateIndex directly here
	 * is safe for the same reason.
	 */
	@Subscribe
	public void onVarClientIntChanged(VarClientIntChanged event)
	{
		if (event.getIndex() != VARC_CHATBOX_STATE_INDEX
			|| client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) != VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT)
		{
			return;
		}
		showSuggestedSearchItem();
	}

	/**
	 * Tracks the GE "Set up offer" screen and the GE "Offer status" screen
	 * (an already-placed offer, opened by clicking an active GE slot) so the
	 * sidebar can show whichever item is actually open instead of the
	 * recommended candidate, and so the "Set up offer" screen's open
	 * price/quantity prompt gets a suggestion line for a shortlisted item
	 * (see OfferFiller's class doc comment for why that's a separate widget
	 * below the native title, not a title overwrite). Client-thread-only
	 * (GameTick always fires there), reading currentItems/candidateIndex
	 * directly rather than hopping to the EDT and back -- see the field
	 * comment on currentItems for why that's safe here.
	 *
	 * Deliberately does NOT touch candidateIndex: opening either screen
	 * is a look, not a skip, so the pointer the operator was working
	 * through stays put and resumes right where they left off once they
	 * close the screen (handled by the "neither screen open" branch below).
	 *
	 * Every tick starts by clearing any existing suggestion line
	 * (OfferFiller.clearSuggestion), then, only if the "Set up offer" screen
	 * is open for a shortlisted item, re-shows it via
	 * OfferFiller.labelPricePrompt/labelQuantityPrompt -- mirroring
	 * SellOfferHighlighter's own per-tick recolor, cheap and idempotent.
	 * Both label calls are no-ops unless their own prompt (price vs.
	 * quantity) is the one currently showing, so calling both
	 * unconditionally is safe. The "Offer status" screen has no
	 * price/quantity prompt of its own, so it skips this step entirely.
	 */
	@Subscribe
	public void onGameTick(GameTick event)
	{
		Set<Integer> newStandingBuyItemIds = collectStandingBuyItemIds();
		if (!newStandingBuyItemIds.equals(standingBuyItemIds))
		{
			standingBuyItemIds = newStandingBuyItemIds;
			// The item now (or no longer) standing might be the current
			// skip-pointer candidate -- let renderCurrentCandidate's
			// ensureCandidateEligible() re-check it. EDT hop: candidateIndex
			// is EDT-only-write, same as every other reader/writer of it.
			SwingUtilities.invokeLater(this::renderCurrentCandidate);
		}

		// Unconditional, not gated on either screen-open check below:
		// guarantees a stale suggestion from a previous prompt/candidate
		// never lingers into an unrelated chatbox use (bank, shop, an
		// unmatched item's own price prompt, ...). labelPricePrompt/
		// labelQuantityPrompt re-show it further down this same tick when
		// it's actually applicable.
		offerFiller.clearSuggestion();

		Widget offerContainer = client.getWidget(GE_GROUP, GE_OFFER_CONTAINER_CHILD);
		boolean setupScreenOpen = offerContainer != null && !offerContainer.isHidden();

		Widget detailsContainer = client.getWidget(GE_GROUP, GE_OFFER_DETAILS_CHILD);
		boolean detailsScreenOpen = detailsContainer != null && !detailsContainer.isHidden();

		if (!setupScreenOpen && !detailsScreenOpen)
		{
			if (viewingItemId != NO_ITEM)
			{
				viewingItemId = NO_ITEM;
				viewingItemQuote = null;
				viewingItemQuoteFailed = false;
				SwingUtilities.invokeLater(this::renderCurrentCandidate);
			}
			return;
		}

		if (detailsScreenOpen)
		{
			// Offer status screen for an already-placed offer -- show its
			// item's recommendation in the sidebar the same way as the "Set
			// up offer" screen below, minus the price/quantity prompt
			// labeling (no prompt is open here).
			int itemId = resolveDetailsScreenItemId();
			if (itemId != NO_ITEM)
			{
				trackViewingItem(itemId);
			}
			return;
		}

		Widget offerType = offerContainer.getChild(GE_OFFER_TYPE_CHILD);
		String typeText = offerType != null ? offerType.getText() : null;
		boolean isBuyOffer = BUY_OFFER_LABEL.equals(typeText);
		boolean isSellOffer = SELL_OFFER_LABEL.equals(typeText);
		if (!isBuyOffer && !isSellOffer)
		{
			// Screen is still opening/animating and the type label hasn't
			// resolved yet -- try again next tick rather than guess.
			return;
		}

		trackViewingItem(client.getVarpValue(VARP_CURRENT_GE_ITEM));

		ViewingPricing pricing = resolveViewingPricing();
		if (pricing != null)
		{
			String hotkeyLabel = hotkeyLabel(config.fillHotkey());
			offerFiller.labelPricePrompt(pricing.buy, pricing.sell, hotkeyLabel);
			offerFiller.labelQuantityPrompt(pricing.qty, hotkeyLabel);
		}
	}

	/**
	 * The item id for the GE "Offer status" screen currently open, resolved
	 * via the selected-slot varbit against that slot's own
	 * GrandExchangeOffer -- NOT VARP_CURRENT_GE_ITEM (the "Set up offer"
	 * screen path above uses that one), since the Offer status screen never
	 * updates it. Returns NO_ITEM if the slot or its offer can't be read.
	 *
	 * VARBIT_GE_SELECTED_SLOT is 1-indexed (slots 1-8), while
	 * getGrandExchangeOffers() is 0-indexed (live-verified: using the raw
	 * value as the array index consistently pointed one slot ahead of the
	 * screen actually open).
	 */
	private int resolveDetailsScreenItemId()
	{
		int slot = client.getVarbitValue(VARBIT_GE_SELECTED_SLOT) - 1;
		GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
		if (offers == null || slot < 0 || slot >= offers.length)
		{
			return NO_ITEM;
		}
		GrandExchangeOffer offer = offers[slot];
		return offer != null ? offer.getItemId() : NO_ITEM;
	}

	/**
	 * (Re)starts tracking itemId as the sidebar's "viewing" item if it isn't
	 * already -- shared by both the "Set up offer" and "Offer status" screen
	 * paths in onGameTick above. No-ops if itemId is already what's being
	 * tracked (screen re-opened for the same item, or GameTick just
	 * repeating).
	 */
	private void trackViewingItem(int itemId)
	{
		if (itemId == viewingItemId)
		{
			return;
		}
		viewingItemId = itemId;
		viewingItemQuote = null;
		viewingItemQuoteFailed = false;
		SwingUtilities.invokeLater(this::renderCurrentCandidate);
		if (findCandidateByItemId(itemId) == null)
		{
			// Not one of the current shortlist candidates -- fetch an
			// on-demand quote so the sidebar/prompt suggestion can still
			// show a price for it (see viewingItemQuote's field comment).
			fetchViewingItemQuote(itemId);
		}
	}

	/** All item ids with a state == BUYING offer in any GE slot right now. Client-thread-only (reads Client), called from onGameTick. */
	private Set<Integer> collectStandingBuyItemIds()
	{
		GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
		if (offers == null)
		{
			return Collections.emptySet();
		}
		Set<Integer> ids = new HashSet<>();
		for (GrandExchangeOffer offer : offers)
		{
			if (offer != null && offer.getState() == GrandExchangeOfferState.BUYING)
			{
				ids.add(offer.getItemId());
			}
		}
		return ids;
	}

	/**
	 * Moves candidateIndex forward (wrapping, bounded to one full pass) past
	 * any candidate whose item id is in standingBuyItemIds -- a standing buy
	 * offer means the operator is already mid-buying that item, so
	 * suggesting it again isn't useful. Called at the top of
	 * renderCurrentCandidate() so every display path (poll, skip, an offer
	 * screen closing, a standing offer appearing/disappearing) self-heals
	 * through the same check. If every candidate has a standing offer,
	 * candidateIndex is left where it is -- showing one is still better than
	 * showing nothing. EDT-only, like every other read/write of
	 * currentItems/candidateIndex.
	 */
	private void ensureCandidateEligible()
	{
		Set<Integer> standing = standingBuyItemIds;
		if (currentItems.isEmpty() || standing.isEmpty())
		{
			return;
		}
		int size = currentItems.size();
		for (int i = 0; i < size; i++)
		{
			int idx = (candidateIndex + i) % size;
			if (!standing.contains(currentItems.get(idx).getItemId()))
			{
				candidateIndex = idx;
				return;
			}
		}
	}

	/**
	 * Fetches an on-demand quote for `itemId` (a "Set up offer" screen open
	 * for an item that isn't a current shortlist candidate) and stores it in
	 * viewingItemQuote once it lands. Safe to call from the client thread
	 * (onGameTick does) -- FlipApiClient.fetchQuote is fire-and-forget over
	 * OkHttp's own dispatcher, same as fetchLiveShortlist.
	 */
	private void fetchViewingItemQuote(int itemId)
	{
		apiClient.fetchQuote(itemId, new FlipApiClient.ItemQuoteCallback()
		{
			@Override
			public void onSuccess(ItemQuote quote)
			{
				SwingUtilities.invokeLater(() -> {
					if (viewingItemId != itemId)
					{
						// The player already moved on to a different item
						// (or closed the screen) before this landed --
						// drop it rather than clobbering the current view.
						return;
					}
					viewingItemQuote = quote;
					renderCurrentCandidate();
				});
			}

			@Override
			public void onFailure(IOException e)
			{
				SwingUtilities.invokeLater(() -> {
					if (viewingItemId != itemId)
					{
						return;
					}
					viewingItemQuoteFailed = true;
					renderCurrentCandidate();
				});
			}
		});
	}

	/** buy/sell/qty for whatever's actually open in the offer screen right now, or null if neither a matched shortlist candidate nor a viewing quote has one. */
	private static final class ViewingPricing
	{
		final int buy;
		final int sell;
		final int qty;

		ViewingPricing(int buy, int sell, int qty)
		{
			this.buy = buy;
			this.sell = sell;
			this.qty = qty;
		}
	}

	/**
	 * Resolves the numbers to use for whatever's open in the offer screen: the
	 * matched shortlist candidate if viewingItemId is one, else the on-demand
	 * viewingItemQuote if it has a viable quote, else null. Called from both
	 * the client thread (onGameTick) and the EDT (fillPrice/fillQuantity) --
	 * safe from either, like findCandidateByItemId, since it only reads
	 * volatile fields.
	 */
	@Nullable
	private ViewingPricing resolveViewingPricing()
	{
		ShortlistItem matched = findCandidateByItemId(viewingItemId);
		if (matched != null)
		{
			return new ViewingPricing(matched.getBuy(), matched.getSell(), matched.getQty());
		}
		ItemQuote quote = viewingItemQuote;
		if (quote != null && quote.getItemId() == viewingItemId && quote.hasQuote())
		{
			return new ViewingPricing(quote.getBuy(), quote.getSell(), quote.getQty());
		}
		return null;
	}

	/** The configured keybind's display text (e.g. "E"), or null if it's unset -- drops the "(...)" suffix in the prompt suggestion label. */
	@Nullable
	private static String hotkeyLabel(Keybind keybind)
	{
		return Keybind.NOT_SET.equals(keybind) ? null : keybind.toString();
	}

	// Called from both the client thread (onGameTick above) and the EDT
	// (renderCurrentCandidate, fillPrice, fillQuantity below) -- safe from
	// either since it only reads the volatile currentItems field, no Client
	// access.
	@Nullable
	private ShortlistItem findCandidateByItemId(int itemId)
	{
		for (ShortlistItem item : currentItems)
		{
			if (item.getItemId() == itemId)
			{
				return item;
			}
		}
		return null;
	}

	// EDT-only helper for fetchLiveShortlist's candidate-preservation logic
	// above -- takes the freshly-fetched list as a parameter (rather than
	// reading currentItems) since it's called before currentItems is
	// reassigned to it.
	private static Integer indexOfItemId(List<ShortlistItem> items, int itemId)
	{
		for (int i = 0; i < items.size(); i++)
		{
			if (items.get(i).getItemId() == itemId)
			{
				return i;
			}
		}
		return null;
	}

	/**
	 * Reports the player's real inventory coin count to the server whenever it
	 * changes, so `/api/live-shortlist` sizes trades against actual spendable
	 * gold instead of the static `available_gold` config ceiling (see
	 * `POST /api/gold`'s doc comment in flip/tradelog/web.py, which names this
	 * method). Fires on every inventory change, not just coin pickups/spends
	 * -- {@code ItemContainer.count(int)} is cheap (one linear scan of a
	 * ~28-slot array) so re-checking on an unrelated item move is not worth
	 * guarding against, and `lastReportedGold` already skips the network call
	 * itself when the count didn't actually move.
	 */
	@Subscribe
	public void onItemContainerChanged(ItemContainerChanged event)
	{
		if (event.getContainerId() != InventoryID.INVENTORY.getId())
		{
			return;
		}
		ItemContainer inventory = event.getItemContainer();
		int gold = inventory.count(COINS_ITEM_ID);
		if (gold == lastReportedGold)
		{
			return;
		}
		lastReportedGold = gold;
		apiClient.pushGold(gold, new FlipApiClient.PushGoldCallback()
		{
			@Override
			public void onSuccess()
			{
			}

			@Override
			public void onFailure(IOException e)
			{
				// No panel feedback -- the live-shortlist poller already
				// reports "server unreachable" on its own cadence (same
				// reasoning as fetchTaxConfig's onFailure above), and the
				// next inventory change retries this push anyway.
			}
		});
	}

	/**
	 * Auto-advances the sidebar once the player confirms a real buy offer
	 * for the currently suggested candidate -- entering that offer is a
	 * clearer "I'm done with this one" signal than remembering to press
	 * Skip. Fires on every GE offer state change; only offers newly
	 * entering BUYING matter here (a no-op filters out the repeat events a
	 * single buy throws off as it partially fills, since BOUGHT/etc. never
	 * match), and it only acts if the bought item is still the one on
	 * screen -- if the player already skipped past it themselves before the
	 * offer filled, this doesn't skip a second time.
	 */
	@Subscribe
	public void onGrandExchangeOfferChanged(GrandExchangeOfferChanged event)
	{
		GrandExchangeOffer offer = event.getOffer();
		log.warn("GE offer changed: slot={} state={} itemId={}", event.getSlot(), offer.getState(), offer.getItemId());
		if (offer.getState() != GrandExchangeOfferState.BUYING)
		{
			return;
		}
		int boughtItemId = offer.getItemId();
		SwingUtilities.invokeLater(() -> {
			if (currentItems.isEmpty())
			{
				log.warn("GE offer changed: itemId={} entered BUYING but the sidebar has no cached candidates", boughtItemId);
				return;
			}
			int currentCandidateItemId = currentItems.get(candidateIndex).getItemId();
			if (currentCandidateItemId == boughtItemId)
			{
				log.warn("GE offer changed: itemId={} matches the current candidate -- auto-advancing", boughtItemId);
				advanceCandidate();
			}
			else
			{
				log.warn("GE offer changed: itemId={} entered BUYING but current candidate is itemId={} -- not advancing",
					boughtItemId, currentCandidateItemId);
			}
		});
	}

	// Fills only the numeric prompt the player already has open (see
	// OfferFiller's doc comment), using the open offer's own item -- not the
	// skip-pointer candidate, which can point at a different item than
	// what's actually on screen. Reads viewingItemId/currentItems, so like
	// skip() they're funneled through the EDT even though button clicks and
	// hotkey presses already arrive there.
	private void fillPrice()
	{
		SwingUtilities.invokeLater(() -> {
			ViewingPricing pricing = resolveViewingPricing();
			if (pricing != null)
			{
				offerFiller.fillPrice(pricing.buy, pricing.sell);
			}
		});
	}

	private void fillQuantity()
	{
		SwingUtilities.invokeLater(() -> {
			ViewingPricing pricing = resolveViewingPricing();
			if (pricing != null)
			{
				offerFiller.fillQuantity(pricing.qty);
			}
		});
	}

	// Opens the sidebar's currently displayed item's OSRS Wiki price page in
	// the system's default browser via LinkBrowser -- reads viewingItemId/
	// currentItems, so like fillPrice()/fillQuantity() this is funneled
	// through the EDT.
	private void openWiki()
	{
		SwingUtilities.invokeLater(() -> {
			// isShowing() is false whenever the Sidebar tab isn't the one
			// currently visible (another RuneLite panel is active, or the
			// whole sidebar is collapsed) -- the hotkey must not fire then,
			// since there's no on-screen item for it to act on.
			if (!panel.isShowing())
			{
				return;
			}
			int itemId = displayedItemId();
			if (itemId != NO_ITEM)
			{
				LinkBrowser.browse(WIKI_ITEM_URL_PREFIX + itemId);
			}
		});
	}

	/**
	 * The item id of whatever the sidebar is actually showing right now --
	 * mirrors renderCurrentCandidate()'s own precedence (an open "Set up
	 * offer" screen's item wins over the skip-pointer candidate, matched
	 * shortlist item or not) so hotkeys that act on "the displayed item"
	 * (openWiki) never disagree with what's on screen. EDT-only, like every
	 * other read of viewingItemId/currentItems/candidateIndex.
	 */
	private int displayedItemId()
	{
		if (viewingItemId != NO_ITEM)
		{
			return viewingItemId;
		}
		return currentItems.isEmpty() ? NO_ITEM : currentItems.get(candidateIndex).getItemId();
	}

	// The single render path for the sidebar's main label -- called after
	// every event that could change what it should show (shortlist poll,
	// skip, offer screen opened/closed). Checking viewingItemId first keeps
	// a shortlist poll landing mid-"Set up offer" from clobbering the
	// "Viewing" display back to the recommendations view (see the field
	// comment on viewingItemId above).
	private void renderCurrentCandidate()
	{
		ensureCandidateEligible();
		if (viewingItemId != NO_ITEM)
		{
			ShortlistItem matched = findCandidateByItemId(viewingItemId);
			if (matched != null)
			{
				panel.showViewingCandidate(matched);
			}
			else if (viewingItemQuote != null)
			{
				panel.showViewingQuote(viewingItemQuote);
			}
			else if (viewingItemQuoteFailed)
			{
				panel.showViewingQuoteUnavailable(viewingItemId);
			}
			else
			{
				panel.showViewingQuoteLoading(viewingItemId);
			}
			return;
		}
		if (currentItems.isEmpty())
		{
			if (currentRemainingSlots <= 0)
			{
				panel.showAllSlotsFilled();
			}
			else
			{
				panel.showNoCandidates();
			}
		}
		else
		{
			panel.showCandidate(currentItems.get(candidateIndex));
		}
	}

	@Override
	protected void shutDown()
	{
		if (shortlistPollTask != null)
		{
			shortlistPollTask.cancel(true);
			shortlistPollTask = null;
		}
		if (statsRedrawTask != null)
		{
			statsRedrawTask.cancel(true);
			statsRedrawTask = null;
		}
		offerTracker.setOnOffersPushed(null);
		keyManager.unregisterKeyListener(hotkeyListener);
		sellOfferHighlighter.unregister(eventBus);
		geOverviewHighlighter.unregister(eventBus);
		overlayManager.remove(shiftedOfferOverlay);
		offerTracker.unregister(eventBus);
		clientToolbar.removeNavigation(navButton);
		currentItems = Collections.emptyList();
		currentRunId = null;
		candidateIndex = 0;
		viewingItemId = NO_ITEM;
		viewingItemQuote = null;
		viewingItemQuoteFailed = false;
		standingBuyItemIds = Collections.emptySet();
		lastReportedGold = -1;
		statsLedger = StatsLedger.empty();
		lastGameState = null;
		panel = null;
	}
}
