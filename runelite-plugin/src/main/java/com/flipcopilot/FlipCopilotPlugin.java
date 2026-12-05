package com.flipcopilot;

import com.flipcopilot.api.CharacterAccess;
import com.flipcopilot.api.CharacterDetectionRequest;
import com.flipcopilot.api.CharacterDetection;
import com.flipcopilot.api.DecisionSubmission;
import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.ActiveOffer;
import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.RecommendationSet;
import com.flipcopilot.api.SellGuidance;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.BrowserLauncher;
import com.flipcopilot.auth.LinkedDeviceHints;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.ServerOrigin;
import com.flipcopilot.auth.SessionAuthorization;
import com.flipcopilot.auth.SessionView;
import com.flipcopilot.fill.ChatInput;
import com.flipcopilot.fill.GeOfferConfirmer;
import com.flipcopilot.fill.GeOfferTypeClicker;
import com.flipcopilot.fill.GeSearchSuggestion;
import com.flipcopilot.fill.OfferFiller;
import com.flipcopilot.fill.OfferFocuser;
import com.flipcopilot.fill.WidgetDumper;
import com.flipcopilot.highlight.BuyOfferHighlighter;
import com.flipcopilot.highlight.GeOverviewHighlighter;
import com.flipcopilot.highlight.LastBuyPriceCache;
import com.flipcopilot.highlight.QuoteCache;
import com.flipcopilot.highlight.SellOfferHighlighter;
import com.flipcopilot.highlight.ShiftedOfferOverlay;
import com.flipcopilot.offers.EvidenceDelivery;
import com.flipcopilot.offers.OfferTracker;
import com.flipcopilot.offers.SessionSlotReader;
import com.flipcopilot.ui.AccessGuide;
import com.flipcopilot.ui.ConnectionCard;
import com.flipcopilot.ui.FlipCopilotPanel;
import com.flipcopilot.ui.StatsLedger;
import com.flipcopilot.ui.StatsView;
import com.flipcopilot.ui.StatsWindow;
import com.flipcopilot.ui.TradeHorizonTier;
import com.google.inject.Provides;
import java.awt.event.KeyEvent;
import java.io.IOException;
import java.nio.file.Path;
import java.nio.file.Paths;
import java.time.Clock;
import java.util.Collections;
import java.util.EnumSet;
import java.util.HashSet;
import java.util.List;
import java.util.ArrayList;
import java.util.Objects;
import java.util.Set;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicLong;
import java.util.concurrent.Executors;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
import java.util.function.Supplier;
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
import net.runelite.api.Player;
import net.runelite.api.WorldType;
import net.runelite.api.VarPlayer;
import net.runelite.api.events.ClientTick;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GameTick;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.api.events.ItemContainerChanged;
import net.runelite.api.events.VarClientIntChanged;
import net.runelite.api.events.VarClientStrChanged;
import net.runelite.api.gameval.VarClientID;
import net.runelite.api.widgets.Widget;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.config.ConfigManager;
import net.runelite.client.config.Keybind;
import net.runelite.client.config.RuneScapeProfileType;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;
import net.runelite.client.events.ConfigChanged;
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
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;

@Slf4j
@PluginDescriptor(
	name = "Flip Copilot",
	description = "Live sidebar and break-even highlighting for the osrs-trader flip strategy",
	tags = {"grand exchange", "flipping", "trading"}
)
public class FlipCopilotPlugin extends Plugin
{
	// Polls POST /api/recommendations. Recommendations are also fetched on
	// every event that can change the advice -- the panel opening, a skip,
	// an offer placed/filled/cancelled, and login (see every
	// fetchRecommendations() call site below) -- so this interval only has
	// to be a catch-all: it makes sure a new shared Market Snapshot (every
	// MarketSnapshotIntervalSeconds in internal/tradelog/web/scheduler.go)
	// is noticed even while the operator does nothing at all.
	private static final int RECOMMENDATIONS_IDLE_POLL_SECONDS = 600;
	// Ticks a login waits for the local player's name before it reports the
	// Character without one.
	public static final int CHARACTER_NAME_WAIT_TICKS = 5;
	// Ticks a zero membership varp must hold before it counts as F2P: login and
	// hops expose a transient zero ahead of a member's paid value.
	private static final int MEMBERSHIP_ZERO_WAIT_TICKS = 5;

	// A recommendations response's numbers are marked stale once its
	// score_generated_at_ms is older than this. Matches
	// MarketSnapshotIntervalSeconds (internal/tradelog/web/scheduler.go) --
	// past this age, more than one Market Snapshot refresh has been missed,
	// so the prices on screen are guaranteed to be at least one whole
	// refresh old.
	static final int STALE_AFTER_SECONDS = 300;

	// Redraws the Stats card so its rolling ranges (1hr and up) keep moving
	// as time passes. Purely local -- it re-slices the ledger already in
	// memory and never touches the network, so the interval only has to be
	// short enough that a stale figure is never worth noticing.
	private static final int STATS_REDRAW_SECONDS = 30;

	// fetchTaxConfig()'s startup call can lose a race against the server
	// being reachable (or the Server address not being set yet), in which case
	// taxConfigCache stays null and
	// all three break-even highlighters (SellOfferHighlighter, BuyOfferHighlighter,
	// GeOverviewHighlighter) silently stop coloring anything for the rest of the session -- see
	// TaxConfigCache's own doc comment, which already promises this "periodic
	// refresh" retry. Short interval since, until the first fetch lands,
	// there is no highlighting at all.
	private static final int TAX_CONFIG_POLL_SECONDS = 60;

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
	static final int NO_ITEM = -1;
	private static final int GE_SLOT_COUNT = 8;

	// The "Coins" item id, stable across the game's whole item namespace.
	// ItemContainer.count(int) sums every stack of this id in the inventory,
	// which is what currentGoldCount below (and every POST
	// /api/recommendations request's `gold` field) reports.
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
	// True only in the dev client FlipCopilotPluginTest launches, which sets
	// this property; a released plugin never has it, so the F9 widget dump
	// below is unreachable for end users.
	private static final boolean DEV_BUILD = Boolean.getBoolean("flipcopilot.devBuild");

	private static final int VARC_CHATBOX_STATE_NUMERIC_PROMPT = 7;
	// The GE price prompt reports 30 since a client update (live-captured via
	// the F9 widget dump); the quantity prompt still reports 7.
	private static final int VARC_CHATBOX_STATE_PRICE_PROMPT = 30;
	// The Item Search screen (the one that opens when starting a new buy
	// offer) -- same varc index as the numeric prompt above, different
	// value. Drives when GeSearchSuggestion should (re)paint its row; see
	// onVarClientIntChanged below.
	private static final int VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT = 14;

	@Inject
	private Client client;

	@Inject
	private ClientThread clientThread;

	@Inject
	private WidgetDumper widgetDumper;

	@Inject
	private ClientToolbar clientToolbar;

	@Inject
	private FlipApiClient apiClient;

	@Inject
	private TaxConfigCache taxConfigCache;

	@Inject
	private LastBuyPriceCache lastBuyPriceCache;

	@Inject
	private SellOfferHighlighter sellOfferHighlighter;

	@Inject
	private BuyOfferHighlighter buyOfferHighlighter;

	@Inject
	private GeOverviewHighlighter geOverviewHighlighter;

	@Inject
	private ShiftedOfferOverlay shiftedOfferOverlay;

	// Injected here only so a trade-horizon change can empty it -- the
	// highlighters are its real users. @Singleton, so this is their instance.
	@Inject
	private QuoteCache quoteCache;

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

	// Only the Plugin session uses this directly; FlipApiClient injects its own copy.
	@Inject
	private OkHttpClient okHttpClient;

	// The one owner of the website Account credential and its Linked device
	// (auth/PluginSession). With a Server address set, the Sidebar's
	// Recommendations and the operator's Decisions go through it
	// (PersonalRecommendations).
	private PluginSession pluginSession;
	private ScheduledExecutorService sessionExecutor;
	// Delivers each partition's Offer evidence on its own thread, so fsyncs
	// and uploads never wait behind the session's or RuneLite's executors.
	private EvidenceDelivery evidenceDelivery;
	private ScheduledExecutorService evidenceExecutor;
	private PersonalRecommendations personal;
	// The Account's on-demand Quotes (Viewing item, pinned item, in-game
	// highlighters through QuoteCache); null until the session starts.
	private PersonalQuotes personalQuotes;
	// The Account's last buy prices and Flips over the Plugin session (the
	// highlighters through LastBuyPriceCache, the Stats card); null until the
	// session starts.
	private PersonalPortfolio personalPortfolio;
	// Reports the logged-in Character to the connected Account and names the
	// server's answer on the connection card; null until the session starts.
	private CharacterDetector characterDetector;
	// Opens the website pages the connection card offers, such as a
	// Character's confirmation page.
	private BrowserLauncher browserLauncher = BrowserLauncher.RUNELITE;
	private SessionSlotReader slotReader;
	// A validated login (or the plugin starting in the game) whose Character
	// is not reported yet, and the ticks it has waited for a name. Client
	// thread only.
	private boolean characterDetectionPending;
	private int characterDetectionTicks;
	private String lastDetectedMembership;
	private int membershipZeroTicks;
	@Nullable
	private volatile String settledMembership;
	// The pinned item whose Quote is being fetched because it dropped out of
	// the newest answer; NO_ITEM once it is back in one or the pin moved.
	private int personalPinQuoteItem = NO_ITEM;

	// What the Sidebar's recommendations currently belong to:
	// "origin|account|device" while an Account is bound, null when nothing is.
	// A different value drops the showing session (another Account's numbers
	// must never stay on screen). EDT-only.
	private String shownBinding;
	private boolean shownFirstSessionView;
	private boolean sessionWasConnected;
	private SessionView.Phase sessionPhase = SessionView.Phase.DISCONNECTED;
	// A login or a newly connected identity is unchecked until the client
	// thread has run recordIfInGame for the Character detection named; until
	// then no personal request goes out, since nothing yet says which
	// Character's Portfolio it would reach. Written on the client thread and
	// the EDT, read by every request path.
	private volatile boolean characterUnchecked = true;
	private final Object characterCheckLock = new Object();
	private long characterCheckGeneration;
	private long pendingCharacterRetry = -1;
	// Personal state was dropped, or a new identity connected, and nothing has
	// asked since: the next character check that passes asks again. EDT-only.
	private boolean personalResumeNeeded;
	// The Character the Sidebar's personal state was last asked for under the
	// bound identity; null when none was. EDT-only.
	private String shownCharacter;
	@Nullable
	private CharacterDetection shownDetection;
	private String shownDetectionBinding;
	/**
	 * The detected Character's access as the server last answered it, from
	 * detection or a later advice response, so a payment, grace expiry or
	 * website reassignment shows on the next request without reconnecting.
	 * Null while no Character is shown. Written on the EDT; read by
	 * {@link #personalQuote} from the client thread too.
	 */
	@Nullable
	private volatile CharacterAccess currentAccess;
	private final AtomicLong accessRevision = new AtomicLong();
	private long appliedAccessRevision;

	private FlipCopilotPanel panel;
	private NavigationButton navButton;
	private ScheduledFuture<?> recommendationsPollTask;
	private ScheduledFuture<?> statsRedrawTask;
	private ScheduledFuture<?> taxConfigPollTask;

	// The Stats card's range state, owned here so the panel stays a renderer
	// (its ledger is PersonalPortfolio's). statsWindow is written on the EDT
	// (the picker) and read wherever a redraw starts; sessionStartMs is
	// written on the client thread at login. volatile on both for the same
	// reason as currentItems below: several threads, one writer each.
	// Written on the client thread each ClientTick, read on the EDT by
	// keyPressed -- Widget reads assert the client thread, so keyPressed must
	// never touch the widget itself (an AssertionError there escapes
	// KeyManager and silences every later key listener, other plugins' too).
	private volatile boolean typingInChat;
	// Set when the Item Search box is cleared; the next game tick repaints the
	// search-suggestion row once more. See onVarClientStrChanged. Client-thread
	// only (its writer and its reader are both client-thread events), so
	// deliberately not volatile.
	private boolean repaintSearchSuggestionNextTick;
	private final Object taxConfigLock = new Object();
	private String taxConfigOrigin;
	private long taxConfigGeneration;
	private volatile StatsWindow statsWindow = StatsWindow.SESSION;

	// The round trip every request is priced under, in minutes. Written on
	// the EDT (the picker, startUp's restore of the saved pick, and the
	// Account's saved default) and read by fetchRecommendations, QuoteCache
	// and the two quote fetches; volatile for the same
	// one-writer-many-readers reason as statsWindow above.
	private volatile TradeHorizonTier tradeHorizonTier = TradeHorizonTier.M30;
	// Whether the operator has ever picked a tier in this installation's
	// Sidebar. Until then the picker follows each Account's saved default
	// (default_horizon_minutes), so the plugin's own fallback tier never
	// overrides it. One pick holds for every Account, like the saved pick
	// itself: RuneLite config belongs to the installation. EDT-only after
	// startUp.
	private boolean tierPicked;
	// The binding whose saved default the server has answered, listed or not;
	// and the binding whose ask is in flight. Cleared when the shown binding
	// changes, so a reconnect reads a default changed on the website. EDT-only.
	private String defaultSettledFor;
	private String defaultAskedFor;
	private volatile long sessionStartMs;

	// Previous GameState distinguishes a new login from a resumed game context
	// so the Stats session range survives a hop or connection loss. Client thread only.
	private GameState lastGameState;
	private boolean loginEstablished;

	// The most recent POST /api/recommendations response's raw items, used
	// ONLY to look up whatever item the "Set up offer"/"Offer status"
	// screen has open (findCandidateByItemId, viewingItemId's whole
	// mechanism) -- NOT the pin FlipCopilotPlugin shows as the main
	// candidate, which is session's job (see below). WRITES happen ONLY on
	// the Swing EDT (every write below is inside a Runnable passed to
	// SwingUtilities.invokeLater), same discipline as LastBuyPriceCache's
	// client-thread-only rule, so button clicks, hotkey presses, and poll
	// results never race each other. `volatile` because onGameTick (below)
	// also READS currentItems, but from the client thread -- matching a
	// shortlisted item against whatever offer screen is open can't itself
	// hop to the EDT and back without the whole GameTick handler turning
	// into a multi-tick state machine, so this makes the EDT's writes
	// visible to that one other reader instead.
	private volatile List<ShortlistItem> currentItems = Collections.emptyList();
	// Same EDT-write discipline as currentItems above -- lets renderCurrentCandidate
	// tell "no candidates because every slot is busy" from "no candidates, shortlist
	// came back empty" without a client-thread reader, so plain volatile is enough.
	private volatile int currentRemainingSlots = Integer.MAX_VALUE;

	// The plugin's own skip set and pinned candidate. EDT-only, like
	// currentItems above -- see RecommendationSession's own class doc
	// comment for the full threading rule.
	private final RecommendationSession session = new RecommendationSession();

	// score_generated_at_ms (as unix seconds) of the last POST
	// /api/recommendations response, so the stale badge's age can be
	// recomputed on a timer (see
	// renderStaleness) and not just when a fresh response lands. Null until
	// the first response. EDT-only write, same discipline as currentItems.
	private volatile Double lastGeneratedAt;

	// Written only from the client thread (GameTick always fires there), but
	// read from the EDT too: renderCurrentCandidate() (below) checks it on
	// every recommendations response so a response landing while a "Set up
	// offer" screen is open doesn't clobber the "Viewing" display back to
	// the recommendations view -- a sell offer typed by hand routinely stays
	// open longer than it takes for the next response to land, which is
	// what made this visible. volatile makes the client thread's writes
	// visible to that EDT reader. Distinct from session's pin/currentItems:
	// opening an offer screen must never move the pin, it only changes what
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
	// same discipline as currentItems/session's state), read from the client
	// thread by onGameTick to label the price/quantity prompt -- volatile
	// makes those EDT writes visible there, mirroring viewingItemId's own
	// comment but in the opposite write/read direction.
	private volatile ItemQuote viewingItemQuote;
	private volatile PersonalQuotes.Failure viewingItemQuoteFailure;

	// Item ids with a standing (state == BUYING, i.e. posted but not yet
	// fully filled) buy offer in any of the 8 GE slots right now -- sent as
	// the `holding` field of every POST /api/recommendations request
	// (fetchRecommendations), so the SERVER excludes them from the
	// portfolio: the server must not suggest them at all. Local mode only:
	// an authenticated poll sends the complete active Offer snapshot
	// instead. Recomputed by refreshClientGeState (client thread, cheap: 8
	// slots) on every GameTick and GE offer change, before the refresh those
	// changes request goes out, so it already reflects the transition that
	// asked for it. volatile so fetchRecommendations (EDT) can read it
	// safely, same cross-thread discipline as viewingItemId.
	private volatile Set<Integer> standingBuyItemIds = Collections.emptySet();

	// How many of the 8 GE slots the game client itself shows empty, sent as
	// the `slots` query parameter so the server's allocation and the "All
	// slots filled" state follow what the game shows, not the journal's
	// guess. null until the client's offers are initialized (not LOGGED_IN,
	// or an incomplete array): then no parameter is sent and the server
	// falls back to the journal.
	// Written on the client thread beside standingBuyItemIds, read on the
	// EDT by fetchRecommendations.
	private volatile Integer clientFreeSlots;
	// Published together: never mix the free count from one read with Offers from another.
	private volatile LiveOffers liveOffers;
	// Serializes publication, cache invalidation and request capture across client/UI threads.
	private final Object personalContextLock = new Object();
	// Advances whenever the active Offer snapshot, free Slots or accepted
	// shared history change, so Quotes and Recommendations asked earlier are
	// stale (see invalidatePersonalContext).
	private final AtomicLong personalContextRevision = new AtomicLong();
	// A client-thread transition invalidates replies before its EDT redraw runs.
	private final AtomicLong gameContextGeneration = new AtomicLong();
	private volatile boolean gameSessionValidated;
	private volatile boolean unsupportedMode;
	private volatile long observedAccountHash = -1;
	// Set by every change that should refresh personal advice; the next
	// GameTick sends one poll for all of them. An Offer transition and the
	// coin change it causes land in the same tick, so they are one request
	// against both, not two against the 60/minute allowance.
	private final AtomicBoolean adviceRefreshPending = new AtomicBoolean();

	/** One complete read of the GE: free Slots and active Offers. Fill progress is not part of it. */
	static final class LiveOffers
	{
		final int freeSlots;
		final List<ActiveOffer> active;
		final String membership;
		final boolean f2pWorld;

		LiveOffers(int freeSlots, List<ActiveOffer> active, String membership, boolean f2pWorld)
		{
			this.freeSlots = freeSlots;
			this.active = active;
			this.membership = membership;
			this.f2pWorld = f2pWorld;
		}

		@Override
		public boolean equals(Object other)
		{
			if (!(other instanceof LiveOffers))
			{
				return false;
			}
			LiveOffers o = (LiveOffers) other;
			return freeSlots == o.freeSlots && f2pWorld == o.f2pWorld
				&& membership.equals(o.membership) && active.equals(o.active);
		}

		@Override
		public int hashCode()
		{
			return Objects.hash(freeSlots, active, membership, f2pWorld);
		}
	}

	// The operator's live inventory coin count, read from the same place
	// onItemContainerChanged already reads it (see below), sent on EVERY
	// POST /api/recommendations request, never suppressed when unchanged.
	// 0 until the first inventory read lands.
	// Client-thread-only write (onItemContainerChanged), volatile so
	// fetchRecommendations (confined to the EDT -- see its own doc comment)
	// can read it safely.
	private volatile long currentGoldCount;
	// False until the inventory read lands after a login: an authenticated
	// poll never sends a guess for gold (see fetchPersonalRecommendations).
	private volatile boolean goldKnown;
	// Client-thread-only: whether the last GameTick had a context to ask
	// personal Quotes under (see currentLiveContext).
	private boolean liveContextKnown;
	private final KeyListener hotkeyListener = new KeyListener()
	{
		@Override
		public void keyTyped(KeyEvent e)
		{
		}

		@Override
		public void keyPressed(KeyEvent e)
		{
			if (DEV_BUILD && e.getKeyCode() == KeyEvent.VK_F9 && e.getModifiersEx() == 0)
			{
				// Dev-client diagnostic only (see DEV_BUILD). Before the
				// non-numeric-prompt guard: it exists to capture exactly
				// those screens. Read-only.
				widgetDumper.dump("F9");
				return;
			}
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
			if (isNonNumericPromptOpen() || isTypingInChat())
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
		return chatboxState != 0 && chatboxState != VARC_CHATBOX_STATE_NUMERIC_PROMPT
			&& chatboxState != VARC_CHATBOX_STATE_PRICE_PROMPT;
	}

	/**
	 * True while a public/clan/private chat line already holds typed text
	 * (sampled each ClientTick -- see typingInChat). Varc 5 is 0 for that, so
	 * isNonNumericPromptOpen() cannot see it. Only set when no prompt is open,
	 * so the Price/Quantity Prompts (which fillHotkey targets) are never
	 * affected. See ChatInput for why the first
	 * keystroke of a line still gets through.
	 */
	private boolean isTypingInChat()
	{
		return typingInChat;
	}

	@Subscribe
	public void onClientTick(ClientTick event)
	{
		typingInChat = client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == 0 && ChatInput.hasTypedText(client);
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
		// Same fallback rule as the stats range above: a tier dropped in a
		// later build resolves back to the interface default rather than
		// breaking startup.
		TradeHorizonTier savedTier = config.tradeHorizonTier();
		tradeHorizonTier = savedTier != null ? savedTier : TradeHorizonTier.M30;
		// The config default answers when nothing is stored, so only the raw
		// value tells a pick apart from the fallback.
		tierPicked = configManager.getConfiguration(FlipCopilotConfig.GROUP,
			FlipCopilotConfig.TRADE_HORIZON_TIER_KEY) != null;
		panel = new FlipCopilotPanel(this::skip, this::refresh, this::selectStatsWindow,
			this::selectTradeHorizonTier, this::onPanelOpened, itemManager, taxConfigCache, offerTracker::heldBuyPrice);
		panel.setHotkeys(hotkeyLabel(config.skipHotkey()), hotkeyLabel(config.fillHotkey()));
		panel.setStatsRange(statsWindow);
		panel.setTier(tradeHorizonTier);
		offerTracker.configureAuthenticated(authenticatedEvidenceRoot());
		startPluginSession();
		clientThread.invokeLater(this::readCurrentInventory);
		// Enabled mid-game: no login transition follows, so this is the login.
		clientThread.invokeLater(this::armCurrentGameSession);

		navButton = NavigationButton.builder()
			.tooltip("Flip Copilot")
			.icon(ImageUtil.loadImageResource(getClass(), "icon.png"))
			.priority(5)
			.panel(panel)
			.build();

		clientToolbar.addNavigation(navButton);
		sellOfferHighlighter.register(eventBus);
		buyOfferHighlighter.register(eventBus);
		geOverviewHighlighter.register(eventBus);
		overlayManager.add(shiftedOfferOverlay);
		offerTracker.register(eventBus);
		keyManager.registerKeyListener(hotkeyListener);

		fetchTaxConfig();
		taxConfigPollTask = executor.scheduleWithFixedDelay(this::fetchTaxConfig,
			TAX_CONFIG_POLL_SECONDS, TAX_CONFIG_POLL_SECONDS, TimeUnit.SECONDS);
		fetchFlipStats();
		// Covers the case where the plugin is (re)enabled while already
		// logged in -- no GameStateChanged transition into LOGGED_IN will
		// fire in that case, so onGameStateChanged's own login-triggered
		// fetch (see isNewLogin) never runs. Runs on the EDT, like every
		// other call to fetchRecommendations.
		SwingUtilities.invokeLater(this::fetchRecommendations);
		recommendationsPollTask = executor.scheduleWithFixedDelay(
			() -> SwingUtilities.invokeLater(this::fetchRecommendations),
			RECOMMENDATIONS_IDLE_POLL_SECONDS, RECOMMENDATIONS_IDLE_POLL_SECONDS, TimeUnit.SECONDS);
		statsRedrawTask = executor.scheduleWithFixedDelay(() -> {
			renderStats();
			SwingUtilities.invokeLater(this::renderStaleness);
		}, STATS_REDRAW_SECONDS, STATS_REDRAW_SECONDS, TimeUnit.SECONDS);
	}

	private void armCurrentGameSession()
	{
		if (client.getGameState() == GameState.LOGGED_IN)
		{
			lastGameState = GameState.LOGGED_IN;
			loginEstablished = true;
			characterDetectionPending = true;
			characterDetectionTicks = 0;
		}
	}

	/**
	 * Builds the Plugin session on its own background thread and applies the
	 * server-address setting. Browser, HTTP and hint-file work run on that
	 * thread; the card is redrawn on the EDT.
	 */
	private void startPluginSession()
	{
		sessionExecutor = Executors.newSingleThreadScheduledExecutor(task -> {
			Thread thread = new Thread(task, "flip-copilot-session");
			thread.setDaemon(true);
			return thread;
		});
		pluginSession = new PluginSession(okHttpClient, sessionExecutor, SwingUtilities::invokeLater,
			new LinkedDeviceHints(LinkedDeviceHints.configStorage(configManager, FlipCopilotConfig.GROUP)),
			savedConnectionsDirectory(), "RuneLite", view -> {
				if (panel != null)
				{
					onSessionView(view);
				}
			});
		shownBinding = null;
		shownFirstSessionView = false;
		sessionWasConnected = false;
		sessionPhase = SessionView.Phase.DISCONNECTED;
		startPersonalRecommendations();
		startPersonalQuotes();
		startEvidenceDelivery();
		startPersonalPortfolio();
		startCharacterDetector();
		installSessionActions();
		pluginSession.configure(config.serverOrigin());
	}

	/** Connects the connection card's buttons to the Plugin session and the Browser. */
	private void installSessionActions()
	{
		PluginSession session = pluginSession;
		panel.setRemedyAction(remedy -> openRemedy(session, remedy));
		panel.setSessionActions(new ConnectionCard.Actions()
		{
			@Override
			public void connect()
			{
				session.connect();
			}

			@Override
			public void cancel()
			{
				session.cancel();
			}

			@Override
			public void acceptDeviceChange()
			{
				session.acceptDeviceChange();
			}

			@Override
			public void keepDevice()
			{
				session.keepDevice();
			}

			@Override
			public void recheck()
			{
				session.recheck();
			}

			@Override
			public void logout()
			{
				session.logout();
			}

			@Override
			public void startOver()
			{
				session.startOver();
			}

			@Override
			public void openWebsite(String path)
			{
				openOnServer(session, path);
			}

			@Override
			public void openRemedy(AccessGuide.Remedy remedy)
			{
				FlipCopilotPlugin.this.openRemedy(session, remedy);
			}
		});
	}

	/** Where an Account holder assigns and switches Characters when detection named no page. */
	private static final String CHARACTERS_PATH = "/account";

	/**
	 * Opens the website for one of this window's access remedies. Billing
	 * opens through a context the server stores for this window's own
	 * Character, so the Browser arrives with that Character and never holds
	 * the bearer; the plugin itself handles no payment. A context answered
	 * after this window moved to another Character or session opens nothing.
	 * EDT-only.
	 */
	private void openRemedy(PluginSession session, AccessGuide.Remedy remedy)
	{
		if (remedy == AccessGuide.Remedy.MANAGE)
		{
			CharacterDetection detection = shownDetection;
			openOnServer(session, detection != null && detection.websitePath() != null
				&& CharacterDetection.INACTIVE.equals(detection.outcome()) ? detection.websitePath() : CHARACTERS_PATH);
			return;
		}
		SessionAuthorization auth = session.authorization();
		DetectedCharacter character = apiClient.detectedCharacter();
		if (auth == null || character == null)
		{
			return;
		}
		apiClient.openBillingContext(auth.credential(), character.characterId(), new FlipApiClient.BillingContextCallback()
		{
			@Override
			public void onSuccess(String websitePath)
			{
				SwingUtilities.invokeLater(() -> {
					if (session.isCurrent(auth) && character.equals(apiClient.detectedCharacter()))
					{
						openOnServer(session, websitePath);
					}
				});
			}

			@Override
			public void onFailure(IOException e)
			{
				if (isAuthFailure(e))
				{
					session.reportUnauthorized(auth);
				}
				log.warn("could not open billing: {}", e.getClass().getSimpleName());
			}
		});
	}

	/**
	 * Opens {@code path} on the origin this RuneLite is connected to. The server
	 * names only a path, and a path that resolves off that origin is not
	 * opened, so an answer can never send the operator to another site.
	 */
	private void openOnServer(PluginSession session, String path)
	{
		SessionAuthorization auth = session.authorization();
		HttpUrl url = auth == null ? null : auth.origin().url().resolve(path);
		if (url == null || !auth.origin().sameOrigin(url))
		{
			return;
		}
		try
		{
			browserLauncher.open(url.toString());
		}
		catch (RuntimeException e)
		{
			log.warn("could not open the website: {}", e.getClass().getSimpleName());
		}
	}

	/**
	 * Where each server origin's saved connection lives: a private directory in
	 * the plugin's folder under RuneLite's own directory, never in RuneLite
	 * configuration or profile sync.
	 */
	private static Path savedConnectionsDirectory()
	{
		return dataDirectory().resolve("connections");
	}

	/** Where authenticated Offer evidence is recorded, one partition per Account, Linked device and character. */
	private static Path authenticatedEvidenceRoot()
	{
		return dataDirectory().resolve("authenticated");
	}

	/** The plugin's folder under RuneLite's own directory; everything it keeps on disk lives below it. */
	private static Path dataDirectory()
	{
		return Paths.get(System.getProperty("user.home"), ".runelite", "flipcopilot");
	}

	/**
	 * Delivers each partition's Offer evidence under its own Linked device:
	 * after each five-minute batching wait plus jitter, when an identity connects, and on
	 * game login and logout, completion, cancellation, collection, replacement
	 * and discovered reconciliation history (through the Offer Tracker).
	 * Posting and continuing partial fills wait for the next scheduled upload
	 * or another delivery trigger. A genuine game login,
	 * or a Connect made while in the game, also reads the server's slots for
	 * reconciliation; the read and its retries run off the client thread and
	 * answer on it. Without a connected session nothing is read or sent.
	 */
	private void startEvidenceDelivery()
	{
		evidenceExecutor = Executors.newSingleThreadScheduledExecutor(task -> {
			Thread thread = new Thread(task, "flip-copilot-evidence");
			thread.setDaemon(true);
			return thread;
		});
		evidenceDelivery = new EvidenceDelivery(apiClient, pluginSession, authenticatedEvidenceRoot(),
			evidenceExecutor, Scheduler.of(evidenceExecutor), SwingUtilities::invokeLater, Clock.systemUTC(),
			EvidenceDelivery.Limits.SERVER, this::onEvidenceStatus);
		offerTracker.setEvidenceDelivery(evidenceDelivery);
		slotReader = new SessionSlotReader(apiClient, pluginSession, clientThread::invokeLater,
			Scheduler.of(evidenceExecutor));
		offerTracker.setSlotReader(slotReader);
		evidenceDelivery.start();
	}

	/** EDT-only. Shows the connected partition's unresolved count; a pass for another session changes nothing. */
	private void onEvidenceStatus(EvidenceDelivery.Status status)
	{
		PluginSession session = pluginSession;
		if (panel != null && session != null && status.authorization() != null
			&& session.isCurrent(status.authorization()))
		{
			panel.showUnresolvedEvidence(status.unresolved());
			if (status.acceptedChanges())
			{
				// The server's holdings and buy-limit estimate may have moved.
				invalidatePersonalContext();
				adviceRefreshPending.set(true);
				onPersonalQuoteChanged();
			}
		}
	}

	@Subscribe
	public void onConfigChanged(ConfigChanged event)
	{
		if (FlipCopilotConfig.GROUP.equals(event.getGroup())
			&& FlipCopilotConfig.SERVER_ORIGIN_KEY.equals(event.getKey()) && pluginSession != null)
		{
			offerTracker.configureAuthenticated(authenticatedEvidenceRoot());
			pluginSession.configure(event.getNewValue());
			fetchTaxConfig(event.getNewValue());
		}
	}

	/**
	 * Builds the authenticated Recommendations and Decisions path. Replies come
	 * back on the EDT, where the session state they apply to lives, and are
	 * already checked against the session, tier and generation by then.
	 */
	private void startPersonalRecommendations()
	{
		personal = new PersonalRecommendations(apiClient, pluginSession, SwingUtilities::invokeLater,
			Scheduler.of(sessionExecutor), new PersonalRecommendations.Context()
			{
				@Override
				public long generation()
				{
					return session.generation() + gameContextGeneration.get();
				}

				@Override
				public long liveRevision()
				{
					return personalContextRevision.get();
				}

				@Override
				public int horizonMinutes()
				{
					return tradeHorizonTier.minutes();
				}
			}, new PersonalRecommendations.Listener()
			{
				@Override
				public void onRecommendations(RecommendationSet set)
				{
					onRecommendations(set, accessRevision.incrementAndGet());
				}

				@Override
				public void onRecommendations(RecommendationSet set, long revision)
				{
					if (panel == null)
					{
						return;
					}
					if (revision <= appliedAccessRevision)
					{
						// A Quote can supersede access but cannot replace this shortlist.
						fetchRecommendations();
						return;
					}
					panel.clearPersonalUnreachable();
					panel.clearDecisionNotice();
					applyAccess(set.currentAccess(), revision);
					if (set.isExhausted())
					{
						applyExhaustion(set.sellGuidance(), set.allowance() == null ? null : set.allowance().windowEndMs());
						return;
					}
					session.restoreBuyAdvice();
					if (personalQuotes != null)
					{
						personalQuotes.reset();
					}
					applyShortlist(set.getItems(), set.getRecommendationId(), set.getRemainingSlots(),
						set.getScoreGeneratedAtMs() / 1000.0);
				}

				@Override
				public void onUnavailable()
				{
					if (panel != null)
					{
						panel.showPersonalUnreachable();
					}
				}

				@Override
				public void onInactive(CharacterDetection.Character character, long revision)
				{
					if (applyInactiveAccess(character, revision))
					{
						panel.clearPersonalUnreachable();
					}
				}

				@Override
				public void onDecisionRefused(DecisionSubmission decision, TransportException why)
				{
					log.warn("decision {} was refused: {} ({})", decision.decisionId(), why.kind(), why.code());
					if (panel != null)
					{
						panel.showDecisionNotice(why.kind() == TransportException.Kind.NOT_FOUND
							? "The server does not know this suggestion."
							: "The server refused this choice.");
					}
				}
			}, this::personalAllowed, accessRevision::incrementAndGet);
	}

	/**
	 * Builds the authenticated Quote path and routes {@link QuoteCache} through
	 * it. A reply redraws the Sidebar on the EDT.
	 */
	private void startPersonalQuotes()
	{
		personalQuotes = new PersonalQuotes(apiClient, pluginSession, SwingUtilities::invokeLater,
			Clock.systemUTC(), Scheduler.of(sessionExecutor), new PersonalQuotes.Listener()
			{
				@Override
				public void onChanged()
				{
					if (panel != null)
					{
						onPersonalQuoteChanged();
					}
				}

				@Override
				public void onUnavailable()
				{
					if (panel != null)
					{
						panel.showQuoteUnreachable();
					}
				}

				@Override
				public void onAccess(CharacterAccess access, long revision)
				{
					if (panel != null)
					{
						applyAccess(access, revision);
					}
				}

				@Override
				public void onAvailable()
				{
					if (panel != null)
					{
						panel.clearQuoteUnreachable();
					}
				}

				@Override
				public void onExhausted(@Nullable Long resetAtMs)
				{
					onExhausted(resetAtMs, appliedAccessRevision);
				}

				@Override
				public void onExhausted(@Nullable Long resetAtMs, long revision)
				{
					if (revision == appliedAccessRevision && panel != null && session.exhaustion() == null)
					{
						// The sell guidance comes with the next Recommendation.
						applyExhaustion(Collections.emptyList(), resetAtMs);
						fetchRecommendations();
					}
				}

				@Override
				public boolean onInactive(CharacterDetection.Character character, long revision)
				{
					return applyInactiveAccess(character, revision);
				}
			}, accessRevision::incrementAndGet);
		quoteCache.setPersonalSource(new QuoteCache.PersonalSource()
		{
			@Override
			@Nullable
			public ItemQuote quote(int itemId)
			{
				return personalQuote(itemId, tradeHorizonTier.minutes());
			}

			@Override
			public void clear()
			{
				PersonalQuotes quotes = personalQuotes;
				if (quotes != null)
				{
					quotes.reset();
				}
			}
		});
	}

	private void startCharacterDetector()
	{
		characterDetector = new CharacterDetector(apiClient, pluginSession, SwingUtilities::invokeLater,
			Scheduler.of(sessionExecutor), detection -> {
			shownDetection = detection;
			shownDetectionBinding = detection == null ? null : bindingOf(pluginSession.view());
				if (panel != null)
				{
					panel.showCharacter(detection);
					currentAccess = null;
					applyAccess(detection == null || detection.character() == null ? null
						: detection.character().currentAccess());
					renderCurrentCandidate();
				}
				if (detection != null && detection.character() != null)
				{
					SessionSlotReader reader = slotReader;
					if (reader != null)
					{
						reader.characterDetected();
					}
					// Recording, and with it personal traffic, starts from the
					// Character detection named; the check that passes asks again.
					long check;
					synchronized (characterCheckLock)
					{
						check = characterCheckGeneration;
					}
					personalResumeNeeded = true;
					clientThread.invokeLater(() -> recordIfInGame(check));
				}
			});
	}

	/**
	 * Builds the authenticated Portfolio path and routes {@link LastBuyPriceCache}
	 * and the Stats card through it.
	 */
	private void startPersonalPortfolio()
	{
		personalPortfolio = new PersonalPortfolio(apiClient, pluginSession, SwingUtilities::invokeLater,
			Clock.systemUTC(), Scheduler.of(sessionExecutor), new PersonalPortfolio.Listener()
			{
				@Override
				public void onLedger()
				{
					renderStats();
				}

				@Override
				public void onUnavailable()
				{
					if (panel != null)
					{
						panel.showPortfolioUnreachable();
					}
				}

				@Override
				public void onAvailable()
				{
					if (panel != null)
					{
						panel.clearPortfolioUnreachable();
					}
				}
			}, this::personalAllowed);
		lastBuyPriceCache.setPersonalSource(new LastBuyPriceCache.PersonalSource()
		{
			@Override
			@Nullable
			public Long get(int itemId)
			{
				PersonalPortfolio portfolio = personalPortfolio;
				return portfolio == null || !personalAllowed() ? null : portfolio.lastBuy(itemId);
			}

			@Override
			public void set(int itemId, long price)
			{
				PersonalPortfolio portfolio = personalPortfolio;
				if (portfolio != null && personalAllowed())
				{
					portfolio.setLastBuy(itemId, price);
				}
			}

			@Override
			public void clear()
			{
				PersonalPortfolio portfolio = personalPortfolio;
				if (portfolio != null)
				{
					portfolio.reset();
				}
			}
		});
	}

	/**
	 * The Account's Quote for {@code itemId} under what the game shows now
	 * (coins, free Slots, active Offers and accepted history), asking when none is fresh. Null until
	 * the first complete Grand Exchange and coin read after login, which are
	 * never guessed, and until a Quote is known. Safe from the client thread
	 * and the EDT: it captures the context under a short lock and never blocks
	 * on HTTP.
	 */
	@Nullable
	private ItemQuote personalQuote(int itemId, int horizonMinutes)
	{
		PersonalQuotes quotes = personalQuotes;
		LiveContext live = currentLiveContext();
		CharacterAccess access = currentAccess;
		if (quotes == null || live == null || (access != null && access.inactive()))
		{
			return null;
		}
		return quotes.get(itemId, horizonMinutes, live);
	}

	/**
	 * False until detection has named the Character in the game and recording
	 * has opened its partition for this connection and login: no personal
	 * request goes out for the Account, whatever asks.
	 * Every Recommendation, Quote, Decision, last buy price, Flips and saved
	 * default tier read passes through here. Safe from any thread.
	 */
	private boolean personalAllowed()
	{
		return gameSessionValidated && goldKnown && liveOffers != null && !unsupportedMode
			&& !characterUnchecked && offerTracker != null
			&& offerTracker.characterVerified() && apiClient.detectedCharacter() != null;
	}

	/**
	 * The context a personal request is asked under, captured in one piece, or
	 * null until the first complete Grand Exchange and coin reads since login,
	 * and while {@link #personalAllowed} says no.
	 */
	@Nullable
	private LiveContext currentLiveContext()
	{
		if (!personalAllowed() || settledMembership == null)
		{
			return null;
		}
		synchronized (personalContextLock)
		{
			LiveOffers live = liveOffers;
			if (live == null || !goldKnown)
			{
				return null;
			}
			return new LiveContext(currentGoldCount, live.freeSlots, live.active, personalContextRevision.get(),
				live.membership, live.f2pWorld);
		}
	}

	/** Makes every cached Quote and every reply in flight stale: the context they were asked under has changed. */
	private void invalidatePersonalContext()
	{
		synchronized (personalContextLock)
		{
			personalContextRevision.incrementAndGet();
			if (personalQuotes != null)
			{
				personalQuotes.reset();
			}
		}
	}

	/** A Quote landed (or a call ended without one): redraw what depends on it. EDT-only. */
	private void onPersonalQuoteChanged()
	{
		if (personalPinQuoteItem != NO_ITEM)
		{
			applyPersonalPinQuote(personalPinQuoteItem);
		}
		if (viewingItemId != NO_ITEM)
		{
			renderCurrentCandidate();
		}
	}

	/**
	 * The Sidebar's Account changed, or the session moved between connected
	 * and not: draws the connection card, and drops the showing session when the
	 * recommendations on screen no longer belong to what is bound (another
	 * Account, another Linked device or origin, a logout, a renewal that ended
	 * the binding, or a cleared Server address). A Connect in progress changes
	 * nothing yet: the Account on screen is only replaced once another one is
	 * bound. An in-place renewal ({@link SessionView#renewing()}) keeps the
	 * binding, the last good display, the Offer Tracker's recording and any
	 * Decision waiting for the successor. A session that becomes connected asks
	 * for its first Recommendation. EDT-only.
	 */
	private void onSessionView(SessionView view)
	{
		if (view.phase() == SessionView.Phase.CONNECTED && !Objects.equals(bindingOf(view), shownBinding)
			&& !Objects.equals(bindingOf(view), shownDetectionBinding))
		{
			shownDetection = null;
			shownDetectionBinding = null;
			currentAccess = null;
			panel.showGameContext(ConnectionCard.Context.IDENTIFICATION_PENDING);
		}
		panel.showSession(view);
		if (view.phase() == SessionView.Phase.CONNECTED && shownDetection == null)
		{
			panel.showGameContext(unsupportedMode ? ConnectionCard.Context.UNSUPPORTED_MODE
				: ConnectionCard.Context.IDENTIFICATION_PENDING);
		}
		if (characterDetector != null)
		{
			characterDetector.sessionChanged();
		}
		boolean newlyConnected;
		long check;
		synchronized (characterCheckLock)
		{
			newlyConnected = offerTracker.sessionChanged(view);
			if (newlyConnected)
			{
				characterUnchecked = true;
				characterCheckGeneration++;
			}
			else if (view.phase() != SessionView.Phase.CONNECTED && !view.renewing())
			{
				characterUnchecked = true;
				characterCheckGeneration++;
			}
			check = characterCheckGeneration;
		}
		if (newlyConnected)
		{
			personalResumeNeeded = true;
			clientThread.invokeLater(() -> recordIfInGame(check));
		}
		if (view.phase() != SessionView.Phase.CONNECTED && !view.renewing())
		{
			panel.showUnresolvedEvidence(0);
		}
		sessionPhase = view.phase();
		boolean connected = view.phase() == SessionView.Phase.CONNECTED;
		boolean wasConnected = sessionWasConnected;
		sessionWasConnected = connected;
		if (connected && personal != null && personalAllowed())
		{
			personal.resumePending();
		}
		if (view.phase() == SessionView.Phase.AWAITING_BROWSER || view.phase() == SessionView.Phase.FINISHING
			|| view.phase() == SessionView.Phase.RESUMING)
		{
			return;
		}
		String binding = bindingOf(view);
		boolean first = !shownFirstSessionView;
		boolean changed = !Objects.equals(binding, shownBinding);
		shownFirstSessionView = true;
		shownBinding = binding;
		if (changed)
		{
			shownCharacter = null;
			defaultSettledFor = null;
			resetShownRecommendations();
			resetPortfolio();
		}
		if (changed || first)
		{
			renderCurrentCandidate();
			if (changed)
			{
				showSuggestedSearchItem();
			}
			panel.setShortlistAge(lastGeneratedAt);
			renderStaleness();
		}
		if (connected && (changed || !wasConnected))
		{
			fetchRecommendations();
			fetchFlipStats();
		}
	}

	/**
	 * Drops the last buy prices and the Stats ledger of whatever was bound, and
	 * every reply in flight for it, then redraws the card empty. EDT-only.
	 */
	private void resetPortfolio()
	{
		lastBuyPriceCache.clear();
		if (panel != null)
		{
			panel.clearPortfolioUnreachable();
		}
		renderStats();
	}

	/** Who the recommendations belong to while {@code view} is showing; null when no one. Static so a test can read it. */
	static String bindingOf(SessionView view)
	{
		switch (view.phase())
		{
			case CONNECTED:
			case PAUSED:
				return view.origin() + "|" + view.accountId() + "|" + view.deviceId();
			case RESUMING:
			case UNREACHABLE:
				return view.renewing() ? view.origin() + "|" + view.accountId() + "|" + view.deviceId() : null;
			default:
				return null;
		}
	}

	/**
	 * Refetches the whole flip log over the Plugin session. Called at startup
	 * and when a session becomes connected; the portfolio refreshes itself
	 * when the server has accepted new evidence, so there is no poll.
	 */
	private void fetchFlipStats()
	{
		PersonalPortfolio portfolio = personalPortfolio;
		if (portfolio != null && personalAllowed())
		{
			portfolio.refreshFlips();
		}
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
	 * Picker callback, and unlike {@link #selectStatsWindow} this costs a
	 * request: a tier is the round trip the server prices under, so every
	 * number on screen was computed for the previous one and none of it
	 * carries over. The whole showing session is therefore dropped before
	 * asking again -- the skip set and the pin (a skip is an answer to "not
	 * this item, at this deadline", which a new deadline re-opens), the
	 * shortlist itself, the viewing item's quote, the search-suggestion row,
	 * and QuoteCache's in-game quotes.
	 *
	 * session.startNewSession() also bumps the session generation, which is
	 * what makes a recommendations response already in flight under the
	 * previous tier get dropped instead of overwriting the new tier's state.
	 *
	 * A pick is saved, and from then on the Account's saved default no longer
	 * moves the picker.
	 *
	 * EDT-only, like every other write of session's state -- Swing delivers
	 * the picker's event there already.
	 */
	private void selectTradeHorizonTier(TradeHorizonTier tier)
	{
		tierPicked = true;
		configManager.setConfiguration(FlipCopilotConfig.GROUP, FlipCopilotConfig.TRADE_HORIZON_TIER_KEY, tier);
		showTier(tier);
		fetchRecommendations();
	}

	/**
	 * Drops everything priced under the previous tier and renders under
	 * {@code tier}; the caller asks for a Recommendation. See
	 * {@link #selectTradeHorizonTier}. EDT-only.
	 */
	private void showTier(TradeHorizonTier tier)
	{
		tradeHorizonTier = tier;
		resetShownRecommendations();

		renderCurrentCandidate();
		showSuggestedSearchItem();
		panel.setShortlistAge(lastGeneratedAt);
		renderStaleness();
	}

	/**
	 * Drops everything the showing session holds: the skip set and the pin, the
	 * shortlist and its run, the viewing item's quote, and QuoteCache. It also
	 * bumps the session generation and calls off every authenticated poll in
	 * flight, so a reply asked under the old tier, Account or session is dropped
	 * on arrival. Shared by a tier change and an Account change. EDT-only.
	 */
	private void resetShownRecommendations()
	{
		session.startNewSession();
		geSearchSuggestion.clear();
		if (personal != null)
		{
			personal.reset();
		}
		currentItems = Collections.emptyList();
		currentRemainingSlots = Integer.MAX_VALUE;
		lastGeneratedAt = null;
		viewingItemQuote = null;
		viewingItemQuoteFailure = null;
		personalPinQuoteItem = NO_ITEM;
		quoteCache.clear();
		if (panel != null)
		{
			panel.clearPersonalUnreachable();
			panel.clearQuoteUnreachable();
			panel.clearDecisionNotice();
		}
	}

	/**
	 * Re-slices the ledger for the current range and draws it. Safe to call
	 * from any thread -- it hops to the EDT itself, because its three callers
	 * (an OkHttp callback, the redraw timer, and the picker) each arrive on a
	 * different one.
	 */
	private void renderStats()
	{
		SwingUtilities.invokeLater(() -> {
			if (panel != null)
			{
				StatsWindow window = statsWindow;
				long startMs = window.startMs(System.currentTimeMillis(), sessionStartMs);
				PersonalPortfolio portfolio = personalPortfolio;
				StatsLedger ledger = portfolio == null ? StatsLedger.empty() : portfolio.ledger();
				StatsView view = ledger.slice(startMs);
				panel.showStats(window, view);
			}
		});
	}

	/**
	 * Retires personal advice as soon as this window leaves its game session.
	 * A hop keeps the Stats session range but retires advice until the new
	 * world is identified and read. A new login starts a new Stats range.
	 */
	@Subscribe
	public void onGameStateChanged(GameStateChanged event)
	{
		GameState previous = lastGameState;
		GameState current = event.getGameState();
		lastGameState = judgedState(previous, current);
		if (previous == GameState.LOGGED_IN && lastGameState != GameState.LOGGED_IN)
		{
			// A hop can expose a temporary zero before the paid varp arrives.
			// A region load's LOADING is not judged a transition, so it keeps
			// live context: the membership varp only resets on login and hop.
			retireGameContext(false);
		}
		if (current == GameState.LOGGED_IN && previous != GameState.LOGGED_IN)
		{
			log.info("Game state {} -> LOGGED_IN", previous);
		}
		if (current == GameState.LOGIN_SCREEN && previous != GameState.LOGGED_IN)
		{
			retireGameContext(false);
		}
		if (current == GameState.LOGIN_SCREEN)
		{
			loginEstablished = false;
		}
		if (current == GameState.LOGGED_IN && previous != GameState.LOGGED_IN && loginEstablished)
		{
			characterDetectionPending = true;
			characterDetectionTicks = 0;
			clientThread.invokeLater(this::readCurrentInventory);
		}
		if (isNewLogin(previous, current))
		{
			loginEstablished = true;
			long check;
			synchronized (characterCheckLock)
			{
				characterUnchecked = true;
				check = ++characterCheckGeneration;
			}
			// A reconnect reaches here without the login screen: its recording
			// starts again from this login's reconciliation.
			offerTracker.characterLogout();
			recordIfInGame(check);
			clientThread.invokeLater(this::readCurrentInventory);
			characterDetectionPending = true;
			characterDetectionTicks = 0;
			lastDetectedMembership = null;
			sessionStartMs = System.currentTimeMillis();
			renderStats();
			SwingUtilities.invokeLater(this::handleLogin);
		}
	}

	private void retireGameContext(boolean unsupported)
	{
		gameContextGeneration.incrementAndGet();
		if (apiClient != null)
		{
			apiClient.cancelPendingPersonalReads();
		}
		if (personalQuotes != null)
		{
			personalQuotes.reset();
		}
		if (personalPortfolio != null)
		{
			personalPortfolio.reset();
		}
		gameSessionValidated = false;
		unsupportedMode = unsupported;
		observedAccountHash = -1;
		synchronized (characterCheckLock)
		{
			characterUnchecked = true;
			characterCheckGeneration++;
		}
		goldKnown = false;
		liveContextKnown = false;
		settledMembership = null;
		membershipZeroTicks = 0;
		characterDetectionPending = false;
		lastDetectedMembership = null;
		resetClientGeState();
		offerTracker.characterLogout();
		if (characterDetector != null)
		{
			characterDetector.logout();
		}
		SwingUtilities.invokeLater(() -> {
			personalResumeNeeded = true;
			shownCharacter = null;
			shownDetection = null;
			shownDetectionBinding = null;
			currentAccess = null;
			resetShownRecommendations();
			resetPortfolio();
			viewingItemId = NO_ITEM;
			panel.showGameContext(unsupported ? ConnectionCard.Context.UNSUPPORTED_MODE
				: ConnectionCard.Context.IDENTIFICATION_PENDING);
			renderCurrentCandidate();
			panel.setShortlistAge(lastGeneratedAt);
			renderStaleness();
		});
	}

	/**
	 * True for a real login transition (login screen -> logged in), false
	 * for a world hop (LOGGED_IN -> HOPPING -> LOADING -> LOGGED_IN, whose
	 * final leg's `previous` is HOPPING, matching neither branch here).
	 * judgedState never keeps LOADING as `previous`.
	 * Static and RuneLite-Client-free on purpose so it is directly
	 * unit-testable (see FlipCopilotPluginTest) -- it only compares two
	 * GameState values, it never reads Client. Shared by onGameStateChanged
	 * above for both the Stats card's session start and the recommendations
	 * session reset, so the two can never disagree about what a login is.
	 */
	static boolean isNewLogin(GameState previous, GameState current)
	{
		return current == GameState.LOGGED_IN
			&& (previous == GameState.LOGIN_SCREEN || previous == GameState.LOGGING_IN);
	}

	/**
	 * The state the next transition is judged from. A login passes LOGGING_IN
	 * -> LOADING -> LOGGED_IN, and every region load passes through LOADING
	 * too, so LOADING is never kept. Pure.
	 */
	static GameState judgedState(GameState previous, GameState current)
	{
		return current == GameState.LOADING ? previous : current;
	}

	/**
	 * True from a login until the login screen: a Connect made in one of these
	 * states is followed by no login transition (see isNewLogin), so
	 * recordIfInGame starts recording at the Connect instead. LOADING counts:
	 * a login's own LOADING only means the login records twice. Pure.
	 */
	static boolean inGame(GameState state)
	{
		return state == GameState.LOGGED_IN || state == GameState.LOADING || state == GameState.HOPPING
			|| state == GameState.CONNECTION_LOST;
	}

	/**
	 * Client thread, after the Offer Tracker has tried to open the detected
	 * Character's partition. Only a successful start for this connection and
	 * login opens personal traffic. The EDT also rejects a result if a newer
	 * connection or login has replaced the check that produced it.
	 */
	private void settleCharacter(long check)
	{
		boolean verified;
		boolean retry;
		synchronized (characterCheckLock)
		{
			if (check != characterCheckGeneration)
			{
				return;
			}
			verified = offerTracker.characterVerified();
			characterUnchecked = !verified;
			retry = offerTracker.bindingBusy() && pendingCharacterRetry != check;
			if (retry)
			{
				pendingCharacterRetry = check;
			}
		}
		if (retry)
		{
			// A lock held by another RuneLite must never park the client thread.
			// The callback and the check itself both reject a replaced login.
			ScheduledExecutorService executor = evidenceExecutor;
			if (executor != null)
			{
				try
				{
					executor.schedule(() -> clientThread.invokeLater(() -> {
						synchronized (characterCheckLock)
						{
							if (check != characterCheckGeneration)
							{
								return;
							}
							pendingCharacterRetry = -1;
						}
						recordIfInGame(check);
					}), 250, TimeUnit.MILLISECONDS);
				}
				catch (RejectedExecutionException ignored)
				{
					// Shutdown has ended this check.
				}
			}
		}
		if (verified)
		{
			SwingUtilities.invokeLater(() -> {
				synchronized (characterCheckLock)
				{
					if (check != characterCheckGeneration)
					{
						return;
					}
					resumePersonal();
					if (personal != null)
					{
						personal.resumePending();
					}
				}
			});
		}
	}

	/**
	 * EDT. A passed check asks again for whatever a new connection or detection
	 * held back. A check for another Character than the one the Sidebar's
	 * personal state was asked for first drops all of it (the shortlist,
	 * Quotes, last buys and Stats): {@code session.startNewSession()} inside
	 * {@link #resetShownRecommendations} bumps the generation, and the
	 * Portfolio and Quote resets bump their own, so a reply asked for the
	 * previous Character is dropped when it lands.
	 */
	private void resumePersonal()
	{
		if (panel == null || !personalAllowed())
		{
			return;
		}
		DetectedCharacter detected = apiClient.detectedCharacter();
		String character = detected == null ? null : detected.characterId();
		if (shownCharacter != null && !shownCharacter.equals(character))
		{
			personalResumeNeeded = true;
			invalidatePersonalContext();
			resetShownRecommendations();
			resetPortfolio();
			renderCurrentCandidate();
			showSuggestedSearchItem();
			panel.setShortlistAge(lastGeneratedAt);
			renderStaleness();
		}
		shownCharacter = character;
		if (shownDetection == null && panel != null)
		{
			panel.showGameContext(ConnectionCard.Context.RESOLVED);
		}
		renderCurrentCandidate();
		if (!personalResumeNeeded)
		{
			return;
		}
		personalResumeNeeded = false;
		fetchRecommendations();
		fetchFlipStats();
	}

	/**
	 * Client thread, after a login, a newly connected identity or a detection.
	 * While the game is in and detection has named its Character, recording
	 * starts into that Character's partition; before detection, or for a
	 * Character the website has not linked, nothing is recorded. Reads the
	 * client, not lastGameState, which is null when the plugin started after
	 * login. Either way the check is settled here, which is what lets
	 * personal requests go out for the Character.
	 */
	private void recordIfInGame(long check)
	{
		synchronized (characterCheckLock)
		{
			if (check != characterCheckGeneration)
			{
				return;
			}
			DetectedCharacter detected = apiClient.detectedCharacter();
			if (gameSessionValidated && client.getGameState() == GameState.LOGGED_IN
				&& !offerTracker.isRecording() && detected != null)
			{
				log.info("Character detected in the game; starting Offer recording");
				offerTracker.connectedInGame(detected);
			}
			settleCharacter(check);
		}
	}

	/**
	 * Client thread. Reports the logged-in Character once per validated login,
	 * from a tick in the game: never at the login transition itself, and never
	 * because an account hash is present, which it can be outside a Game
	 * session. The name can load a few ticks after login, so the report waits
	 * for one and then goes without it; a missing name never makes the server
	 * link another Character.
	 */
	private void detectCharacterIfPending()
	{
		String membership = settledMembership;
		if (lastDetectedMembership != null && membership != null && !membership.equals(lastDetectedMembership))
		{
			characterDetectionPending = true;
		}
		if (!characterDetectionPending || !gameSessionValidated || client.getGameState() != GameState.LOGGED_IN)
		{
			return;
		}
		Player player = client.getLocalPlayer();
		String name = player == null ? null : player.getName();
		if (name == null && ++characterDetectionTicks < CHARACTER_NAME_WAIT_TICKS)
		{
			return;
		}
		EnumSet<WorldType> worldTypes = client.getWorldType();
		CharacterDetector detector = characterDetector;
		if (worldTypes == null || detector == null || membership == null)
		{
			return;
		}
		characterDetectionPending = false;
		CharacterDetectionRequest request = characterDetection(RuneScapeProfileType.getCurrent(client), worldTypes,
			client.getAccountHash(), name, membership);
		if (request != null)
		{
			detector.observe(request);
			lastDetectedMembership = membership;
		}
	}

	private void settleMembershipSignal()
	{
		if (client.getGameState() != GameState.LOGGED_IN)
		{
			settledMembership = null;
			membershipZeroTicks = 0;
			return;
		}
		int days = client.getVarpValue(VarPlayer.MEMBERSHIP_DAYS);
		if (days < 0)
		{
			settledMembership = null;
			membershipZeroTicks = 0;
		}
		else if (days > 0)
		{
			settledMembership = CharacterDetectionRequest.MEMBER;
			membershipZeroTicks = 0;
		}
		else if (++membershipZeroTicks >= MEMBERSHIP_ZERO_WAIT_TICKS)
		{
			settledMembership = CharacterDetectionRequest.F2P;
		}
		else
		{
			settledMembership = null;
		}
	}

	/**
	 * What a login reports, or null when it reports nothing. Only the standard
	 * profile on an ordinary world resolves to a Character: seasonal, Deadman,
	 * beta and other modes keep their own economies, and a tournament or
	 * no-save world keeps nothing. A login without an account hash (-1) has no
	 * binding. Membership comes from the game's signal separately from the
	 * world's trading restriction. Pure.
	 */
	@Nullable
	static CharacterDetectionRequest characterDetection(RuneScapeProfileType profile, Set<WorldType> worldTypes,
		long accountHash, @Nullable String name, String membership)
	{
		if (isUnsupportedMode(profile, worldTypes) || accountHash == -1)
		{
			return null;
		}
		return new CharacterDetectionRequest(accountHash, name, membership);
	}

	private static boolean isUnsupportedMode(RuneScapeProfileType profile, Set<WorldType> worlds)
	{
		return profile != RuneScapeProfileType.STANDARD || worlds.contains(WorldType.DEADMAN)
			|| worlds.contains(WorldType.SEASONAL) || worlds.contains(WorldType.BETA_WORLD)
			|| worlds.contains(WorldType.TOURNAMENT_WORLD) || worlds.contains(WorldType.NOSAVE_MODE);
	}

	/**
	 * Starts a fresh recommendations session at login: clears the skip set and
	 * the pin, then asks the server under the new session. EDT-only,
	 * like every other write of session's state.
	 */
	private void handleLogin()
	{
		session.startNewSession();
		currentItems = Collections.emptyList();
		fetchRecommendations();
	}

	private void fetchTaxConfig()
	{
		fetchTaxConfig(config::serverOrigin);
	}

	private void fetchTaxConfig(String rawOrigin)
	{
		fetchTaxConfig(() -> rawOrigin);
	}

	/**
	 * Reads the origin under taxConfigLock: a poll that read origin A outside
	 * the lock and then lost the race to a switch to B would otherwise put A
	 * back and let A's reply replace B's rules.
	 */
	private void fetchTaxConfig(Supplier<String> originSource)
	{
		final String rawOrigin;
		final String origin;
		final long generation;
		synchronized (taxConfigLock)
		{
			rawOrigin = originSource.get();
			origin = rawOrigin == null ? "" : rawOrigin.trim();
			if (!Objects.equals(origin, taxConfigOrigin))
			{
				taxConfigOrigin = origin;
				taxConfigGeneration++;
				taxConfigCache.set(null);
			}
			generation = taxConfigGeneration;
		}
		FlipApiClient.TaxConfigCallback callback = new FlipApiClient.TaxConfigCallback()
		{
			@Override
			public void onSuccess(TaxConfig taxConfig)
			{
				synchronized (taxConfigLock)
				{
					if (generation == taxConfigGeneration)
					{
						taxConfigCache.set(taxConfig);
					}
				}
			}

			@Override
			public void onFailure(IOException e)
			{
				// No panel feedback here -- the recommendations fetch (also
				// started at startup) reports "server unreachable" on its
				// own cadence, so a second copy of that message would just
				// be redundant.
			}
		};
		if (origin.isEmpty())
		{
			return;
		}
		// The rules are public: the configured origin is asked with no
		// credential, even while a session is connected.
		try
		{
			apiClient.fetchTaxConfig(ServerOrigin.parse(origin).url(), callback);
		}
		catch (IllegalArgumentException e)
		{
			log.debug("tax config not fetched: {}", e.getMessage());
		}
	}

	/**
	 * One authenticated poll: the live game state exactly as the Grand Exchange
	 * and the inventory show it. Nothing is guessed: until the offers array and
	 * the coin count have both been read since login, no poll goes out (the
	 * read that completes them asks again, see refreshClientGeState and
	 * onItemContainerChanged). Zero gold and zero free slots are real values
	 * and are sent as they are. Nothing is sent unless an Account is connected.
	 *
	 * Called on every event that can change the advice
	 * (the panel opening, a skip, an offer placed/filled/cancelled, login)
	 * plus, as a catch-all, every RECOMMENDATIONS_IDLE_POLL_SECONDS.
	 *
	 * EDT-only: it reads session's skip set and pin (see that class's own
	 * threading rule) and currentGoldCount/standingBuyItemIds (client-thread
	 * writers, read here via their `volatile`). Every call site hops to the
	 * EDT via SwingUtilities.invokeLater before calling this, even ones
	 * already running there, matching the file's existing style.
	 */
	private void fetchRecommendations()
	{
		if (!askForDefaultTierFirst())
		{
			pollNow();
		}
	}

	/** Asks for a Recommendation under the current tier, whatever the default's state. EDT-only. */
	private void pollNow()
	{
		LiveContext live = currentLiveContext();
		if (personal != null && live != null)
		{
			personal.poll(live, session.skipIds());
		}
	}

	/**
	 * True while the binding's first Recommendation waits for the Account's
	 * saved default tier, which this asks for when no ask is in flight. Once
	 * the operator has picked a tier, or the server has answered for this
	 * binding, nothing waits. Waiting keeps a Recommendation priced under the
	 * plugin's fallback tier from being saved for the Account first. EDT-only.
	 */
	private boolean askForDefaultTierFirst()
	{
		String binding = shownBinding;
		if (tierPicked || binding == null || binding.equals(defaultSettledFor))
		{
			return false;
		}
		if (binding.equals(defaultAskedFor))
		{
			return true;
		}
		PluginSession plugin = pluginSession;
		SessionAuthorization auth = plugin == null ? null : plugin.authorization();
		if (auth == null || !personalAllowed())
		{
			// Nothing waits: no poll goes out either until personal requests are allowed.
			return false;
		}
		defaultAskedFor = binding;
		long context = gameContextGeneration.get();
		apiClient.fetchDefaultHorizon(auth.credential(), new FlipApiClient.DefaultHorizonCallback()
		{
			@Override
			public void onSuccess(int defaultHorizonMinutes)
			{
				TradeHorizonTier tier = TradeHorizonTier.ofMinutes(defaultHorizonMinutes);
				if (tier == null)
				{
					log.warn("the saved default tier ({} min) is not one the Sidebar lists", defaultHorizonMinutes);
				}
				SwingUtilities.invokeLater(() -> onDefaultTier(plugin, auth, context, binding, tier, true));
			}

			@Override
			public void onFailure(IOException e)
			{
				if (isAuthFailure(e))
				{
					plugin.reportUnauthorized(auth);
				}
				log.warn("could not read the saved default tier: {}", e.getClass().getSimpleName());
				boolean settled = isPermanentRefusal(e);
				SwingUtilities.invokeLater(() -> onDefaultTier(plugin, auth, context, binding, null, settled));
			}
		});
		return true;
	}

	/**
	 * The saved default arrived, or could not be shown ({@code tier} null).
	 * Until the operator picks, the picker moves to the default without saving
	 * it, or to the plugin's fallback tier when there is none to show, then the
	 * held Recommendation goes out. A reply for an earlier binding changes
	 * nothing; one for an earlier session or game context of this binding asks
	 * again. EDT-only.
	 */
	private void onDefaultTier(PluginSession plugin, SessionAuthorization auth, long context, String binding,
		@Nullable TradeHorizonTier tier, boolean settled)
	{
		if (!binding.equals(defaultAskedFor))
		{
			return;
		}
		defaultAskedFor = null;
		if (tierPicked)
		{
			// The pick polled already, and so did any session renewed since.
			return;
		}
		if (!binding.equals(shownBinding))
		{
			return;
		}
		if (!plugin.isCurrent(auth) || context != gameContextGeneration.get())
		{
			// A renewal or a new login while this was in flight held its poll
			// behind it. A retired game context also cancels the ask, which
			// is no failed connection to fall back on.
			fetchRecommendations();
			return;
		}
		if (settled)
		{
			defaultSettledFor = binding;
		}
		// Nothing is stored before a pick, so the config answers with its own
		// default: the one fallback constant. Not the current tier, which may
		// be the previous Account's default.
		TradeHorizonTier shown = tier != null ? tier : config.tradeHorizonTier();
		if (shown != tradeHorizonTier)
		{
			panel.setTier(shown);
			showTier(shown);
		}
		// Directly: for a binding left open by a failed connection,
		// fetchRecommendations would only ask again.
		pollNow();
	}

	/**
	 * A refusal asking again would only repeat, which settles the binding on
	 * the fallback tier. A failed connection, a 429, a 5xx or an expired bearer
	 * leaves it open, so a later fetch (or the renewed session) asks again.
	 */
	private static boolean isPermanentRefusal(IOException e)
	{
		if (!(e instanceof TransportException))
		{
			return false;
		}
		switch (((TransportException) e).kind())
		{
			case AUTHENTICATION:
			case RATE_LIMITED:
			case UNAVAILABLE:
			case SERVER:
				return false;
			default:
				return true;
		}
	}

	private static boolean isAuthFailure(IOException e)
	{
		return e instanceof TransportException
			&& ((TransportException) e).kind() == TransportException.Kind.AUTHENTICATION;
	}

	/**
	 * Merges an answer into session (see RecommendationSession.applyResponse
	 * for the merge rule) and renders the result. {@code sourceId} is the saved
	 * Recommendation the answer is (a Decision echoes it back). EDT-only, like
	 * every other write of session's state.
	 */
	private void applyShortlist(List<ShortlistItem> items, @Nullable Long sourceId, int remainingSlots,
		@Nullable Double generatedAt)
	{
		currentItems = items;
		currentRemainingSlots = remainingSlots;
		lastGeneratedAt = generatedAt;

		RecommendationSession.Outcome outcome = session.applyResponse(items, sourceId);
		if (outcome != RecommendationSession.Outcome.DROPPED)
		{
			personalPinQuoteItem = NO_ITEM;
		}
		if (outcome == RecommendationSession.Outcome.DROPPED)
		{
			// Never remove the card. Its last known numbers stay
			// on screen (session.pinnedItem() is untouched by a DROPPED
			// outcome) while a fresh, on-demand quote is fetched for a
			// reason -- POST /api/recommendations only ever returns allocated
			// items, so it can't itself say why one stopped qualifying.
			applyPersonalPinQuote(session.pinnedItemId());
		}

		panel.setShortlistAge(lastGeneratedAt);
		renderCurrentCandidate();
		showSuggestedSearchItem();
		renderStaleness();
		if (outcome == RecommendationSession.Outcome.UPDATED_IN_PLACE)
		{
			panel.flashUpdated();
		}
	}

	/**
	 * The Character's Free allowance is spent. The first exhausted answer drops
	 * every piece of buy advice the plugin holds -- the pin, the shortlist and
	 * its search suggestion, the Viewing item's Quote and every cached or
	 * in-flight Quote the highlighters read -- and the session generation moves
	 * on, so no reply asked before it can bring one back. Recording and
	 * evidence delivery are untouched. EDT-only.
	 */
	private void applyExhaustion(List<SellGuidance> guidance, @Nullable Long resetAtMs)
	{
		boolean first = session.exhaustion() == null;
		session.exhaust(guidance, resetAtMs);
		if (first)
		{
			dropHeldAdvice();
			if (personalQuotes != null)
			{
				personalQuotes.exhaust();
			}
		}
		renderCurrentCandidate();
	}

	/** Drops the shortlist, its search suggestion and the Viewing item's Quote. EDT-only. */
	private void dropHeldAdvice()
	{
		if (geSearchSuggestion != null)
		{
			geSearchSuggestion.clear();
		}
		currentItems = Collections.emptyList();
		currentRemainingSlots = Integer.MAX_VALUE;
		lastGeneratedAt = null;
		viewingItemQuote = null;
		viewingItemQuoteFailure = null;
		personalPinQuoteItem = NO_ITEM;
		panel.setShortlistAge(null);
	}

	/**
	 * The detected Character's access as the newest answer states it; null
	 * when no Character is shown. An answer about another Character than this
	 * window's is ignored, so one window's answer never moves another's
	 * advice. Becoming inactive drops every piece of advice the plugin holds,
	 * sell guidance included -- the pin, the shortlist, every cached or
	 * in-flight Quote the highlighters read -- and moves the session
	 * generation on, so no reply asked before it can bring any back. A later
	 * answer that serves advice again lifts it. Recording and evidence
	 * delivery are untouched. EDT-only.
	 */
	private void applyAccess(@Nullable CharacterAccess next, long revision)
	{
		if (revision <= appliedAccessRevision)
		{
			return;
		}
		appliedAccessRevision = revision;
		applyAccess(next);
	}

	/** An older refusal drops advice, then asks again because a newer flight may be invalidated by deactivation. */
	private boolean applyInactiveAccess(CharacterDetection.Character character, long revision)
	{
		if (panel == null || revision <= appliedAccessRevision)
		{
			return false;
		}
		boolean newerRequestIssued = revision < accessRevision.get();
		applyAccess(character.currentAccess(), revision);
		if (newerRequestIssued)
		{
			fetchRecommendations();
		}
		return true;
	}

	private void applyAccess(@Nullable CharacterAccess next)
	{
		DetectedCharacter detected = apiClient.detectedCharacter();
		if (next != null && (detected == null || !detected.characterId().equals(next.characterId())))
		{
			return;
		}
		CharacterAccess previous = currentAccess;
		boolean wasInactive = previous != null && previous.inactive();
		currentAccess = next == null ? null : next.orCapacityOf(previous);
		panel.showAccess(currentAccess);
		if (next != null && next.inactive() && !wasInactive)
		{
			session.deactivate();
			dropHeldAdvice();
			if (personalQuotes != null)
			{
				personalQuotes.reset();
			}
		}
		renderCurrentCandidate();
	}

	/**
	 * The pinned item's Quote over the Plugin session: the last good one at once
	 * when it is known, and again whenever a call lands (onPersonalQuoteChanged).
	 * Nothing is applied once the pin moved on. EDT-only.
	 */
	private void applyPersonalPinQuote(int itemId)
	{
		if (itemId != session.pinnedItemId())
		{
			personalPinQuoteItem = NO_ITEM;
			return;
		}
		personalPinQuoteItem = itemId;
		ItemQuote quote = personalQuote(itemId, tradeHorizonTier.minutes());
		if (quote != null)
		{
			session.applyPinQuote(itemId, quote);
			renderCurrentCandidate();
		}
	}

	/**
	 * "The operator opens the panel" -- fired by FlipCopilotPanel.onActivate.
	 * Runs on the EDT already (Swing's own tab-switch callback), but hops
	 * via invokeLater anyway to match every other fetchRecommendations call
	 * site's style.
	 */
	private void onPanelOpened()
	{
		SwingUtilities.invokeLater(this::fetchRecommendations);
	}

	/**
	 * "The operator clicks Refresh" -- fired by the Sidebar's Refresh button.
	 * Unlike {@link #onPanelOpened()}'s plain re-poll, this clears the pin
	 * first: the operator asking for a full refresh wants to see the
	 * server's current top item, not have the "never remove the pin"
	 * rule hold the same item on screen through a request they explicitly
	 * triggered. The skip set is left untouched -- Refresh is not a way to
	 * un-skip items. Button clicks already arrive on the EDT, but hops via
	 * invokeLater anyway to match every other fetchRecommendations call
	 * site's style.
	 */
	private void refresh()
	{
		SwingUtilities.invokeLater(() -> {
			session.clearPin();
			fetchRecommendations();
		});
	}

	/** Recomputes the stale badge from lastGeneratedAt -- called after every response, and on STATS_REDRAW_SECONDS so it can also appear between responses. EDT-only, like every other panel.* call. */
	private void renderStaleness()
	{
		panel.setStale(isStale(lastGeneratedAt, System.currentTimeMillis()));
	}

	/**
	 * True once a recommendations response's score_generated_at_ms is more than
	 * STALE_AFTER_SECONDS old. Static and Swing-free so it is directly
	 * unit-testable (see FlipCopilotPluginTest).
	 */
	static boolean isStale(@Nullable Double generatedAtEpochSeconds, long nowEpochMillis)
	{
		if (generatedAtEpochSeconds == null)
		{
			return false;
		}
		long ageSeconds = (nowEpochMillis / 1000L) - generatedAtEpochSeconds.longValue();
		return ageSeconds > STALE_AFTER_SECONDS;
	}

	private void skip()
	{
		SwingUtilities.invokeLater(this::doSkip);
	}

	/**
	 * EDT-only, like every other write of session's state. Adds the pinned
	 * item to the skip set and clears the pin (RecommendationSession.skip),
	 * then re-queries: the plugin shows the FIRST item the server returns.
	 *
	 * Resolves pendingDecision() BEFORE session.skip() runs -- skip() clears
	 * the pin, and RecommendationSession.pendingDecision()'s own doc comment
	 * requires reading it first: a skip is sent with the numbers that were
	 * actually on screen.
	 */
	private void doSkip()
	{
		RecommendationSession.PendingDecision pending = session.pendingDecision();
		session.skip();
		reportDecision(pending, "skip");
		fetchRecommendations();
	}

	/**
	 * Fire-and-forget -- never awaited, never allowed to affect the
	 * recommendations flow. A no-op if there is nothing to report (pending
	 * null). The Decision is for the Plugin session: the Recommendation that
	 * showed the numbers ({@code pending.sourceId}, not the newest one), and
	 * those numbers as shown. Never sent without that Recommendation.
	 */
	private void reportDecision(@Nullable RecommendationSession.PendingDecision pending, String action)
	{
		if (pending == null || personal == null || pending.sourceId == null || !personalAllowed())
		{
			return;
		}
		try
		{
			personal.decide(new DecisionSubmission(pending.sourceId, pending.itemId, action, pending.buy,
				pending.sell, pending.qty, pending.netUnit));
		}
		catch (IllegalArgumentException e)
		{
			log.warn("decision for item {} not sent: {}", pending.itemId, e.getMessage());
		}
	}

	/**
	 * Repaints the Item Search screen's search-suggestion row with the
	 * pinned candidate -- a no-op (via GeSearchSuggestion's own check) if
	 * that screen isn't open right now. Reads session.pinnedItem() directly
	 * rather than hopping to the EDT: safe from either thread, since
	 * pinnedItem is `volatile` with a single (EDT) writer -- see
	 * RecommendationSession's class comment.
	 */
	private void showSuggestedSearchItem()
	{
		ShortlistItem pinned = session.pinnedItem();
		if (pinned != null)
		{
			geSearchSuggestion.show(pinned);
		}
	}

	/**
	 * Fires the moment the Item Search screen opens (among other varc-5
	 * transitions) -- (re)paints its search-suggestion row with the pinned
	 * candidate so it shows our recommendation instead of whatever the
	 * player last actually searched for. Fires on the client thread, same
	 * as onGameTick, so reading session.pinnedItem() directly here is safe
	 * for the same reason (see RecommendationSession's class comment).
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
	 * Keeps the search-suggestion row in step with the Item Search box:
	 * GeSearchSuggestion hides its row once the player has typed (so it never
	 * covers a result) and brings it back when the box is cleared. Fires on
	 * the client thread.
	 *
	 * On a clear the client also rebuilds its own native row, and whether that
	 * lands before or after this event is not something we control, so the
	 * repaint is repeated once on the next game tick (onGameTick) -- a rebuild
	 * after our repaint would otherwise leave the player's last real search
	 * showing instead of the candidate.
	 */
	@Subscribe
	public void onVarClientStrChanged(VarClientStrChanged event)
	{
		if (event.getIndex() != VarClientID.MESLAYERINPUT
			|| client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) != VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT)
		{
			return;
		}
		String query = client.getVarcStrValue(VarClientID.MESLAYERINPUT);
		repaintSearchSuggestionNextTick = query == null || query.isEmpty();
		showSuggestedSearchItem();
	}

	/**
	 * Tracks the GE "Set up offer" screen and the GE "Offer status" screen
	 * (an already-placed offer, opened by clicking an active GE slot) so the
	 * sidebar can show whichever item is actually open instead of the
	 * pinned candidate, and so the "Set up offer" screen's open
	 * price/quantity prompt gets a suggestion line for a shortlisted item
	 * (see OfferFiller's class doc comment for why that's a separate widget
	 * below the native title, not a title overwrite). Client-thread-only
	 * (GameTick always fires there), reading currentItems directly rather
	 * than hopping to the EDT and back -- see the field comment on
	 * currentItems for why that's safe here.
	 *
	 * Deliberately does NOT touch the pin: opening either screen is a look,
	 * not a skip, so the item the operator was being shown stays pinned and
	 * resumes right where it left off once they close the screen (handled by
	 * the "neither screen open" branch below).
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
		settleMembershipSignal();
		if (!goldKnown)
		{
			readCurrentInventory();
		}
		// Every change since the last tick -- an Offer transition, a first
		// complete read, accepted evidence, an accept -- refreshes advice
		// once, after this tick's GE and coin reads are current.
		refreshClientGeState();
		detectCharacterIfPending();
		flushAdviceRefresh();
		boolean contextKnown = currentLiveContext() != null;
		if (contextKnown && !liveContextKnown)
		{
			// A Viewing item opened before the first coin and GE reads, or
			// before the character check, drew as loading without asking for
			// its Quote; the Recommendations poll this also starts may fail
			// and never redraw it.
			SwingUtilities.invokeLater(() -> {
				if (panel != null)
				{
					resumePersonal();
					onPersonalQuoteChanged();
				}
			});
		}
		liveContextKnown = contextKnown;

		if (repaintSearchSuggestionNextTick)
		{
			repaintSearchSuggestionNextTick = false;
			if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT)
			{
				showSuggestedSearchItem();
			}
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
				viewingItemQuoteFailure = null;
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
	 * updates it. Returns NO_ITEM if the slot or its offer can't be read, or
	 * the slot is empty: right after a collect the varbit can still name the
	 * emptied slot, and skipping that read keeps the item on screen rather
	 * than flickering to the recommendations view and back.
	 *
	 * VARBIT_GE_SELECTED_SLOT is 1-indexed (slots 1-8), while
	 * getGrandExchangeOffers() is 0-indexed (live-verified: using the raw
	 * value as the array index consistently pointed one slot ahead of the
	 * screen actually open).
	 */
	private int resolveDetailsScreenItemId()
	{
		return detailsScreenItemId(client.getVarbitValue(VARBIT_GE_SELECTED_SLOT), client.getGrandExchangeOffers());
	}

	static int detailsScreenItemId(int selectedSlot, GrandExchangeOffer[] offers)
	{
		int slot = selectedSlot - 1;
		if (offers == null || slot < 0 || slot >= offers.length)
		{
			return NO_ITEM;
		}
		GrandExchangeOffer offer = offers[slot];
		return offer != null && offer.getItemId() >= 1 ? offer.getItemId() : NO_ITEM;
	}

	/**
	 * (Re)starts tracking itemId as the sidebar's "viewing" item if it isn't
	 * already -- shared by both the "Set up offer" and "Offer status" screen
	 * paths in onGameTick above. No-ops if itemId is already what's being
	 * tracked (screen re-opened for the same item, or GameTick just
	 * repeating). An id below 1 is a Set up offer screen with no item chosen
	 * yet: nothing to view, and no Quote can be asked for it.
	 */
	private void trackViewingItem(int screenItemId)
	{
		int itemId = screenItemId < 1 ? NO_ITEM : screenItemId;
		if (itemId == viewingItemId)
		{
			return;
		}
		viewingItemId = itemId;
		viewingItemQuote = null;
		viewingItemQuoteFailure = null;
		SwingUtilities.invokeLater(this::renderCurrentCandidate);
		if (itemId != NO_ITEM && findCandidateByItemId(itemId) == null)
		{
			// Not one of the current shortlist candidates -- fetch an
			// on-demand quote so the sidebar/prompt suggestion can still
			// show a price for it (see viewingItemQuote's field comment).
			fetchViewingItemQuote(itemId);
		}
	}

	/**
	 * Refreshes everything fetchRecommendations reads from the game client's
	 * Grand Exchange offers. Client-thread-only (reads Client).
	 */
	private void refreshClientGeState()
	{
		if (client.getGameState() == GameState.LOGGED_IN && (loginEstablished || characterDetectionPending))
		{
			EnumSet<WorldType> worlds = client.getWorldType();
			if (worlds != null && isUnsupportedMode(RuneScapeProfileType.getCurrent(client), worlds))
			{
				if (!unsupportedMode)
				{
					retireGameContext(true);
				}
				return;
			}
			if (unsupportedMode)
			{
				unsupportedMode = false;
				offerTracker.clearLiveSlots();
				characterDetectionPending = true;
				characterDetectionTicks = 0;
			}
			long hash = client.getAccountHash();
			if (observedAccountHash != -1 && hash != observedAccountHash)
			{
				retireGameContext(false);
				characterDetectionPending = true;
				characterDetectionTicks = 0;
			}
			observedAccountHash = hash;
		}
		boolean newlyValidated = false;
		synchronized (personalContextLock)
		{
			Integer before = clientFreeSlots;
			standingBuyItemIds = collectStandingBuyItemIds();
			GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
			String membership = settledMembership;
			EnumSet<WorldType> worlds = client.getWorldType();
			boolean f2pWorld = worlds != null && !worlds.contains(WorldType.MEMBERS);
			int usable = CharacterDetectionRequest.MEMBER.equals(membership) ? 8 : 3;
			clientFreeSlots = membership == null || worlds == null ? null : countFreeSlots(offers, usable);
			LiveOffers previous = liveOffers;
			List<ActiveOffer> active = activeOffersFor(client.getGameState(), offers);
			if (active != null) {
				active = new ArrayList<>(active);
				active.removeIf(o -> o.slot() >= usable);
			}
			liveOffers = active == null || clientFreeSlots == null ? null : new LiveOffers(clientFreeSlots, active, membership, f2pWorld);
			if (previous != null && !previous.equals(liveOffers))
			{
				// An Offer was placed, finished, cancelled or collected. A
				// partial fill changes neither the snapshot nor what advice
				// says, so it waits for its evidence like any observation.
				invalidatePersonalContext();
				adviceRefreshPending.set(true);
			}
			if (before == null && clientFreeSlots != null)
			{
				// The first complete read of the offers since login: the poll
				// that was waiting for it can go out now.
				adviceRefreshPending.set(true);
			}
			if (client.getGameState() == GameState.LOGGED_IN && observedAccountHash != -1
				&& settledMembership != null && worlds != null && !unsupportedMode)
			{
				newlyValidated = !gameSessionValidated;
				gameSessionValidated = true;
			}
		}
		if (newlyValidated && apiClient.detectedCharacter() != null && offerTracker != null
			&& !offerTracker.characterVerified())
		{
			long check;
			synchronized (characterCheckLock)
			{
				check = characterCheckGeneration;
			}
			clientThread.invokeLater(() -> recordIfInGame(check));
		}
	}

	/** Sends the one refresh every change since the last tick asked for. Client-thread-only. */
	private void flushAdviceRefresh()
	{
		if (adviceRefreshPending.getAndSet(false))
		{
			SwingUtilities.invokeLater(this::fetchRecommendations);
		}
	}

	private void resetClientGeState()
	{
		synchronized (personalContextLock)
		{
			standingBuyItemIds = Collections.emptySet();
			clientFreeSlots = null;
			liveOffers = null;
			invalidatePersonalContext();
		}
	}

	/**
	 * {@link #countFreeSlots} only while LOGGED_IN: during login the offers
	 * array may already hold EMPTY placeholders for slots the server has not
	 * reported yet, which would read as free slots that are not.
	 */
	static Integer clientFreeSlotsFor(GameState gameState, GrandExchangeOffer[] offers)
	{
		return gameState == GameState.LOGGED_IN ? countFreeSlots(offers) : null;
	}

	/**
	 * Empty GE slots as the game client shows them, or null when the offers
	 * are not initialized yet (no array, not exactly 8 entries, or a missing
	 * entry) so no guess is sent. A slot holding any non-EMPTY offer --
	 * including a finished or cancelled one not yet collected -- is occupied.
	 */
	static Integer countFreeSlots(GrandExchangeOffer[] offers)
	{
		return countFreeSlots(offers, GE_SLOT_COUNT);
	}

	static Integer countFreeSlots(GrandExchangeOffer[] offers, int usable)
	{
		if (offers == null || offers.length != GE_SLOT_COUNT)
		{
			return null;
		}
		int free = 0;
		for (int slot = 0; slot < usable; slot++)
		{
			GrandExchangeOffer offer = offers[slot];
			if (offer == null)
			{
				return null;
			}
			if (offer.getState() == GrandExchangeOfferState.EMPTY)
			{
				free++;
			}
		}
		return free;
	}

	/** Complete live snapshot; unknown state waits for another read. Terminal Offers are occupied but inactive. */
	static List<ActiveOffer> activeOffersFor(GameState state, GrandExchangeOffer[] offers)
	{
		if (clientFreeSlotsFor(state, offers) == null)
		{
			return null;
		}
		List<ActiveOffer> active = new ArrayList<>();
		for (int slot = 0; slot < offers.length; slot++)
		{
			GrandExchangeOffer offer = offers[slot];
			switch (offer.getState())
			{
				case BUYING:
				case SELLING:
					if (offer.getItemId() < 1)
					{
						return null;
					}
					active.add(new ActiveOffer(slot, offer.getItemId(), offer.getState() == GrandExchangeOfferState.BUYING));
					break;
				case EMPTY:
				case BOUGHT:
				case SOLD:
				case CANCELLED_BUY:
				case CANCELLED_SELL:
					break;
				default:
					return null;
			}
		}
		return ActiveOffer.snapshot(active);
	}

	/** All item ids with a state == BUYING offer in any GE slot right now. Client-thread-only (reads Client) -- called from onGameTick and, for a same-tick-fresh read, from onGrandExchangeOfferChanged. */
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
	 * Refreshes the on-demand quote for `itemId` (a "Set up offer" screen open
	 * for an item that isn't a current shortlist candidate) and redraws once it
	 * lands. Safe to call from the client thread (onGameTick does): the session
	 * answers from its cache and any request is fire-and-forget.
	 */
	private void fetchViewingItemQuote(int itemId)
	{
		refreshPersonalViewingQuote(itemId);
		SwingUtilities.invokeLater(this::renderCurrentCandidate);
	}

	/**
	 * Takes the Viewing item's Quote from the Plugin session: the fresh one, the
	 * last good one while it refreshes or after a failure, or "failed" when
	 * nothing good is known. Asking again is cheap: the session answers from its
	 * 60-second cache, so each redraw may call this and a shown view still
	 * refreshes at most once a minute. Safe from the client thread and the EDT.
	 */
	private void refreshPersonalViewingQuote(int itemId)
	{
		int horizon = tradeHorizonTier.minutes();
		ItemQuote quote = personalQuote(itemId, horizon);
		if (itemId != viewingItemId)
		{
			return;
		}
		if (quote != null)
		{
			viewingItemQuote = quote;
			viewingItemQuoteFailure = null;
		}
		else if (personalQuotes != null)
		{
			viewingItemQuoteFailure = personalQuotes.failure(itemId, horizon);
		}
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

	/**
	 * Updates currentGoldCount from the player's real inventory coin count
	 * whenever it changes -- the figure every POST /api/recommendations request
	 * sizes against, sent even when unchanged (there is no separate push to
	 * suppress here, only this local field write). Fires on every inventory
	 * change, not just coin pickups/spends -- {@code ItemContainer.count(int)}
	 * is cheap (one linear scan of a ~28-slot array) so re-checking on an
	 * unrelated item move is not worth guarding against.
	 */
	@Subscribe
	public void onItemContainerChanged(ItemContainerChanged event)
	{
		if (event.getContainerId() != InventoryID.INVENTORY.getId())
		{
			return;
		}
		updateGold(event.getItemContainer());
	}

	private void readCurrentInventory()
	{
		if (client.getGameState() == GameState.LOGGED_IN)
		{
			ItemContainer inventory = client.getItemContainer(InventoryID.INVENTORY);
			if (inventory != null)
			{
				updateGold(inventory);
			}
		}
	}

	private void updateGold(ItemContainer inventory)
	{
		boolean firstRead = !goldKnown;
		currentGoldCount = inventory.count(COINS_ITEM_ID);
		goldKnown = true;
		// Only the first read asks: the poll that waited for it can go out.
		// A later coin change rides with the next refresh -- flipping moves
		// coins together with an Offer transition or a collection, which
		// refresh on their own, while alching or shopping must not spend the
		// request allowance. Quotes key on gold, so theirs never go stale.
		if (firstRead)
		{
			adviceRefreshPending.set(true);
		}
	}

	/**
	 * Refreshes the live GE read, which re-queries on the next tick when the
	 * change placed, finished, cancelled or collected an Offer -- "the
	 * operator places an offer" and "an offer fills or the operator cancels
	 * it", two of the events that can change the advice. A partial fill
	 * changes no advice and sends nothing. Also unpins if a buy offer for
	 * the pinned candidate appears: placing a buy for the item on screen is
	 * a clearer "I'm done with this one" signal than remembering to press
	 * Skip (preserves the old auto-advance behaviour), and the item is about
	 * to be excluded from the next response (as `holding` while buying, or
	 * as accepted after an instant fill), so unpinning here means the next
	 * response's first item is shown immediately instead of a stale card
	 * sitting on an item the operator is already buying.
	 *
	 * This same branch is also the Decision's "accept" signal. It deliberately
	 * keys on the pinned item and buy state, not an EMPTY -> BUYING history or
	 * the requested quantity. RuneLite does not promise an EMPTY callback for
	 * a slot after plugin startup, and an instant buy can first arrive as
	 * BOUGHT; either used to leave the card pinned until the operator skipped.
	 * pendingDecision() is resolved before session.accept() clears the pin.
	 */
	@Subscribe
	public void onGrandExchangeOfferChanged(GrandExchangeOfferChanged event)
	{
		GrandExchangeOffer offer = event.getOffer();
		GrandExchangeOfferState state = offer.getState();
		int itemId = offer.getItemId();
		log.warn("GE offer changed: slot={} state={} itemId={}", event.getSlot(), state, itemId);
		// Recomputed here, on the client thread this subscriber runs on, so
		// cached Quotes stop answering for the old snapshot at once. The
		// refresh itself waits for the next GameTick, whose read already
		// includes this transition: the item that just started buying is
		// excluded, so the server cannot hand it straight back to be
		// re-pinned after the accept below.
		refreshClientGeState();
		SwingUtilities.invokeLater(() -> {
			boolean buyOffer = state == GrandExchangeOfferState.BUYING
				|| state == GrandExchangeOfferState.BOUGHT;
			if (buyOffer && session.pinnedItemId() == itemId)
			{
				log.warn("GE offer changed: itemId={} matches the pinned candidate -- unpinning", itemId);
				RecommendationSession.PendingDecision pending = session.pendingDecision();
				session.accept();
				reportDecision(pending, "accept");
				// The pin is gone; the next card comes with the next refresh.
				adviceRefreshPending.set(true);
			}
		});
	}

	// Fills only the numeric prompt the player already has open (see
	// OfferFiller's doc comment), using the open offer's own item -- not the
	// pinned candidate, which can point at a different item than what's
	// actually on screen. Reads viewingItemId/currentItems, so like skip()
	// they're funneled through the EDT even though button clicks and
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
	 * offer" screen's item wins over the pinned candidate) so hotkeys that
	 * act on "the displayed item" (openWiki) never disagree with what's on
	 * screen. EDT-only, like every other read of viewingItemId/session's
	 * state.
	 */
	private int displayedItemId()
	{
		if (session.exhaustion() != null)
		{
			return NO_ITEM;
		}
		if (viewingItemId != NO_ITEM)
		{
			return viewingItemId;
		}
		return session.pinnedItemId();
	}

	// The single render path for the sidebar's main label -- called after
	// every event that could change what it should show (a recommendations
	// response, skip, offer screen opened/closed). Checking viewingItemId
	// first keeps a recommendations response landing mid-"Set up offer" from
	// clobbering the "Viewing" display back to the recommendations view (see
	// the field comment on viewingItemId above).
	private void renderCurrentCandidate()
	{
		panel.showBillingNotice(null);
		if (pluginSession != null && sessionPhase != SessionView.Phase.CONNECTED)
		{
			panel.showNotConnected();
			return;
		}
		if (pluginSession != null && unsupportedMode)
		{
			panel.showUnsupportedMode();
			return;
		}
		if (shownDetection != null && CharacterDetection.CONFIRMATION_NEEDED.equals(shownDetection.outcome()))
		{
			panel.showConfirmationNeeded();
			return;
		}
		CharacterAccess access = currentAccess;
		if (access != null && access.inactive())
		{
			panel.showAccessGuide(AccessGuide.inactive(access));
			return;
		}
		if (access == null && shownDetection != null && CharacterDetection.INACTIVE.equals(shownDetection.outcome()))
		{
			panel.showInactiveCharacter();
			return;
		}
		if (pluginSession != null && !personalAllowed())
		{
			panel.showIdentificationPending();
			return;
		}
		RecommendationSession.Exhaustion exhaustion = session.exhaustion();
		if (exhaustion != null && exhaustion.guidance.isEmpty())
		{
			// The upgrade card says what the billing notice would.
			panel.showAccessGuide(AccessGuide.exhausted(exhaustion.resetAtMs, access == null ? null : access.notice()));
			return;
		}
		panel.showBillingNotice(access == null ? null : AccessGuide.notice(access));
		if (exhaustion != null)
		{
			panel.showSellGuidance(exhaustion.guidance);
			return;
		}
		if (viewingItemId != NO_ITEM)
		{
			ShortlistItem matched = findCandidateByItemId(viewingItemId);
			if (matched == null)
			{
				refreshPersonalViewingQuote(viewingItemId);
			}
			if (matched != null)
			{
				panel.showViewingCandidate(matched);
			}
			else if (viewingItemQuote != null)
			{
				panel.showViewingQuote(viewingItemQuote);
			}
			else if (viewingItemQuoteFailure != null)
			{
				panel.showViewingQuoteUnavailable(viewingItemId, viewingItemQuoteFailure);
			}
			else
			{
				panel.showViewingQuoteLoading(viewingItemId);
			}
			return;
		}
		if (session.pinnedItemId() == RecommendationSession.NO_ITEM)
		{
			if (sessionPhase != SessionView.Phase.CONNECTED)
			{
				panel.showNotConnected();
				return;
			}
			if (currentRemainingSlots <= 0)
			{
				panel.showAllSlotsFilled();
			}
			else
			{
				panel.showNoCandidates();
			}
			return;
		}
		// Once the pinned item has dropped out of a response, session
		// carries an on-demand quote for it (fetchPinnedItemQuote) --
		// prefer that over the last known ShortlistItem so the numbers (and
		// rejection reason) stay as fresh as possible without ever blanking
		// the card.
		ItemQuote pinnedQuote = session.pinnedItemQuote();
		if (pinnedQuote != null)
		{
			panel.showCandidateFromQuote(pinnedQuote);
		}
		else if (session.pinnedItem() != null)
		{
			panel.showCandidate(session.pinnedItem());
		}
	}

	@Override
	protected void shutDown()
	{
		if (personal != null)
		{
			personal.reset();
			personal = null;
		}
		quoteCache.setPersonalSource(null);
		lastBuyPriceCache.setPersonalSource(null);
		if (personalPortfolio != null)
		{
			personalPortfolio.reset();
			personalPortfolio = null;
		}
		if (characterDetector != null)
		{
			characterDetector.logout();
			characterDetector = null;
		}
		if (personalQuotes != null)
		{
			personalQuotes.reset();
			personalQuotes = null;
		}
		offerTracker.setEvidenceDelivery(null);
		offerTracker.setSlotReader(null);
		slotReader = null;
		if (evidenceDelivery != null)
		{
			// Queued evidence stays on disk; a reply still in flight is dropped
			// and its events go out again next time.
			evidenceDelivery.shutdown();
			evidenceDelivery = null;
		}
		if (evidenceExecutor != null)
		{
			evidenceExecutor.shutdownNow();
			evidenceExecutor = null;
		}
		if (pluginSession != null)
		{
			pluginSession.shutdown();
			pluginSession = null;
		}
		if (sessionExecutor != null)
		{
			sessionExecutor.shutdownNow();
			sessionExecutor = null;
		}
		if (recommendationsPollTask != null)
		{
			recommendationsPollTask.cancel(true);
			recommendationsPollTask = null;
		}
		if (statsRedrawTask != null)
		{
			statsRedrawTask.cancel(true);
			statsRedrawTask = null;
		}
		if (taxConfigPollTask != null)
		{
			taxConfigPollTask.cancel(true);
			taxConfigPollTask = null;
		}
		keyManager.unregisterKeyListener(hotkeyListener);
		sellOfferHighlighter.unregister(eventBus);
		buyOfferHighlighter.unregister(eventBus);
		geOverviewHighlighter.unregister(eventBus);
		overlayManager.remove(shiftedOfferOverlay);
		offerTracker.unregister(eventBus);
		clientToolbar.removeNavigation(navButton);
		currentItems = Collections.emptyList();
		session.startNewSession();
		lastGeneratedAt = null;
		viewingItemId = NO_ITEM;
		viewingItemQuote = null;
		viewingItemQuoteFailure = null;
		resetClientGeState();
		currentGoldCount = 0;
		goldKnown = false;
		liveContextKnown = false;
		lastGameState = null;
		characterUnchecked = true;
		personalResumeNeeded = false;
		shownCharacter = null;
		panel = null;
	}
}
