package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.ActiveOffer;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.qualityflippingalgorithm.api.HeldBuy;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.BrowserLauncher;
import com.qualityflippingalgorithm.auth.LinkedDeviceHints;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.ServerOrigin;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.fill.ChatInput;
import com.qualityflippingalgorithm.fill.GeSearchSuggestion;
import com.qualityflippingalgorithm.fill.OfferFiller;
import com.qualityflippingalgorithm.fill.WidgetDumper;
import com.qualityflippingalgorithm.highlight.BuyOfferHighlighter;
import com.qualityflippingalgorithm.highlight.GeOverviewHighlighter;
import com.qualityflippingalgorithm.highlight.LastBuyPriceCache;
import com.qualityflippingalgorithm.highlight.QuoteCache;
import com.qualityflippingalgorithm.highlight.SellOfferHighlighter;
import com.qualityflippingalgorithm.highlight.ShiftedOfferOverlay;
import com.qualityflippingalgorithm.history.ChatboxPriceHistory;
import com.qualityflippingalgorithm.history.PriceHistoryOverlay;
import com.qualityflippingalgorithm.offers.EvidenceDelivery;
import com.qualityflippingalgorithm.offers.CapturedOffer;
import com.qualityflippingalgorithm.offers.OfferTracker;
import com.qualityflippingalgorithm.offers.SessionSlotReader;
import com.qualityflippingalgorithm.ui.AccessGuide;
import com.qualityflippingalgorithm.ui.ConnectionCard;
import com.qualityflippingalgorithm.ui.QfaPanel;
import com.qualityflippingalgorithm.ui.Holding;
import com.qualityflippingalgorithm.ui.StatsWindow;
import com.qualityflippingalgorithm.ui.TradeHorizonTier;
import com.google.gson.Gson;
import com.google.inject.Provides;
import java.awt.event.KeyEvent;
import java.io.IOException;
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
import java.util.concurrent.atomic.AtomicReference;
import java.util.function.UnaryOperator;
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
import net.runelite.api.events.FocusChanged;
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
import net.runelite.client.input.MouseManager;
import net.runelite.client.plugins.Plugin;
import net.runelite.client.plugins.PluginDescriptor;
import net.runelite.client.ui.ClientToolbar;
import net.runelite.client.ui.NavigationButton;
import net.runelite.client.ui.overlay.OverlayManager;
import net.runelite.client.util.Filepath;
import net.runelite.client.util.ImageUtil;
import net.runelite.client.util.LinkBrowser;
import okhttp3.HttpUrl;
import okhttp3.OkHttpClient;

/**
 * Coordinates Grand Exchange advice in RuneLite. Trade marks displayed scores
 * older than 30 minutes as stale, allowing several idle polls to refresh prices.
 */
@Slf4j
@PluginDescriptor(
	name = "Quality Flipping Algorithm (QFA)",
	internalName = "flip-copilot",
	description = "Grand Exchange advice for manual offers. $1 a month or 100 free recommendations a week for one character. Only suggested buys you place count. Extra characters require a paid plan.",
	tags = {"grand exchange", "flipping", "trading"}
)
public class QfaPlugin extends Plugin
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

	private static final int STALE_AFTER_SECONDS = 30 * 60;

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

	static final int NO_ITEM = -1;
	private static final int GE_SLOT_COUNT = 8;

	// The "Coins" item id, stable across the game's whole item namespace.
	// ItemContainer.count(int) sums every stack of this id in the inventory,
	// which is what currentGoldCount below (and every POST
	// /api/recommendations request's `gold` field) reports.
	private static final int COINS_ITEM_ID = 995;

	// Chatbox dialog-state varc -- same as OfferFiller/SellOfferHighlighter.
	// Any nonzero value other than the numeric-entry prompt (7, e.g. the GE
	// item-search text prompt) means the player is typing free text into
	// some other in-game box right now, so single-letter hotkeys (like the
	// default "O" for openWikiHotkey) must not fire -- see keyPressed.
	private static final int VARC_CHATBOX_STATE_INDEX = 5;
	// True only in the dev client QfaPluginTest launches, which sets
	// this property; a released plugin never has it, so the F9 widget dump
	// below is unreachable for end users.
	private static final boolean DEV_BUILD = Boolean.getBoolean("qfa.devBuild");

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
	private Gson gson;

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
	private ChatboxPriceHistory priceHistory;

	@Inject
	private PriceHistoryOverlay priceHistoryOverlay;

	@Inject
	private MouseManager mouseManager;

	@Inject
	private GeSearchSuggestion geSearchSuggestion;

	@Inject
	private OfferTracker offerTracker;

	@Inject
	private EventBus eventBus;

	@Inject
	private ScheduledExecutorService executor;

	@Inject
	private KeyManager keyManager;

	@Inject
	private QfaConfig config;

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
	private Filepath evidenceRoot;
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
	// A website page opened from this window since the Character was last
	// asked about: the operator may have changed its link or access there.
	// EDT-only.
	private boolean websiteVisited;
	private long websiteVisitGeneration;
	private SessionSlotReader slotReader;
	// The login, its reads and its Character check, published as one value.
	// Transitions are pure, so a writer on the client thread and one on the
	// EDT both update through updateAndGet. A login or a newly connected
	// identity is unchecked until the client thread has run recordIfInGame
	// for the Character detection named; until then no personal request goes
	// out, since nothing yet says which Character's Portfolio it would reach.
	private final AtomicReference<GameSession> gameSession = new AtomicReference<>(GameSession.initial());
	// The pinned item whose Quote is being fetched because it dropped out of
	// the newest answer; NO_ITEM once it is back in one or the pin moved.
	private int personalPinQuoteItem = NO_ITEM;

	// What the Sidebar's recommendations currently belong to:
	// "origin|account|device" while an Account is bound, null when nothing is.
	// A different value drops the showing session (another Account's numbers
	// must never stay on screen). EDT-only.
	private String shownBinding;
	private boolean shownFirstSessionView;
	private SessionView.Phase sessionPhase = SessionView.Phase.DISCONNECTED;
	// Serializes the Offer Tracker's binding with the session's check.
	private final Object characterCheckLock = new Object();
	private long pendingCharacterRetry = -1;
	// Remember the Character even while its recording opens or the game's
	// membership signal is being checked again. EDT-only.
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
	/**
	 * Which advice the Character may be shown, at the revision of the newest
	 * accepted access answer. The Sidebar renders from it and
	 * {@link PersonalQuotes} serves only Quotes of its kind, so both change
	 * together. Written on the EDT; read by {@link PersonalQuotes} from the
	 * client thread too.
	 */
	private volatile AdviceMode adviceMode = AdviceMode.initial();

	private QfaPanel panel;
	private NavigationButton navButton;
	private ScheduledFuture<?> recommendationsPollTask;
	private ScheduledFuture<?> statsRedrawTask;
	private final AtomicBoolean statsRedrawQueued = new AtomicBoolean();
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
	// Guarded by taxConfigLock; taxConfigCache mirrors its rules.
	private TaxRules taxRules = TaxRules.INITIAL;
	private volatile StatsWindow statsWindow = StatsWindow.W1;

	// The round trip every request is priced under, in minutes. Written on
	// the EDT (the picker, and startUp's restore of the saved pick) and read
	// by fetchRecommendations and the two quote fetches; volatile for the
	// same one-writer-many-readers reason as statsWindow above. QuoteCache
	// reads the same value through `config` instead, which is why the picker
	// writes config BEFORE anything re-fetches.
	private volatile TradeHorizonTier tradeHorizonTier = TradeHorizonTier.M480;
	private volatile long sessionStartMs;

	// Previous GameState distinguishes a new login from a resumed game context
	// so the Stats session range survives a hop or connection loss. Client thread only.
	private GameState lastGameState;

	// The EDT publishes server order for both comparison and setup. The
	// client thread reads the same list when supplying a prompt value.
	private volatile List<ShortlistItem> currentItems = Collections.emptyList();

	private volatile ShortlistDisplay shortlist = ShortlistDisplay.PENDING;

	// The plugin's own skip set and pinned candidate. EDT-only, like
	// currentItems above -- see RecommendationSession's own class doc
	// comment for the full threading rule.
	private final RecommendationSession session = new RecommendationSession();

	// The latest buy list and the figures on screen can have different
	// score times, for example after a pin drops or an offer opens.
	@Nullable
	private volatile Double shortlistScoreTime;
	private Clock priceClock = Clock.systemUTC();
	@Nullable
	private volatile Double displayedScoreTime;

	// Written only from the client thread (GameTick always fires there), but
	// read from the EDT too: renderCurrentCandidate() (below) checks it on
	// every recommendations response so a response landing while a "Set up
	// offer" screen is open doesn't clobber the "Viewing" display back to
	// the recommendations view -- a sell offer typed by hand routinely stays
	// open longer than it takes for the next response to land, which is
	// what made this visible. volatile makes the client thread's writes
	// visible to that EDT reader. Distinct from session's pin/currentItems:
	// opening an offer screen must never move the pin, it only changes what
	// the sidebar displays and which item's numbers the Suggestion line shows.
	private volatile GeContext geContext = GeContext.OVERVIEW;

	// On-demand Quote for geContext.itemId when the open offer screen's item
	// ISN'T one of the current shortlist candidates (e.g. birdhouse loot the
	// operator is offloading), so the sidebar and the prompt labels can still
	// show a price for it. Tagged with the item, horizon and context
	// generation it was asked under (currentViewingKey); a lookup commits only
	// under the key still open, and readers ask for the current key, so a
	// reply pending across a horizon, item or context change is never shown.
	// Closed whenever geContext.itemId changes or the showing session drops.
	// Written from the client thread and the EDT, read from both.
	private final AtomicReference<ViewingQuote> viewingQuote = new AtomicReference<>(ViewingQuote.CLOSED);
	// Moves on with every closeViewingQuote, so a lookup asked before a reset
	// (tier, binding, exhaustion, deactivation) cannot commit after it.
	private final AtomicLong viewingGeneration = new AtomicLong();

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
	// safely, same cross-thread discipline as geContext.itemId.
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
	// Partial fills update the Sidebar independently of the request snapshot.
	private volatile List<CapturedOffer> occupiedSlots = List.of();
	// Serializes publication, cache invalidation and request capture across client/UI threads.
	private final Object personalContextLock = new Object();
	// Advances whenever the active Offer snapshot, free Slots or accepted
	// shared history change, so Quotes and Recommendations asked earlier are
	// stale (see invalidatePersonalContext).
	private final AtomicLong personalContextRevision = new AtomicLong();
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
	// 0 until the first inventory read lands; until then the game session's
	// goldKnown is false and an authenticated poll never sends a guess for
	// gold (see fetchPersonalRecommendations).
	// Client-thread-only write (onItemContainerChanged), volatile so
	// fetchRecommendations (confined to the EDT -- see its own doc comment)
	// can read it safely.
	private volatile long currentGoldCount;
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
			if (isNonNumericPromptOpen() || isTypingInChat())
			{
				// Some other in-game text box (e.g. the Item Search
				// screen) currently has keyboard focus -- none of our
				// remaining hotkeys should fire while the player is just
				// typing a name into it.
				return;
			}
			if (config.skipHotkey().matches(e))
			{
				skip();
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
	 * isNonNumericPromptOpen() cannot see it. See ChatInput for why the first
	 * keystroke of a line still gets through.
	 */
	private boolean isTypingInChat()
	{
		return typingInChat;
	}

	@Subscribe
	public void onClientTick(ClientTick event)
	{
		priceHistoryOverlay.checkSelection();
		typingInChat = client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == 0 && ChatInput.hasTypedText(client);
	}

	@Provides
	QfaConfig provideConfig(ConfigManager configManager)
	{
		return configManager.getConfig(QfaConfig.class);
	}

	private void initializeSidebar()
	{
		// RuneLite stores an enum by name and falls back to the interface's
		// default when the stored name no longer resolves, so a range dropped
		// in a later build cannot break startup. The null check is only for
		// the case where that fallback itself is bypassed.
		StatsWindow saved = config.statsWindow();
		statsWindow = saved != null ? saved : StatsWindow.W1;
		// Same fallback rule as the stats range above: a tier dropped in a
		// later build resolves back to the interface default rather than
		// breaking startup.
		TradeHorizonTier savedTier = config.tradeHorizonTier();
		tradeHorizonTier = savedTier != null ? savedTier : TradeHorizonTier.M480;
		panel = new QfaPanel(this::skip, this::refresh, this::selectStatsWindow,
			this::selectTradeHorizonTier, this::onPanelOpened, itemManager, taxConfigCache, offerTracker::heldBuyPrice);
		panel.setSkipHotkey(hotkeyLabel(config.skipHotkey()));
		panel.setStatsRange(statsWindow);
		panel.setTier(tradeHorizonTier);
	}

	@Override
	protected void startUp() throws IOException
	{
		Filepath directory = getPluginDirectory();
		evidenceRoot = directory.joinSegment("offers");
		sessionStartMs = System.currentTimeMillis();
		initializeSidebar();
		offerTracker.configureAuthenticated(evidenceRoot);
		startPluginSession(directory.joinSegment("connections"));
		clientThread.invokeLater(this::readCurrentInventory);
		// Enabled mid-game: no login transition follows, so this is the login.
		clientThread.invokeLater(this::armCurrentGameSession);

		navButton = NavigationButton.builder()
			.tooltip("Quality Flipping Algorithm (QFA)")
			.icon(ImageUtil.loadImageResource(getClass(), "icon.png"))
			.priority(5)
			.panel(panel)
			.build();

		clientToolbar.addNavigation(navButton);
		sellOfferHighlighter.register(eventBus);
		buyOfferHighlighter.register(eventBus);
		geOverviewHighlighter.register(eventBus);
		overlayManager.add(shiftedOfferOverlay);
		priceHistoryOverlay.start(mouseManager);
		overlayManager.add(priceHistoryOverlay);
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
			gameSession.updateAndGet(GameSession::startedInGame);
		}
	}

	/** A shutdown view may reach the EDT after the next startup installs a new Sidebar. */
	PluginSession.Listener sessionListener()
	{
		QfaPanel owner = panel;
		return view -> {
			if (owner != null && panel == owner)
			{
				onSessionView(view);
			}
		};
	}

	/**
	 * Builds the Plugin session on its own background thread and applies the
	 * server-address setting. Browser, HTTP and hint-file work run on that
	 * thread; the card is redrawn on the EDT.
	 */
	private void startPluginSession(Filepath connections)
	{
		sessionExecutor = Executors.newSingleThreadScheduledExecutor(task -> {
			Thread thread = new Thread(task, "qfa-session");
			thread.setDaemon(true);
			return thread;
		});
		pluginSession = new PluginSession(okHttpClient, sessionExecutor, SwingUtilities::invokeLater,
			new LinkedDeviceHints(LinkedDeviceHints.configStorage(configManager, QfaConfig.GROUP)),
			connections, "RuneLite", sessionListener());
		shownBinding = null;
		shownFirstSessionView = false;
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
				QfaPlugin.this.openRemedy(session, remedy);
			}

			@Override
			public void refreshCharacter()
			{
				QfaPlugin.this.refreshCharacter();
			}
		});
	}

	/**
	 * RuneLite regained focus, as when the operator returns from the Browser.
	 * The game never learns of a website confirmation, assignment or payment,
	 * and detection answers each login once, so without this the card kept
	 * the old answer until the next login or a restart (#363).
	 */
	@Subscribe
	public void onFocusChanged(FocusChanged event)
	{
		if (event.isFocused())
		{
			SwingUtilities.invokeLater(this::refreshOnReturn);
		}
	}

	/**
	 * Asks again for the logged-in Character when a website page was opened
	 * from here, or the card still waits on a website change (confirmation,
	 * or an inactive Character's assignment), which may have been made from
	 * another Browser. A usable Character is not asked on every focus. EDT-only.
	 */
	private void refreshOnReturn()
	{
		CharacterDetection detection = shownDetection;
		CharacterAccess access = currentAccess;
		boolean waiting = detection != null && (CharacterDetection.CONFIRMATION_NEEDED.equals(detection.outcome())
			|| access != null && access.inactive());
		if (websiteVisited || waiting)
		{
			refreshCharacter();
		}
	}

	/** Asks the server again for the logged-in Character's link and access. EDT-only. */
	private void refreshCharacter()
	{
		if (characterDetector != null)
		{
			long visit = websiteVisitGeneration;
			characterDetector.refresh(() -> {
				if (websiteVisitGeneration == visit)
				{
					websiteVisited = false;
				}
			});
		}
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
				if (e instanceof TransportException
					&& ((TransportException) e).kind() == TransportException.Kind.AUTHENTICATION)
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
			websiteVisited = true;
			websiteVisitGeneration++;
		}
		catch (RuntimeException e)
		{
			log.warn("could not open the website: {}", e.getClass().getSimpleName());
		}
	}

	/**
	 * Delivers the connected Account's Offer evidence for each Character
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
			Thread thread = new Thread(task, "qfa-evidence");
			thread.setDaemon(true);
			return thread;
		});
		evidenceDelivery = new EvidenceDelivery(apiClient, gson, pluginSession, evidenceRoot,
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
				recheckCapacity();
				adviceRefreshPending.set(true);
				onPersonalQuoteChanged();
			}
		}
		// A bearer renewal can land while this notification waits on the EDT.
		PersonalPortfolio portfolio = personalPortfolio;
		if (portfolio != null && status.acceptedChanges() && status.authorization() != null)
		{
			portfolio.evidenceAccepted(status.authorization());
		}
	}

	@Subscribe
	public void onConfigChanged(ConfigChanged event)
	{
		if (QfaConfig.GROUP.equals(event.getGroup())
			&& QfaConfig.SERVER_ORIGIN_KEY.equals(event.getKey()) && pluginSession != null)
		{
			offerTracker.configureAuthenticated(evidenceRoot);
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
					return session.generation() + gameSession.get().contextGeneration();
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
					if (!adviceMode.accepts(revision))
					{
						// A Quote can supersede access but cannot replace this shortlist.
						fetchRecommendations();
						return;
					}
					panel.clearPersonalUnreachable();
					panel.clearDecisionNotice();
					double scored = set.getScoreGeneratedAtMs() / 1000.0;
					applyAdviceMode(set.isExhausted()
						? adviceMode.exhausted(revision, set.sellGuidance(),
							set.allowance() == null ? null : set.allowance().windowEndMs(), scored)
						: adviceMode.restored(revision));
					applyAccess(set.currentAccess());
					if (set.isExhausted())
					{
						renderCurrentCandidate();
						return;
					}
					applyShortlist(set.getItems(), set.getRecommendationId(), set.getRemainingSlots(), scored);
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
					log.warn("decision refused: {}", why.kind());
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
				public void onQuoteExpired(int itemId)
				{
					if (displayedItemId() == itemId)
					{
						redrawDisplayedQuote();
					}
				}

				@Override
				public void onPriceFailed(int itemId, long revision)
				{
					AdviceMode next = adviceMode.saleFailed(itemId, revision);
					if (panel != null && next != adviceMode)
					{
						adviceMode = next;
						renderCurrentCandidate();
					}
				}

				@Override
				public void onAnswer(PersonalQuote quote, long revision)
				{
					if (panel == null)
					{
						return;
					}
					AdviceMode before = applyAdviceMode(adviceMode.quoted(revision, quote));
					if (before == adviceMode)
					{
						return;
					}
					// A late Quote may refresh one sale, never the Character's access.
					CharacterAccess access = before.accepts(revision) ? quote.currentAccess() : null;
					if (access != null)
					{
						applyAccess(access);
					}
					else
					{
						renderCurrentCandidate();
					}
					AdviceMode.Kind now = adviceMode.kind();
					if (before.kind() != now
						&& (before.kind() == AdviceMode.Kind.SELL_ONLY || now == AdviceMode.Kind.SELL_ONLY))
					{
						// Ask for the full list, including any other sales.
						fetchRecommendations();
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
				public boolean onInactive(CharacterDetection.Character character, long revision)
				{
					return applyInactiveAccess(character, revision);
				}
			}, accessRevision::incrementAndGet, () -> adviceMode, () -> gameSession.get().contextGeneration());
		quoteCache.setPersonalSource(new QuoteCache.PersonalSource()
		{
			@Override
			@Nullable
			public ItemQuote quote(int itemId, int horizonMinutes)
			{
				return personalQuote(itemId, horizonMinutes);
			}

			@Override
			public void clear()
			{
				synchronized (personalContextLock)
				{
					PersonalQuotes quotes = personalQuotes;
					if (quotes != null)
					{
						quotes.reset();
					}
				}
			}
		});
	}

	private void startCharacterDetector()
	{
		characterDetector = new CharacterDetector(apiClient, pluginSession, SwingUtilities::invokeLater,
			Scheduler.of(sessionExecutor), accessRevision::incrementAndGet, new CharacterDetector.Listener()
		{
			@Override
			public void beforeDetection(CharacterDetection detection)
			{
				if (panel != null)
				{
					retireChangedDetection(detection);
				}
			}

			@Override
			public void onUnavailable()
			{
				if (panel != null)
				{
					panel.showGameContext(ConnectionCard.Context.CHECK_FAILED);
				}
			}

			@Override
			public void onDetection(@Nullable CharacterDetection detection, @Nullable String checkedBinding, long revision)
			{
				shownDetection = detection;
				shownDetectionBinding = checkedBinding;
				if (panel != null)
				{
					panel.showCharacter(detection);
					applyDetectedAccess(detection, revision);
				}
				if (detection != null && detection.character() != null)
				{
					shownCharacter = detection.character().characterId();
					SessionSlotReader reader = slotReader;
					if (reader != null)
					{
						reader.characterDetected();
					}
					// Recording, and with it personal traffic, starts from the
					// Character detection named; the check that passes asks again.
					long check = gameSession.updateAndGet(s -> s.withResumeNeeded(true)).check();
					clientThread.invokeLater(() -> recordIfInGame(check));
				}
			}
		});
	}

	/** A delayed same-Character check may update the name but cannot roll back a newer allowance. */
	private void applyDetectedAccess(@Nullable CharacterDetection detection, long revision)
	{
		CharacterDetection.Character character = detection == null ? null : detection.character();
		if (!adviceMode.accepts(revision))
		{
			if (character != null && character.characterId().equals(shownCharacter))
			{
				panel.showAccess(currentAccess);
				return;
			}
			// A replacement or unlink retires all answers for the old Character.
			revision = accessRevision.incrementAndGet();
		}
		CharacterAccess access = character == null ? null : character.currentAccess();
		applyAdviceMode(adviceMode.detected(revision, access));
		currentAccess = null;
		applyAccess(access);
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
					if (panel != null && geContext.isSale())
					{
						renderCurrentCandidate(false);
					}
				}

				@Override
				public void onUnavailable()
				{
					renderStats();
				}

				@Override
				public void onAvailable()
				{
					renderStats();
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
		// A client read can capture the old tier just before the EDT changes
		// it. Serialize validation and dispatch with the reset, so the fetch
		// starts before the reset or never starts.
		synchronized (personalContextLock)
		{
			PersonalQuotes quotes = personalQuotes;
			LiveContext live = currentLiveContext();
			CharacterAccess access = currentAccess;
			if (quotes == null || live == null || horizonMinutes != tradeHorizonTier.minutes()
				|| (access != null && access.inactive()))
			{
				return null;
			}
			return quotes.get(itemId, horizonMinutes, live);
		}
	}

	/**
	 * False until detection has named the Character in the game and recording
	 * has opened its partition for this connection and login: no personal
	 * request goes out for the Account, whatever asks.
	 * Every Recommendation, Quote, Decision, last buy price and Flips read
	 * passes through here. Safe from any thread.
	 */
	private boolean personalAllowed()
	{
		return liveOffers != null && hasCheckedCharacter();
	}

	/** An incomplete GE read pauses requests but cannot invalidate this Character's loaded ledger. */
	private boolean hasCheckedCharacter()
	{
		return gameSession.get().adviceAllowed() && offerTracker != null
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
		if (!personalAllowed() || gameSession.get().membership() == null)
		{
			return null;
		}
		synchronized (personalContextLock)
		{
			LiveOffers live = liveOffers;
			if (live == null || !gameSession.get().goldKnown())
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
		if (geContext.itemId != NO_ITEM)
		{
			renderCurrentCandidate();
		}
	}

	/**
	 * Update the Sidebar on the EDT. Only an in-place renewal can keep a
	 * previously authorized display. A pause retains the Account identity
	 * for recovery, but ends permission to display its personal figures.
	 */
	private void onSessionView(SessionView view)
	{
		boolean wasConnected = sessionPhase == SessionView.Phase.CONNECTED;
		boolean connected = view.phase() == SessionView.Phase.CONNECTED;
		String binding = view.displayBinding();
		if (view.renewing() && !Objects.equals(binding, shownBinding))
		{
			// Renewal can begin from a paused session too.
			binding = null;
		}
		boolean changed = !Objects.equals(binding, shownBinding);
		if (changed && (binding == null || !binding.equals(shownDetectionBinding)))
		{
			shownCharacter = null;
			shownDetection = null;
			shownDetectionBinding = null;
			currentAccess = null;
		}
		panel.showSession(view);
		if (connected && changed && shownDetection == null)
		{
			panel.showGameContext(gameSession.get().state() == GameSession.State.UNSUPPORTED
				? ConnectionCard.Context.UNSUPPORTED_MODE
				: ConnectionCard.Context.IDENTIFICATION_PENDING);
		}
		else if (connected && changed)
		{
			// A verified detection may have reached the EDT ahead of the connected view.
			panel.showCharacter(shownDetection);
			panel.showAccess(currentAccess);
		}
		if (characterDetector != null)
		{
			if (view.phase() == SessionView.Phase.PAUSED)
			{
				characterDetector.paused();
			}
			else
			{
				characterDetector.sessionChanged();
			}
		}
		boolean newlyConnected;
		long check;
		synchronized (characterCheckLock)
		{
			newlyConnected = offerTracker.sessionChanged(view);
			GameSession current = gameSession.get();
			if (newlyConnected || (view.phase() != SessionView.Phase.CONNECTED && !view.renewing()))
			{
				current = gameSession.updateAndGet(GameSession::characterUnchecked);
			}
			check = current.check();
		}
		if (newlyConnected)
		{
			gameSession.updateAndGet(s -> s.withResumeNeeded(true));
			clientThread.invokeLater(() -> recordIfInGame(check));
		}
		if (view.phase() != SessionView.Phase.CONNECTED && !view.renewing())
		{
			panel.showUnresolvedEvidence(0);
		}
		sessionPhase = view.phase();
		if (connected && personal != null && personalAllowed())
		{
			personal.resumePending();
		}
		boolean first = !shownFirstSessionView;
		shownFirstSessionView = true;
		shownBinding = binding;
		if (changed)
		{
			// The matching detection can precede the connected view.
			resetShownRecommendations(shownCharacter == null ? adviceMode.newSession() : adviceMode.withoutPrices());
			resetPortfolio();
		}
		if (changed || first)
		{
			renderCurrentCandidate();
			if (changed)
			{
				showSuggestedSearchItem();
			}
		}
		if (connected && (changed || !wasConnected))
		{
			if (!changed)
			{
				// An open offer can outlast the request that triggered renewal.
				onPersonalQuoteChanged();
			}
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
		statsWindow = StatsWindow.W1;
		lastBuyPriceCache.clear();
		if (panel != null)
		{
			panel.clearPortfolioUnreachable();
		}
		renderStats();
	}

	/**
	 * Refetches the whole flip log over the Plugin session. Called at startup
	 * and when a session becomes connected; accepted Offer evidence refreshes
	 * it through {@link PersonalPortfolio#evidenceAccepted}, so there is no poll.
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
		configManager.setConfiguration(QfaConfig.GROUP, "statsWindow", window);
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
	 * The config write comes first, because QuoteCache reads the tier from
	 * config rather than from here.
	 *
	 * EDT-only, like every other write of session's state -- Swing delivers
	 * the picker's event there already.
	 */
	private void selectTradeHorizonTier(TradeHorizonTier tier)
	{
		tradeHorizonTier = tier;
		configManager.setConfiguration(QfaConfig.GROUP, "tradeHorizonTier", tier);

		resetShownRecommendations(adviceMode.withoutPrices());

		renderCurrentCandidate();
		showSuggestedSearchItem();
		fetchRecommendations();
	}

	/**
	 * Drops everything the showing session holds: the skip set and the pin, the
	 * shortlist and its run, the viewing item's quote, and QuoteCache. It also
	 * bumps the session generation and calls off every authenticated poll in
	 * flight, so a reply asked under the old tier, Account or session is dropped
	 * on arrival. Shared by a tier change and an Account change. EDT-only.
	 */
	private void resetShownRecommendations(AdviceMode next)
	{
		session.startNewSession();
		adviceMode = next;
		if (personal != null)
		{
			personal.reset();
		}
		dropHeldAdvice();
		quoteCache.clear();
		if (panel != null)
		{
			panel.clearPersonalUnreachable();
			panel.clearQuoteUnreachable();
			panel.clearDecisionNotice();
		}
	}

	/**
	 * Ledger and availability notifications for one reply can share a redraw.
	 * Read the latest range and binding on the EDT. Release the pending slot
	 * before reading so a change during the draw can request another pass.
	 */
	private void renderStats()
	{
		if (!statsRedrawQueued.compareAndSet(false, true))
		{
			return;
		}
		SwingUtilities.invokeLater(() -> {
			statsRedrawQueued.set(false);
			if (panel != null)
			{
				StatsWindow window = statsWindow;
				long nowMs = System.currentTimeMillis();
				PersonalPortfolio portfolio = personalPortfolio;
				if (portfolio == null || shownBinding == null || !hasCheckedCharacter())
				{
					panel.showStats(window, null);
					return;
				}
				// Never clear the warning a UI turn before replacing the old figures.
				PersonalPortfolio.Snapshot snapshot = portfolio.snapshot();
				if (snapshot.offline())
				{
					panel.showPortfolioUnreachable();
				}
				else
				{
					panel.clearPortfolioUnreachable();
				}
				switch (snapshot.state)
				{
					case UNAVAILABLE:
						panel.showStatsUnavailable(window);
						break;
					case PENDING:
						panel.showStats(window, null);
						break;
					case CURRENT:
					case STALE:
						panel.showLedger(window, snapshot.ledger, nowMs, sessionStartMs);
						break;
				}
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
		if (current == GameState.LOGIN_SCREEN)
		{
			retireGameContext(GameSession::loggedOut);
		}
		else if (previous == GameState.LOGGED_IN && lastGameState != GameState.LOGGED_IN)
		{
			// A hop can expose a temporary zero before the paid varp arrives.
			// A region load's LOADING is not judged a transition, so it keeps
			// live context: the membership varp only resets on login and hop.
			retireGameContext(GameSession::left);
		}
		if (current == GameState.LOGGED_IN && previous != GameState.LOGGED_IN)
		{
			log.info("Game state {} -> LOGGED_IN", previous);
		}
		if (current == GameState.LOGGED_IN && previous != GameState.LOGGED_IN
			&& gameSession.get().state() != GameSession.State.LOGGED_OUT)
		{
			gameSession.updateAndGet(GameSession::rejoined);
			clientThread.invokeLater(this::readCurrentInventory);
		}
		if (isNewLogin(previous, current))
		{
			long check;
			synchronized (characterCheckLock)
			{
				check = gameSession.updateAndGet(GameSession::login).check();
			}
			// A reconnect reaches here without the login screen: its recording
			// starts again from this login's reconciliation.
			offerTracker.characterLogout();
			recordIfInGame(check);
			clientThread.invokeLater(this::readCurrentInventory);
			sessionStartMs = System.currentTimeMillis();
			renderStats();
			SwingUtilities.invokeLater(this::handleLogin);
		}
	}

	/**
	 * Applies a transition that leaves the game context (hop, logout, mode or
	 * account change) and drops everything read or asked under the old one.
	 */
	private void retireGameContext(UnaryOperator<GameSession> transition)
	{
		GameSession next;
		synchronized (characterCheckLock)
		{
			next = gameSession.updateAndGet(transition);
		}
		boolean unsupported = next.state() == GameSession.State.UNSUPPORTED;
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
		resetClientGeState();
		offerTracker.characterLogout();
		if (characterDetector != null)
		{
			characterDetector.logout();
		}
		SwingUtilities.invokeLater(() -> {
			gameSession.updateAndGet(s -> s.withResumeNeeded(true));
			shownCharacter = null;
			shownDetection = null;
			shownDetectionBinding = null;
			currentAccess = null;
			resetShownRecommendations(adviceMode.newSession());
			resetPortfolio();
			geContext = GeContext.OVERVIEW;
			panel.showGameContext(unsupported ? ConnectionCard.Context.UNSUPPORTED_MODE
				: ConnectionCard.Context.IDENTIFICATION_PENDING);
			renderCurrentCandidate();
		});
	}

	/**
	 * True for a real login transition (login screen -> logged in), false
	 * for a world hop (LOGGED_IN -> HOPPING -> LOADING -> LOGGED_IN, whose
	 * final leg's `previous` is HOPPING, matching neither branch here).
	 * judgedState never keeps LOADING as `previous`.
	 * Static and RuneLite-Client-free on purpose so it is directly
	 * unit-testable (see QfaPluginTest) -- it only compares two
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
			if (check != gameSession.get().check())
			{
				return;
			}
			verified = apiClient.detectedCharacter() != null && offerTracker.characterVerified();
			gameSession.updateAndGet(s -> s.characterSettled(check, verified));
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
							if (check != gameSession.get().check())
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
					if (check != gameSession.get().check())
					{
						return;
					}
					resumePersonal();
					// A verified ledger can return before a complete Slot read
					// allows resumePersonal to ask for new figures.
					renderStats();
					if (personal != null)
					{
						personal.resumePending();
					}
				}
			});
		}
	}

	/** A website refresh can unlink or replace the Character without a game logout. EDT only. */
	private void retireChangedDetection(CharacterDetection detection)
	{
		String next = detection.character() == null ? null : detection.character().characterId();
		if (shownCharacter == null || shownCharacter.equals(next))
		{
			return;
		}
		// No Offer callback or delayed check may keep recording for the old
		// Character once the detector publishes the new one. Clear live Slots
		// on the client thread before the new recording replays them.
		synchronized (characterCheckLock)
		{
			gameSession.updateAndGet(GameSession::characterUnchecked);
			apiClient.clearDetectedCharacter();
			offerTracker.retireCharacter();
		}
		clientThread.invokeLater(offerTracker::clearLiveSlots);
		resetCharacterDisplay();
	}

	private void resetCharacterDisplay()
	{
		shownCharacter = null;
		gameSession.updateAndGet(s -> s.withResumeNeeded(true));
		invalidatePersonalContext();
		resetShownRecommendations(adviceMode.newSession());
		resetPortfolio();
		showSuggestedSearchItem();
		renderStaleness();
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
			resetCharacterDisplay();
		}
		shownCharacter = character;
		if (shownDetection == null && panel != null)
		{
			panel.showGameContext(ConnectionCard.Context.RESOLVED);
		}
		renderCurrentCandidate();
		if (!gameSession.getAndUpdate(s -> s.withResumeNeeded(false)).resumeNeeded())
		{
			return;
		}
		fetchRecommendations();
		fetchFlipStats();
	}

	/**
	 * Client thread, after a login, a newly connected identity or a detection.
	 * While the game is in and detection has named its Character, recording
	 * starts into that Character's partition; before detection, or for a
	 * Character the website has not linked, nothing is recorded. Reads the
	 * client, not lastGameState, which is null when the plugin started after
	 * login. An asynchronous open settles the check on the client thread before
	 * personal requests go out for the Character.
	 */
	private void recordIfInGame(long check)
	{
		synchronized (characterCheckLock)
		{
			if (check != gameSession.get().check())
			{
				return;
			}
			DetectedCharacter detected = apiClient.detectedCharacter();
			if (gameSession.get().isValidated() && client.getGameState() == GameState.LOGGED_IN
				&& !offerTracker.isRecording() && detected != null)
			{
				log.info("Character detected in the game; starting Offer recording");
				offerTracker.connectedInGame(detected, () -> settleCharacter(check));
				return;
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
		GameSession s = gameSession.updateAndGet(GameSession::detectionDue);
		String membership = s.membership();
		if (!s.detectionPending() || !s.isValidated() || client.getGameState() != GameState.LOGGED_IN)
		{
			return;
		}
		Player player = client.getLocalPlayer();
		String name = player == null ? null : player.getName();
		if (name == null && gameSession.updateAndGet(GameSession::nameWaited).detectionTicks()
			< CHARACTER_NAME_WAIT_TICKS)
		{
			return;
		}
		EnumSet<WorldType> worldTypes = client.getWorldType();
		CharacterDetector detector = characterDetector;
		if (worldTypes == null || detector == null || membership == null)
		{
			return;
		}
		CharacterDetectionRequest request = characterDetection(RuneScapeProfileType.getCurrent(client), worldTypes,
			client.getAccountHash(), name, membership);
		gameSession.updateAndGet(next -> next.detected(request == null ? null : membership));
		if (request != null)
		{
			detector.observe(request);
		}
	}

	private void settleMembershipSignal()
	{
		int days = client.getGameState() == GameState.LOGGED_IN ? client.getVarpValue(VarPlayer.MEMBERSHIP_DAYS) : -1;
		synchronized (characterCheckLock)
		{
			GameSession previous = gameSession.getAndUpdate(s -> s.membershipRead(days));
			if (!previous.isValidated() || Objects.equals(previous.membership(), gameSession.get().membership()))
			{
				return;
			}
		}
		// The Decision still belongs to this login. Its old allocation cannot
		// supply current prices for either the shortlist or an open offer.
		SwingUtilities.invokeLater(this::recheckCapacity);
		// The gate is closed until the same login reports its new membership.
		// Enter the detector outside characterCheckLock. A detection callback
		// holds its own lock while it retires a replaced Character.
		if (characterDetector != null)
		{
			characterDetector.logout();
		}
		else
		{
			apiClient.clearDetectedCharacter();
		}
		invalidatePersonalContext();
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
		adviceMode = adviceMode.newSession();
		clearShortlist();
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
	 * back and let A's reply replace B's rules. Each send is one
	 * {@link TaxRules.Request}, so overlapping polls of one origin cannot roll
	 * the rules back either.
	 */
	private void fetchTaxConfig(Supplier<String> originSource)
	{
		final String origin;
		final TaxRules.Request request;
		synchronized (taxConfigLock)
		{
			String rawOrigin = originSource.get();
			origin = rawOrigin == null ? "" : rawOrigin.trim();
			taxRules = taxRules.forOrigin(origin);
			if (!origin.isEmpty())
			{
				taxRules = taxRules.send();
			}
			request = taxRules.lastRequest();
			taxConfigCache.set(taxRules.config());
		}
		FlipApiClient.TaxConfigCallback callback = new FlipApiClient.TaxConfigCallback()
		{
			@Override
			public void onSuccess(TaxConfig taxConfig)
			{
				synchronized (taxConfigLock)
				{
					taxRules = taxRules.succeeded(request, taxConfig);
					taxConfigCache.set(taxRules.config());
				}
			}

			@Override
			public void onFailure(IOException e)
			{
				// Keeps the last good rules. No panel feedback here -- the
				// recommendations fetch (also started at startup) reports
				// "server unreachable" on its own cadence, so a second copy
				// of that message would just be redundant.
				synchronized (taxConfigLock)
				{
					taxRules = taxRules.failed(request);
				}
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
		LiveContext live = currentLiveContext();
		if (personal == null || live == null)
		{
			return;
		}
		personal.poll(live, session.skipIds());
	}

	private void clearShortlist()
	{
		currentItems = Collections.emptyList();
		shortlist = ShortlistDisplay.PENDING;
		shortlistScoreTime = null;
		displayedScoreTime = null;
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
		shortlistScoreTime = generatedAt;

		RecommendationSession.Outcome outcome = session.applyResponse(items, sourceId);
		shortlist = shortlist.answered(session.pin(), remainingSlots, generatedAt);
		if (outcome != RecommendationSession.Outcome.DROPPED)
		{
			personalPinQuoteItem = NO_ITEM;
		}
		if (outcome == RecommendationSession.Outcome.DROPPED)
		{
			// Never remove the card. Its last known numbers stay
			// on screen (a dropped Pin keeps its listed item) while a
			// fresh, on-demand quote is fetched for a reason -- POST /api/recommendations only ever returns allocated
			// items, so it can't itself say why one stopped qualifying.
			applyPersonalPinQuote(session.pinnedItemId());
		}

		renderCurrentCandidate();
		showSuggestedSearchItem();
		if (outcome == RecommendationSession.Outcome.UPDATED_IN_PLACE)
		{
			panel.flashUpdated();
		}
	}

	/**
	 * An accepted Recommendation or Quote states whether the Free
	 * allowance is spent. Becoming sell-only drops every
	 * piece of buy advice the plugin holds -- the pin, the shortlist and its
	 * search suggestion, the Viewing item's Quote -- and the session generation
	 * moves on, so no reply asked before it can bring one back. Every cached or
	 * in-flight Quote asked under the other kind stops serving the highlighters
	 * with the same change. Recording and evidence delivery are untouched.
	 * Returns the mode before. EDT-only.
	 */
	private AdviceMode applyAdviceMode(AdviceMode next)
	{
		AdviceMode before = adviceMode;
		adviceMode = next;
		if (adviceMode.kind() == AdviceMode.Kind.SELL_ONLY && before.kind() != AdviceMode.Kind.SELL_ONLY)
		{
			session.exhaust();
			dropHeldAdvice();
		}
		return before;
	}

	/** Drops the shortlist, its search suggestion and the Viewing item's Quote. EDT-only. */
	private void dropHeldAdvice()
	{
		if (geSearchSuggestion != null)
		{
			geSearchSuggestion.clear();
		}
		if (offerFiller != null)
		{
			clientThread.invokeLater(offerFiller::clearSuggestion);
		}
		clearShortlist();
		closeViewingQuote();
		personalPinQuoteItem = NO_ITEM;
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
		if (next != null && next.inactive())
		{
			adviceMode = adviceMode.deactivated();
			if (!wasInactive)
			{
				session.deactivate();
				dropHeldAdvice();
				if (personalQuotes != null)
				{
					personalQuotes.reset();
				}
			}
		}
		else
		{
			adviceMode = adviceMode.reactivated();
		}
		renderCurrentCandidate();
	}

	/** An older refusal drops advice, then asks again because a newer flight may be invalidated by deactivation. */
	private boolean applyInactiveAccess(CharacterDetection.Character character, long revision)
	{
		if (panel == null || !adviceMode.accepts(revision))
		{
			return false;
		}
		boolean newerRequestIssued = revision < accessRevision.get();
		adviceMode = adviceMode.superseded(revision);
		applyAccess(character.currentAccess());
		if (newerRequestIssued)
		{
			fetchRecommendations();
		}
		return true;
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
		}
		shortlist = shortlist.checked(session.pin(), quote != null, lastQuoteFailure(itemId));
		renderCurrentCandidate();
	}

	/**
	 * "The operator opens the panel" -- fired by QfaPanel.onActivate.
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
			showSuggestedSearchItem();
			panel.setSkipTarget(null);
			fetchRecommendations();
		});
	}

	/** Reprice after a membership change or crossing the last free Slot. Keep the Decision pin. */
	private void recheckCapacity()
	{
		currentItems = Collections.emptyList();
		shortlist = shortlist.checkingCapacity();
		showSuggestedSearchItem();
		personalPinQuoteItem = NO_ITEM;
		if (panel != null)
		{
			renderCurrentCandidate(false);
		}
	}

	/** The timer can age a price while its disclosure is open. EDT only. */
	private void renderStaleness()
	{
		panel.setScoreTime(displayedScoreTime);
		panel.setStale(isStale(displayedScoreTime, priceClock.millis()));
		if (geContext.kind == GeContext.Kind.SEARCH && isStale(shortlistScoreTime, priceClock.millis()))
		{
			showSuggestedSearchItem();
		}
	}

	/**
	 * True once the displayed score_generated_at_ms is more than
	 * STALE_AFTER_SECONDS old. Static and Swing-free so it is directly
	 * unit-testable (see QfaPluginTest).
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
		if (geContext.isSale() || skipTarget(visibleShortlist()) == null)
		{
			// The shortcut shares the button's target. Refresh may have left only reference prices.
			return;
		}
		RecommendationSession.PendingDecision pending = session.pendingDecision();
		session.skip();
		showSuggestedSearchItem();
		retireDisplayedBuy();
		reportDecision(pending, "skip");
		fetchRecommendations();
	}

	private void retireDisplayedBuy()
	{
		if (shortlist.buy != null)
		{
			shortlist = ShortlistDisplay.PENDING;
			panel.setSkipTarget(null);
			if (geContext.itemId == NO_ITEM)
			{
				renderCurrentCandidate();
			}
		}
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
			log.warn("decision not sent: invalid input");
		}
	}

	/**
	 * Repaints the Item Search screen's search-suggestion row with the
	 * pinned candidate -- a no-op (via GeSearchSuggestion's own check) if
	 * that screen isn't open right now. Reads session.pin() directly
	 * rather than hopping to the EDT: safe from either thread, since the pin
	 * is one immutable value behind a `volatile` with a single (EDT) writer
	 * -- see RecommendationSession's class comment.
	 */
	private void showSuggestedSearchItem()
	{
		if (geSearchSuggestion == null)
		{
			return;
		}
		RecommendationSession.Pin pinned = session.pin();
		if (pinned != null && pinned.stage == RecommendationSession.Pin.Stage.LISTED
			&& personalAllowed() && visibleShortlist().buy == pinned && currentItems.contains(pinned.item)
			&& !isStale(shortlistScoreTime, priceClock.millis()))
		{
			geSearchSuggestion.show(pinned.item);
		}
		else
		{
			geSearchSuggestion.clear();
		}
	}

	/**
	 * Clears the previous numeric Suggestion line on a prompt transition.
	 * When Item Search opens, repaints its search-suggestion row with the pinned
	 * candidate so it shows our recommendation instead of whatever the
	 * player last actually searched for. Fires on the client thread, same
	 * as onGameTick, so reading session.pin() directly here is safe
	 * for the same reason (see RecommendationSession's class comment).
	 */
	@Subscribe
	public void onVarClientIntChanged(VarClientIntChanged event)
	{
		if (event.getIndex() != VARC_CHATBOX_STATE_INDEX)
		{
			return;
		}
		offerFiller.clearSuggestion();
		if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT)
		{
			showSuggestedSearchItem();
		}
		else
		{
			geSearchSuggestion.clear();
		}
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
	 * Each tick refreshes the Suggestion line for an open numeric prompt.
	 * Clear it when the screen, prompt or pricing is unavailable.
	 */
	@Subscribe
	public void onGameTick(GameTick event)
	{
		settleMembershipSignal();
		if (!gameSession.get().goldKnown())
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
		boolean wasKnown = gameSession.getAndUpdate(s -> s.withLiveContextKnown(contextKnown)).liveContextKnown();
		if (contextKnown && !wasKnown)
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

		if (repaintSearchSuggestionNextTick)
		{
			repaintSearchSuggestionNextTick = false;
			if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT)
			{
				showSuggestedSearchItem();
			}
		}

		// Public Wiki history, independent of the session and access state above.
		priceHistory.update();

		Widget offerContainer = OfferSetup.visible(client);

		OfferStatus status = OfferStatus.read(client);

		if (status != null)
		{
			offerFiller.clearSuggestion();
			trackViewingItem(status.itemId);
			return;
		}
		if (client.getVarcIntValue(VARC_CHATBOX_STATE_INDEX) == VARC_CHATBOX_STATE_ITEM_SEARCH_PROMPT)
		{
			offerFiller.clearSuggestion();
			trackScreen(GeContext.SEARCH);
			return;
		}
		if (offerContainer == null || !OfferSetup.hasOfferType(offerContainer))
		{
			offerFiller.clearSuggestion();
			trackScreen(GeContext.OVERVIEW);
			return;
		}

		GeContext screen = GeContext.setup(OfferSetup.item(client),
			"Sell offer".equals(offerContainer.getChild(20).getText()), offerFiller.prompt());
		trackScreen(screen);
		long generation = session.generation();
		if (!offerFiller.labelCurrent(screen.prompt, screen.isSale(), () ->
			screen.sameScreen(geContext) && generation == session.generation() ? promptValue(screen) : 0))
		{
			offerFiller.clearSuggestion();
		}
	}

	private int promptValue(GeContext screen)
	{
		ViewingPricing prices = resolveViewingPricing();
		if (prices == null)
		{
			return 0;
		}
		return screen.prompt == GeContext.Prompt.QUANTITY ? prices.qty : screen.isSale() ? prices.sell : prices.buy;
	}

	/** The status screen reads the selected Slot, never the setup varp. */
	private void trackViewingItem(int screenItemId)
	{
		trackScreen(GeContext.status(screenItemId));
	}

	private void trackScreen(GeContext next)
	{
		GeContext previous = geContext;
		if (previous.sameScreen(next))
		{
			return;
		}
		geContext = next;
		if (next.kind == GeContext.Kind.SEARCH)
		{
			showSuggestedSearchItem();
		}
		int itemId = next.itemId;
		if (previous.itemId != itemId)
		{
			closeViewingQuote();
		}
		SwingUtilities.invokeLater(() -> {
			if (panel != null && next == geContext)
			{
				if (next == GeContext.SEARCH)
				{
					panel.collapseDetails();
				}
				renderCurrentCandidate();
			}
		});
		if (itemId != previous.itemId && itemId != NO_ITEM && findCandidateByItemId(itemId) == null)
		{
			// Not one of the current shortlist candidates -- fetch an
			// on-demand quote so the sidebar/prompt suggestion can still
			// show a price for it (see viewingQuote's field comment).
			fetchViewingItemQuote(itemId);
		}
	}

	/**
	 * Refreshes everything fetchRecommendations reads from the game client's
	 * Grand Exchange offers. Client-thread-only (reads Client).
	 */
	private void refreshClientGeState()
	{
		if (client.getGameState() == GameState.LOGGED_IN && gameSession.get().state() != GameSession.State.LOGGED_OUT)
		{
			EnumSet<WorldType> worlds = client.getWorldType();
			if (worlds != null && isUnsupportedMode(RuneScapeProfileType.getCurrent(client), worlds))
			{
				if (gameSession.get().state() != GameSession.State.UNSUPPORTED)
				{
					retireGameContext(GameSession::enteredUnsupportedMode);
				}
				return;
			}
			if (gameSession.get().state() == GameSession.State.UNSUPPORTED)
			{
				gameSession.updateAndGet(GameSession::leftUnsupportedMode);
				offerTracker.clearLiveSlots();
			}
			long hash = client.getAccountHash();
			if (gameSession.get().switchesAccount(hash))
			{
				retireGameContext(s -> s.accountSwitched(hash));
			}
			else
			{
				gameSession.updateAndGet(s -> s.accountRead(hash));
			}
		}
		boolean newlyValidated = false;
		synchronized (personalContextLock)
		{
			Integer before = clientFreeSlots;
			standingBuyItemIds = collectStandingBuyItemIds();
			GrandExchangeOffer[] offers = client.getGrandExchangeOffers();
			String membership = gameSession.get().membership();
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
			List<CapturedOffer> rows = liveOffers == null || offerTracker == null
				? List.of() : offerTracker.occupiedSlots(usable);
			if (!rows.equals(occupiedSlots))
			{
				occupiedSlots = rows;
				SwingUtilities.invokeLater(() -> {
					if (panel != null)
					{
						renderOccupiedSlots();
					}
				});
			}
			if (previous != null && !previous.equals(liveOffers))
			{
				// An Offer was placed, finished, cancelled or collected. A
				// partial fill changes neither the snapshot nor what advice
				// says, so it waits for its evidence like any observation.
				invalidatePersonalContext();
				adviceRefreshPending.set(true);
				SwingUtilities.invokeLater(this::redrawDisplayedQuote);
			}
			if (clientFreeSlots != null && (before == null || (before == 0) != (clientFreeSlots == 0)))
			{
				// A complete read can reveal a full GE even if the last read was missing a Slot.
				SwingUtilities.invokeLater(this::recheckCapacity);
				adviceRefreshPending.set(true);
			}
			if (client.getGameState() == GameState.LOGGED_IN && worlds != null)
			{
				GameSession unvalidated = gameSession.getAndUpdate(GameSession::validate);
				newlyValidated = !unvalidated.isValidated() && unvalidated.validate().isValidated();
			}
		}
		if (newlyValidated && apiClient.detectedCharacter() != null && offerTracker != null
			&& !offerTracker.characterVerified())
		{
			long check = gameSession.get().check();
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
			occupiedSlots = List.of();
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
		ViewingQuote.Key key = currentViewingKey();
		if (key == null || key.itemId() != itemId)
		{
			return;
		}
		viewingQuote.updateAndGet(v -> key.equals(currentViewingKey()) ? v.open(key) : v);
		ItemQuote quote = personalQuote(itemId, key.horizonMinutes());
		PersonalQuotes quotes = personalQuotes;
		PersonalQuotes.Failure failure = quote == null && quotes != null
			? quotes.failure(itemId, key.horizonMinutes()) : null;
		viewingQuote.updateAndGet(v -> key.equals(currentViewingKey()) ? v.publish(key, quote, failure) : v);
	}

	/**
	 * What a Viewing item lookup is asked under right now: the item, the trade
	 * horizon, spendable gold and the context generation that drops replies asked before a
	 * reset, a game-context change or a personal context revision. Null when no item is viewed. Safe
	 * from the client thread and the EDT.
	 */
	@Nullable
	private ViewingQuote.Key currentViewingKey()
	{
		int itemId = geContext.itemId;
		if (itemId == NO_ITEM)
		{
			return null;
		}
		return new ViewingQuote.Key(itemId, tradeHorizonTier.minutes(),
			viewingGeneration.get() + gameSession.get().contextGeneration() + personalContextRevision.get(),
			currentGoldCount);
	}

	/** Drops the Viewing item's Quote and every lookup still out for it. Safe from any thread. */
	private void closeViewingQuote()
	{
		viewingGeneration.incrementAndGet();
		viewingQuote.set(ViewingQuote.CLOSED);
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
	 * Resolves the open offer's numbers from the matched shortlist candidate
	 * or a viable Quote for the Viewing item. Client-thread-only.
	 */
	@Nullable
	private ViewingPricing resolveViewingPricing()
	{
		GeContext screen = geContext;
		AdviceMode advice = adviceMode;
		if (screen.itemId <= 0 || advice.kind() == AdviceMode.Kind.INACTIVE || pluginSession != null && !personalAllowed())
		{
			return null;
		}
		if (advice.kind() == AdviceMode.Kind.SELL_ONLY)
		{
			if (!screen.isSale() || advice.unverifiedSale(screen.itemId) || isStale(advice.oldestSaleScore(), priceClock.millis()))
			{
				return null;
			}
			for (SellGuidance sale : advice.guidance())
			{
				if (sale.itemId() == screen.itemId && sale.units() > 0 && sale.sell() != null)
				{
					return new ViewingPricing(0, sale.sell(), saleQuantity(screen.itemId, sale.units()));
				}
			}
			return null;
		}
		ShortlistItem matched = findCandidateByItemId(screen.itemId);
		if (matched != null && !isStale(shortlistScoreTime, priceClock.millis()))
		{
			return new ViewingPricing(matched.getBuy(), matched.getSell(),
				screen.isSale() ? saleQuantity(screen.itemId, Long.MAX_VALUE) : matched.getQty());
		}
		ViewingQuote view = viewingQuote.get();
		ItemQuote quote = view.quoteFor(currentViewingKey());
		if (view.phase() == ViewingQuote.Phase.READY && quote != null && quote.hasQuote()
			&& (personalQuotes == null || currentQuote(quote)) && !isStale(quote.scoredAt(), priceClock.millis())
			&& (screen.isSale() || quote.getQty() > 0))
		{
			return new ViewingPricing(quote.getBuy(), quote.getSell(),
				screen.isSale() ? saleQuantity(screen.itemId, Long.MAX_VALUE) : quote.getQty());
		}
		return null;
	}

	/** No buy allocation may supply the quantity of a sale. */
	private int saleQuantity(int id, long available)
	{
		PersonalPortfolio portfolio = personalPortfolio;
		if (portfolio == null)
		{
			return 0;
		}
		PersonalPortfolio.Snapshot snapshot = portfolio.snapshot();
		if (snapshot.state != PersonalPortfolio.Snapshot.State.CURRENT)
		{
			return 0;
		}
		Long held = Holding.remaining(snapshot.ledger.heldBuys(), id);
		long units = held == null ? 0 : Math.min(available, held);
		return units > 0 && units <= Integer.MAX_VALUE ? (int) units : 0;
	}

	@Nullable
	private static String hotkeyLabel(Keybind keybind)
	{
		return Keybind.NOT_SET.equals(keybind) ? null : keybind.toString();
	}

	// Called from both the client thread (onGameTick above) and the EDT
	// (renderCurrentCandidate) -- safe from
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
		long coins = inventory.count(COINS_ITEM_ID);
		boolean changed;
		synchronized (personalContextLock)
		{
			changed = coins != currentGoldCount;
			if (changed && personalQuotes != null)
			{
				personalQuotes.balanceChanged();
			}
			currentGoldCount = coins;
		}
		boolean firstRead = !gameSession.getAndUpdate(GameSession::goldRead).goldKnown();
		// Only the first read asks: the poll that waited for it can go out.
		// A later coin change rides with the next refresh -- flipping moves
		// coins together with an Offer transition or a collection, which
		// refresh on their own, while alching or shopping must not spend the
		// request allowance. Quotes key on gold, so theirs never go stale.
		if (firstRead)
		{
			adviceRefreshPending.set(true);
		}
		else if (changed)
		{
			SwingUtilities.invokeLater(this::recheckCapacity);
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
	@Subscribe(priority = -1) // OfferTracker captures this Slot before the Sidebar reads it.
	public void onGrandExchangeOfferChanged(GrandExchangeOfferChanged event)
	{
		GrandExchangeOffer offer = event.getOffer();
		GrandExchangeOfferState state = offer.getState();
		int itemId = offer.getItemId();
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
			RecommendationSession.Pin pinned = session.pin();
			if (buyOffer && pinned != null && pinned.itemId == itemId)
			{
				RecommendationSession.PendingDecision pending = pinned.pendingDecision();
				session.accept();
				showSuggestedSearchItem();
				reportDecision(pending, "accept");
				// The pin is gone; the next card comes with the next refresh.
				adviceRefreshPending.set(true);
			}
			if (buyOffer && findCandidateByItemId(itemId) != null)
			{
				// The same allocation supplies the viewing card and the numeric
				// prompt. Neither may reuse it after the player places the buy.
				List<ShortlistItem> remaining = new ArrayList<>(currentItems);
				remaining.removeIf(item -> item.getItemId() == itemId);
				currentItems = remaining;
				renderCurrentCandidate(false);
			}
			if (buyOffer && shortlist.buy != null && shortlist.buy.itemId == itemId)
			{
				// Refresh can release the Decision pin while its prices remain visible.
				retireDisplayedBuy();
			}
		});
	}

	// Opens the sidebar's currently displayed item's OSRS Wiki price page in
	// the system's default browser via LinkBrowser -- reads geContext.itemId/
	// currentItems, so this is funneled
	// through the EDT.
	private void openWiki()
	{
		SwingUtilities.invokeLater(() -> {
			// isShowing() is false whenever the Sidebar tab isn't the one
			// currently visible (another RuneLite panel is active, or the
			// whole sidebar is collapsed) -- the hotkey must not fire then,
			// since there's no on-screen item for it to act on.
			if (!panel.isShowing() || !panel.isTradeVisible())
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
	 * screen. EDT-only, like every other read of geContext.itemId/session's
	 * state.
	 */
	private int displayedItemId()
	{
		if (adviceMode.kind() == AdviceMode.Kind.SELL_ONLY)
		{
			return NO_ITEM;
		}
		if (geContext.itemId != NO_ITEM)
		{
			return geContext.itemId;
		}
		RecommendationSession.Pin buy = visibleShortlist().buy;
		return buy == null ? NO_ITEM : buy.itemId;
	}

	private ShortlistDisplay visibleShortlist()
	{
		return shortlist.withCapacity(clientFreeSlots);
	}

	@Nullable
	private ShortlistItem skipTarget(ShortlistDisplay display)
	{
		RecommendationSession.Pin target = session.pin();
		return target != null && display.buy != null && display.buy.itemId == target.itemId && personalAllowed()
			? target.item : null;
	}

	// The single render path for the sidebar's main label -- called after
	// every event that could change what it should show (a recommendations
	// response, skip, offer screen opened/closed). Checking geContext.itemId
	// first keeps a recommendations response landing mid-"Set up offer" from
	// clobbering the "Viewing" display back to the recommendations view (see
	// the field comment on geContext.itemId above).
	private void renderCurrentCandidate()
	{
		renderCurrentCandidate(true);
	}

	/**
	 * An expired Quote or a changed balance or Offer can invalidate the price
	 * before the next poll. Redraw only Quote-backed figures, without spending
	 * another request or changing the normal refresh cadence. EDT only.
	 */
	private void redrawDisplayedQuote()
	{
		RecommendationSession.Pin buy = visibleShortlist().buy;
		boolean quoted = geContext.itemId == NO_ITEM
			? buy != null && buy.quote != null : findCandidateByItemId(geContext.itemId) == null;
		if (panel != null && quoted)
		{
			renderCurrentCandidate(false);
		}
	}

	/** Read the latest snapshot on the EDT, never a list queued for an earlier login. */
	private void renderOccupiedSlots()
	{
		boolean overview = geContext.kind == GeContext.Kind.OVERVIEW && personalAllowed() && adviceMode.kind() != AdviceMode.Kind.INACTIVE;
		panel.setOffers(overview ? occupiedSlots : List.of(), Integer.valueOf(0).equals(clientFreeSlots));
	}

	private void renderCurrentCandidate(boolean requestQuote)
	{
		renderOccupiedSlots();
		ShortlistDisplay display = visibleShortlist();
		displayedScoreTime = showCurrentAdvice(display, requestQuote);
		panel.setSkipTarget(geContext.isSale() ? null : skipTarget(display));
		GeContext screen = geContext;
		panel.setPrompt(screen.kind == GeContext.Kind.BUY && screen.prompt != GeContext.Prompt.NONE
			&& promptValue(screen) > 0 ? screen.prompt : GeContext.Prompt.NONE);
		renderStaleness();
	}

	/** Draw the current Trade state and return the score time of exactly those figures. */
	@Nullable
	private Double showCurrentAdvice(ShortlistDisplay display, boolean requestQuote)
	{
		panel.showBillingNotice(null);
		if (pluginSession != null && shownBinding == null)
		{
			panel.showNotConnected();
			return null;
		}
		if (pluginSession != null && gameSession.get().state() == GameSession.State.UNSUPPORTED)
		{
			panel.showUnsupportedMode();
			return null;
		}
		if (shownDetection != null && CharacterDetection.CONFIRMATION_NEEDED.equals(shownDetection.outcome()))
		{
			panel.showConfirmationNeeded();
			return null;
		}
		CharacterAccess access = currentAccess;
		if (access != null && access.inactive())
		{
			panel.showAccessGuide(AccessGuide.inactive(access));
			return null;
		}
		if (access == null && shownDetection != null && CharacterDetection.INACTIVE.equals(shownDetection.outcome()))
		{
			panel.showInactiveCharacter();
			return null;
		}
		if (pluginSession != null && !personalAllowed())
		{
			panel.showIdentificationPending();
			return null;
		}
		AdviceMode advice = adviceMode;
		boolean sellOnly = advice.kind() == AdviceMode.Kind.SELL_ONLY;
		List<SellGuidance> sales = sellOnly ? advice.guidance() : Collections.emptyList();
		GeContext screen = geContext;
		if (screen.isSale())
		{
			panel.showBillingNotice(access == null ? null : AccessGuide.notice(access));
			return showSale(screen, advice, requestQuote);
		}
		if (sellOnly && sales.isEmpty())
		{
			// The upgrade card says what the billing notice would.
			panel.showAccessGuide(AccessGuide.exhausted(advice.resetAtMs(), access == null ? null : access.notice()));
			return null;
		}
		panel.showBillingNotice(access == null ? null : AccessGuide.notice(access));
		if (sellOnly)
		{
			panel.showSellGuidance(sales, advice::unverifiedSale);
			return advice.oldestSaleScore();
		}
		if (screen.itemId != NO_ITEM)
		{
			ShortlistItem matched = findCandidateByItemId(screen.itemId);
			if (matched == null && requestQuote)
			{
				refreshPersonalViewingQuote(screen.itemId);
			}
			ViewingQuote.Key key = currentViewingKey();
			ViewingQuote view = viewingQuote.get();
			ItemQuote quote = view.quoteFor(key);
			PersonalQuotes.Failure failure = view.failureFor(key);
			if (screen.kind == GeContext.Kind.BUY && matched != null && isStale(shortlistScoreTime, priceClock.millis()))
			{
				panel.showViewingQuoteLoading(screen.itemId);
				return shortlistScoreTime;
			}
			if (matched != null)
			{
				panel.showViewingCandidate(matched);
				return shortlistScoreTime;
			}
			else if (quote != null && quote.getItemId() == screen.itemId)
			{
				if (screen.kind == GeContext.Kind.BUY && (!currentQuote(quote)
					|| isStale(quote.scoredAt(), priceClock.millis())))
				{
					panel.showViewingQuoteLoading(screen.itemId);
				}
				else if (currentQuote(quote))
				{
					panel.showViewingQuote(quote);
				}
				else
				{
					panel.showPreviousViewingQuote(quote, lastQuoteFailure(quote.getItemId()));
				}
				return quote.scoredAt();
			}
			else if (failure != null)
			{
				panel.showViewingQuoteUnavailable(screen.itemId, failure);
			}
			else
			{
				panel.showViewingQuoteLoading(screen.itemId);
			}
			return null;
		}
		if (sessionPhase != SessionView.Phase.CONNECTED && shownBinding == null)
		{
			panel.showNotConnected();
			return null;
		}
		if (display.buy != null && !currentItems.isEmpty() && session.pin() != null)
		{
			if (geContext.kind == GeContext.Kind.SEARCH)
			{
				if (display.buy.stage == RecommendationSession.Pin.Stage.LISTED)
				{
					panel.showSearch(display.buy.item, currentItems, this::previewAlternative);
					return shortlistScoreTime;
				}
				Double score = display.show(panel, this::currentQuote);
				panel.showOtherBuys(currentItems, this::previewAlternative);
				return score;
			}
			if (!session.previewing() && (currentItems.size() > 1 || display.buy.stage != RecommendationSession.Pin.Stage.LISTED))
			{
				panel.showAlternatives(currentItems, display.buy.itemId, this::previewAlternative);
				return shortlistScoreTime;
			}
			Double score = display.show(panel, this::currentQuote);
			if (currentItems.size() > 1 || display.buy.stage != RecommendationSession.Pin.Stage.LISTED)
			{
				panel.allowReturn(() -> {
					session.closePreview();
					renderCurrentCandidate(false);
				});
			}
			return score;
		}
		return display.show(panel, this::currentQuote);
	}

	/** EDT only. A preview changes no game input and sends no Decision or request. */
	private void previewAlternative(ShortlistItem item)
	{
		if (geContext.itemId != NO_ITEM || !personalAllowed() || visibleShortlist().buy == null
			|| isStale(shortlistScoreTime, priceClock.millis()) || !session.select(item, currentItems))
		{
			return;
		}
		personalPinQuoteItem = NO_ITEM;
		shortlist = shortlist.selected(session.pin(), shortlistScoreTime);
		if (geContext.kind == GeContext.Kind.SEARCH)
		{
			session.closePreview();
			showSuggestedSearchItem();
		}
		renderCurrentCandidate(false);
	}

	/** A price may be missing while the purchase evidence is already available. */
	@Nullable
	private Double showSale(GeContext screen, AdviceMode advice, boolean requestQuote)
	{
		int id = screen.itemId;
		PersonalPortfolio portfolio = personalPortfolio;
		List<HeldBuy> held = portfolio == null || !personalAllowed() ? null : portfolio.ledger().heldBuys();
		String name = null;
		if (held != null)
		{
			for (HeldBuy buy : held)
			{
				if (buy.itemId() == id)
				{
					name = buy.name();
					break;
				}
			}
		}
		if (advice.kind() == AdviceMode.Kind.SELL_ONLY)
		{
			SellGuidance sale = advice.guidance().stream().filter(row -> row.itemId() == id).findFirst().orElse(null);
			if (sale == null || sale.units() == 0)
			{
				panel.showAccessGuide(AccessGuide.exhausted(advice.resetAtMs(),
					currentAccess == null ? null : currentAccess.notice()));
				return null;
			}
			panel.showSale(id, sale.name(), advice.unverifiedSale(id) || isStale(advice.oldestSaleScore(), priceClock.millis()) ? null : sale.sell(), held,
				salePrompt(screen), saleQuantity(id, sale.units()));
			return advice.oldestSaleScore();
		}
		ShortlistItem item = findCandidateByItemId(id);
		if (item != null)
		{
			panel.showSale(id, item.getName(), isStale(shortlistScoreTime, priceClock.millis()) ? null : item.getSell(), held, salePrompt(screen));
			return shortlistScoreTime;
		}
		if (requestQuote)
		{
			refreshPersonalViewingQuote(id);
		}
		ItemQuote quote = viewingQuote.get().quoteFor(currentViewingKey());
		if (quote != null && quote.getItemId() == id && currentQuote(quote) && !isStale(quote.scoredAt(), priceClock.millis()))
		{
			panel.showSale(id, quote.getName(), quote.getSell(), held, salePrompt(screen));
			return quote.scoredAt();
		}
		panel.showSale(id, name, null, held, salePrompt(screen));
		return null;
	}

	private GeContext.Prompt salePrompt(GeContext screen)
	{
		return screen.prompt != GeContext.Prompt.NONE && promptValue(screen) > 0 ? screen.prompt : GeContext.Prompt.NONE;
	}

	private boolean currentQuote(ItemQuote quote)
	{
		PersonalQuotes quotes = personalQuotes;
		return quotes != null && quotes.isCurrent(quote, tradeHorizonTier.minutes());
	}

	@Nullable
	private PersonalQuotes.Failure lastQuoteFailure(int itemId)
	{
		PersonalQuotes quotes = personalQuotes;
		return quotes == null ? null : quotes.lastFailure(itemId, tradeHorizonTier.minutes());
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
		geSearchSuggestion.clear();
		clientThread.invokeLater(offerFiller::clearSuggestion);
		sellOfferHighlighter.unregister(eventBus);
		buyOfferHighlighter.unregister(eventBus);
		geOverviewHighlighter.unregister(eventBus);
		overlayManager.remove(shiftedOfferOverlay);
		overlayManager.remove(priceHistoryOverlay);
		priceHistoryOverlay.stop();
		clientThread.invokeLater(priceHistory::close);
		offerTracker.unregister(eventBus);
		clientToolbar.removeNavigation(navButton);
		clearShortlist();
		session.startNewSession();
		adviceMode = adviceMode.newSession();
		geContext = GeContext.OVERVIEW;
		closeViewingQuote();
		resetClientGeState();
		currentGoldCount = 0;
		gameSession.updateAndGet(GameSession::stopped);
		lastGameState = null;
		shownCharacter = null;
		panel = null;
	}
}
