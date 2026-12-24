package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.offers.CapturedOffer;
import com.qualityflippingalgorithm.api.CharacterAccess;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.PersonalQuotes;
import com.qualityflippingalgorithm.GeContext.Prompt;
import com.qualityflippingalgorithm.api.HeldBuy;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.qualityflippingalgorithm.api.ShortlistItem;
import com.qualityflippingalgorithm.api.TaxConfig;
import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.ui.ConnectionCard.Context;
import com.qualityflippingalgorithm.highlight.BreakEven;
import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Cursor;
import java.awt.Dimension;
import java.awt.Graphics;
import java.awt.Rectangle;
import java.util.ArrayList;
import java.util.EnumSet;
import java.util.List;
import java.util.Objects;
import java.util.function.Consumer;
import java.util.function.IntFunction;
import java.util.function.IntPredicate;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.Box;
import javax.swing.BoxLayout;
import javax.swing.DefaultListCellRenderer;
import javax.swing.JButton;
import javax.swing.JComboBox;
import javax.swing.JLabel;
import javax.swing.JList;
import javax.swing.JPanel;
import javax.swing.Timer;
import javax.swing.plaf.basic.BasicArrowButton;
import javax.swing.plaf.basic.BasicComboBoxUI;
import net.runelite.client.game.ItemManager;
import net.runelite.client.ui.PluginPanel;

/**
 * The Sidebar. RuneLite scrolls just the current page, leaving the Character,
 * navigation and warnings in reach. Without a resolved Character the
 * only page is the setup or recovery card. Switching pages is local and never
 * changes the game's selection, asks for Recommendations or submits a Decision.
 *
 * All rendering and navigation runs on the EDT. Background updates reach
 * the corresponding page even while it is hidden. An outage preserves that
 * binding's last good figures. Losing the binding retires all personal pages together.
 */
public class QfaPanel extends PluginPanel
{
	@Nullable
	private final ItemManager itemManager;
	@Nullable
	private final TaxConfigCache taxConfigCache;
	/** See the constructor's `heldBuyPrice` parameter. */
	private final IntFunction<Long> heldBuyPrice;

	/** Each read recovers independently. Its failure never changes the Trade body. */
	private enum ReadSource
	{
		RECOMMENDATIONS, QUOTE, PORTFOLIO
	}

	private final EnumSet<ReadSource> outages = EnumSet.noneOf(ReadSource.class);
	private final JLabel offlineNotice = new JLabel();
	private final JLabel decisionNotice = new JLabel();
	/** Acknowledged evidence the server keeps but does not count; never part of a Flip or an Offer here. */
	private final JLabel unresolvedNotice = new JLabel();

	private final ConnectionCard connectionCard = new ConnectionCard();
	private final SidebarHeader header = new SidebarHeader(this::navigate);
	private final JPanel tradePage = new JPanel();
	private final OfferRows offerRows;
	private final OfferRows activeRows;
	private final JPanel offerStatus = new JPanel(new BorderLayout());
	private final PortfolioPage portfolio;
	private SidebarPage page = SidebarPage.CONNECTION;
	@Nullable
	private String displayedCharacterId;

	/**
	 * Holds exactly one of the trade card or the message card. A CardLayout
	 * would size this to the taller of the two forever, leaving a dead gap
	 * under a short message; swapping the child instead lets the panel
	 * collapse to whatever it is actually showing.
	 */
	private final JPanel body = new JPanel(new BorderLayout());
	private JPanel tradeCard;
	private JPanel messageCard;

	private final JButton back = PanelTheme.button("Back", "Return to the list of possible buys.");
	private Runnable returnToList = () -> { };

	public void showAlternatives(List<ShortlistItem> items, int selected, Consumer<ShortlistItem> open)
	{
		clearTrade();
		fillHint.setVisible(false);
		setBody(new Alternatives(items, selected, itemManager, open));
	}

	/** Item Search focuses one candidate. Its price target and assumptions stay in the disclosure. */
	public void showSearch(ShortlistItem focus, List<ShortlistItem> items, Consumer<ShortlistItem> open)
	{
		showCandidate(focus, true);
		fillHint.setVisible(false);
		List<ShortlistItem> others = new ArrayList<>(items);
		others.removeIf(item -> item.getItemId() == focus.getItemId());
		showOtherBuys(others, open);
	}

	public void showOtherBuys(List<ShortlistItem> others, Consumer<ShortlistItem> open)
	{
		if (!others.isEmpty())
		{
			body.add(new Alternatives(others, ItemTitle.NO_ITEM, itemManager, open), BorderLayout.SOUTH);
			body.revalidate();
			body.repaint();
		}
	}

	public void allowReturn(Runnable action)
	{
		returnToList = action;
		back.setVisible(true);
	}

	private final JLabel eyebrow = new JLabel();
	private final ItemTitle itemName = new ItemTitle();
	private final JLabel caveat = new JLabel();
	private final TradeDetails details = new TradeDetails();
	@Nullable
	private Double generatedAt;

	// Only Trade figures have a score time. Stats and Account never inherit this badge.
	private final JLabel staleBadge = new JLabel("STALE");
	private final JPanel tradeWarning = new JPanel(new BorderLayout());

	private final StatRow expectedProfit = new StatRow("Est. net",
		"This is the estimated profit after sale tax. The estimate allows for offers that fill only in part.",
		PanelTheme.AMOUNT);
	private final StatRow buyAt = new StatRow("Buy each",
		"This is the suggested price for one unit in your buy offer.", PanelTheme.HERO);
	private final StatRow quantity = new StatRow("Quantity",
		"Buy this many units at the suggested price.", PanelTheme.HERO);
	private final StatRow totalCost = new StatRow("Total cost",
		"This is the gold you spend. It is the buy price times the quantity.", PanelTheme.VALUE_BOLD);
	private final StatRow sellAt = new StatRow("Sell each",
		"This is the suggested price for one unit in your sell offer.", PanelTheme.HERO);
	private final JPanel summary = group(expectedProfit, buyAt, quantity, totalCost, sellAt);

	/**
	 * The round trip the shortlist is asked for. It sits in the actions row
	 * beside Refresh, not in the Stats card's header, because it changes what
	 * the trade card is showing -- it is part of the ask, not a way of reading
	 * back what already happened.
	 */
	private final JComboBox<TradeHorizonTier> tierPicker = new JComboBox<>(TradeHorizonTier.values());

	/** Restoring a remembered tier must not fire the tier callback. */
	private boolean settingTier;

	private final JLabel messageTitle = new JLabel();
	private final JLabel messageBody = new JLabel();
	private final JPanel messageOptions = new JPanel();
	/**
	 * The message card's access remedies ({@link AccessGuide}), at most two.
	 * Like the connection card's buttons they only open the website; they
	 * never touch the game.
	 */
	private final JButton[] remedyButtons = {
		PanelTheme.button("", "Open the website for this character."),
		PanelTheme.button("", "Open the website for this character.")
	};
	private final AccessGuide.Remedy[] shownRemedies = new AccessGuide.Remedy[2];
	private Consumer<AccessGuide.Remedy> remedyAction = remedy -> { };

	/**
	 * The billing notice beside advice the Character keeps (a pending or
	 * failed payment, or renewal grace), with its one remedy.
	 */
	private final JPanel billingNotice = new JPanel(new BorderLayout());
	private final JLabel billingNoticeText = new JLabel();
	private final JButton billingNoticeButton = PanelTheme.button("", "Open billing on the website.");
	@Nullable
	private AccessGuide.Remedy billingNoticeRemedy;

	private final Box skipAction = Box.createHorizontalBox();
	@Nullable
	private String shortcut;
	private final JButton skipButton;
	private final JButton refreshButton;
	private final JLabel fillHint = new JLabel(PanelTheme.wrapped("Click the suggestion in an open price or quantity prompt."));

	private final Runnable onPanelOpened;

	public QfaPanel(Runnable onSkip, Consumer<StatsWindow> onWindowChanged,
		Consumer<TradeHorizonTier> onTierChanged)
	{
		this(onSkip, () -> { }, onWindowChanged, onTierChanged, () -> { }, null, null, itemId -> null);
	}

	/**
	 * @param onRefresh      fired when the operator clicks Refresh -- asks the
	 *                       server for a fresh shortlist on demand, for an
	 *                       operator who wants a new one without leaving and
	 *                       reopening the tab or waiting for the idle poll.
	 *                       Unlike {@link #onPanelOpened}'s plain re-poll,
	 *                       the plugin also drops the pinned item first, so
	 *                       the card jumps back to the server's current top
	 *                       item instead of holding the one already on
	 *                       screen.
	 * @param onWindowChanged fired when the operator picks a range in the Stats
	 *                       card. History and Stats share one local snapshot.
	 * @param onTierChanged  fired when the operator picks a trade horizon in
	 *                       the actions row. Unlike the Stats range this costs
	 *                       a request: the shortlist is priced per tier, so
	 *                       the plugin drops the session it was showing and
	 *                       asks the server again under the new one.
	 * @param onPanelOpened  fired from {@link #onActivate()} -- "the operator
	 *                       opens the panel", one of the events that ask the
	 *                       server for fresh recommendations.
	 * @param itemManager    resolves item sprites; null degrades to a card with
	 *                       no icon rather than failing (the dev launcher and
	 *                       any headless construction pass null).
	 * @param taxConfigCache supplies the break-even row; null, or a cache the
	 *                       startup fetch has not filled yet, renders that one
	 *                       row as unknown.
	 * @param heldBuyPrice   an item's last buy price while the operator still
	 *                       holds an unsold part of what they bought, else
	 *                       null. Without a held buy, the suggested buy price
	 *                       supplies the basis. Called on the EDT, so
	 *                       it must be safe to read from there.
	 */
	public QfaPanel(Runnable onSkip, Runnable onRefresh, Consumer<StatsWindow> onWindowChanged,
		Consumer<TradeHorizonTier> onTierChanged, Runnable onPanelOpened,
		@Nullable ItemManager itemManager, @Nullable TaxConfigCache taxConfigCache, IntFunction<Long> heldBuyPrice)
	{
		super();
		this.itemManager = itemManager;
		this.taxConfigCache = taxConfigCache;
		this.heldBuyPrice = heldBuyPrice;
		this.onPanelOpened = onPanelOpened;

		setLayout(new BorderLayout());
		setBackground(PanelTheme.INK);
		setBorder(PanelTheme.pad(6, 4, 6, 4));
		// PluginPanel wraps this in a scroll pane whose viewport paints its
		// own ground; without this the panel's margins show RuneLite's grey
		// and the cards stop reading as raised surfaces.
		getScrollPane().setBackground(PanelTheme.INK);
		getScrollPane().getViewport().setBackground(PanelTheme.INK);
		getScrollPane().getViewport().getView().setBackground(PanelTheme.INK);
		getWrappedPanel().setBackground(PanelTheme.INK);

		getScrollPane().setBorder(null);
		getScrollPane().getVerticalScrollBar().setUnitIncrement(16);
		JPanel pinned = new JPanel(new BorderLayout());
		pinned.setBackground(PanelTheme.INK);
		pinned.add(header, BorderLayout.NORTH);
		pinned.add(buildWarnings(), BorderLayout.SOUTH);
		getWrappedPanel().add(pinned, BorderLayout.NORTH);

		skipButton = PanelTheme.button("Skip", "Skip the recommended buy for this session.");
		skipButton.addActionListener(e -> onSkip.run());

		refreshButton = PanelTheme.button("Refresh",
			"Ask the server for a fresh shortlist now.");
		refreshButton.addActionListener(e -> onRefresh.run());

		tradePage.setLayout(new BoxLayout(tradePage, BoxLayout.Y_AXIS));
		tradePage.setOpaque(false);
		unresolvedNotice.setFont(PanelTheme.BODY);
		unresolvedNotice.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 6, PanelTheme.GUTTER_PX));
		unresolvedNotice.setForeground(PanelTheme.DIM);
		unresolvedNotice.setToolTipText(PanelTheme.tooltip("This is the number of Offer observations "
			+ "that the server keeps but does not count. They are not in your Flips. They do not change your "
			+ "Offers or your totals. A copy stays on this computer."));
		unresolvedNotice.setVisible(false);
		tradePage.add(row(unresolvedNotice));
		tradePage.add(buildDecisionNotice());
		tradePage.add(buildBillingNotice());
		offerRows = new OfferRows(itemManager, taxConfigCache, this::openHistory);
		offerStatus.setOpaque(false);
		JLabel pending = new JLabel("Checking Offers");
		pending.setForeground(PanelTheme.DIM);
		pending.setFont(PanelTheme.BODY);
		pending.setToolTipText(PanelTheme.tooltip("Wait for the game to send the current Offers."));
		offerStatus.add(pending);
		tradePage.add(row(offerRows));
		tradePage.add(row(body));
		tradePage.add(Box.createVerticalStrut(6));
		tradePage.add(buildActions(onTierChanged));
		activeRows = new OfferRows(itemManager, taxConfigCache, this::openHistory);
		tradePage.add(row(activeRows));
		portfolio = new PortfolioPage(onWindowChanged, this::openHistory, () -> navigate(SidebarPage.HISTORY), itemManager);


		body.setOpaque(false);
		body.setAlignmentX(Component.LEFT_ALIGNMENT);
		tradeCard = buildTradeCard();
		messageCard = buildMessageCard();

		add(connectionCard, BorderLayout.NORTH);

		showMessage("Not connected", "Connect this RuneLite to your Account to see recommendations.");
	}

	/**
	 * RuneLite calls this (via {@link net.runelite.client.ui.Activatable})
	 * when the operator switches to this plugin's Sidebar tab -- "the
	 * operator opens the panel", one of the events that ask the server for
	 * fresh recommendations.
	 */
	@Override
	public void onActivate()
	{
		onPanelOpened.run();
	}

	// ------------------------------------------------------------------
	// Public API -- one method per state QfaPlugin can be in.
	// ------------------------------------------------------------------

	/** The item currently pinned to the trade card (see QfaPlugin's RecommendationSession). */
	public void showCandidate(ShortlistItem item)
	{
		showCandidate(item, false);
	}

	private void showCandidate(ShortlistItem item, boolean compact)
	{
		renderTrade(view(item), "Recommended buy", PanelTheme.BID,
			"QFA recommends this item. Open a buy offer for it.", null);
		sellAt.setVisible(!compact);
		if (compact || item.getSlotHours() > 0)
		{
			details.showEstimate(item, taxConfigCache == null ? null : taxConfigCache.get(), compact);
		}
	}

	/** Keep the pin's prices for reference while its on-demand Quote has no answer. */
	public void showDroppedCandidate(ShortlistItem item, @Nullable PersonalQuotes.Failure failure)
	{
		renderTrade(view(item), "Previous prices", PanelTheme.EVEN,
			"These are the last prices for this buy. Wait for an update.",
			failure == null ? "Checking for current prices." : quoteFailure(failure));
	}

	/**
	 * Shown for the pinned candidate once it has dropped out of the live
	 * POST /api/recommendations response -- the card stays on screen even
	 * then, so QfaPlugin fetches an on-demand
	 * GET /api/quote/{item_id} for it instead (the same mechanism
	 * {@link #showViewingQuote} uses), which also carries the item's
	 * `rejected` reason if it now fails a filter -- shown as the caveat, not
	 * a reason to hide the card.
	 */
	public void showCandidateFromQuote(ItemQuote quote)
	{
		renderTrade(view(quote), "Updated quote", PanelTheme.GOLD,
			"This quote is for a buy that left the shortlist.", null);
	}

	public void showPreviousQuote(ItemQuote quote, @Nullable PersonalQuotes.Failure failure)
	{
		renderTrade(view(quote), "Previous quote", PanelTheme.EVEN,
			"QFA has no new price for this buy.", previousQuoteReason(failure));
	}

	/** No Recommendation has arrived for this context yet. */
	public void showRecommendationsPending()
	{
		showStatus("Checking for buys", "QFA is waiting for the first list of buys.");
	}

	public void showNoCandidates()
	{
		showMessage("Nothing worth a slot", "No buys qualify in this list. QFA checks again automatically.");
	}

	public void setOffers(List<CapturedOffer> offers, boolean full)
	{
		// With capacity left, keep active Offers below the alternatives and
		// only collection reminders above them. At capacity preserve Slot order.
		List<CapturedOffer> first = new ArrayList<>();
		List<CapturedOffer> active = new ArrayList<>();
		for (CapturedOffer offer : offers)
		{
			(full || OfferRows.complete(offer) ? first : active).add(offer);
		}
		offerRows.display(first);
		activeRows.display(active);
		offerStatus.setVisible(offers.isEmpty());
	}

	public void showAllSlotsFilled()
	{
		clearTrade();
		fillHint.setVisible(false);
		setBody(offerStatus);
	}

	/**
	 * Shown instead of {@link #showCandidate} while the player has an Offer
	 * Setup screen open for a shortlisted item -- lets them see that item's
	 * numbers while they are actually looking at it, in place of whichever
	 * candidate the skip pointer happens to be sitting on.
	 * {@link com.qualityflippingalgorithm.QfaPlugin} switches back to showCandidate
	 * once the offer screen closes.
	 */
	public void showViewingCandidate(ShortlistItem item)
	{
		renderTrade(view(item), "Open offer", PanelTheme.GOLD,
			"You have an offer screen open for this item. The panel shows prices for that item.", null);
		if (item.getSlotHours() > 0)
		{
			details.showEstimate(item, taxConfigCache == null ? null : taxConfigCache.get(), false);
		}
	}

	/**
	 * Same as {@link #showViewingCandidate}, but for an open offer whose item
	 * is not in the current shortlist -- {@link com.qualityflippingalgorithm.QfaPlugin}
	 * fetches an on-demand quote for it (GET /api/quote/{item_id}) instead so
	 * the operator still sees a suggested price/quantity, e.g. for birdhouse
	 * loot they are offloading that was never going to be a ranked flip.
	 * `quote.getRejected()` non-null means the item itself fails one of the
	 * shortlist's own filter checks -- shown as a caveat, not hidden, so the
	 * operator knows this price is unvetted rather than mistaking it for a
	 * vetted recommendation. Some items have no fitted plan at all (no
	 * `hasQuote()`) -- too little price history, or genuinely no profitable
	 * spread. That is shown the same way, not as a separate blank-message
	 * state: renderTrade skips the plan-dependent rows and still shows insta
	 * prices, the operator's own last trades, and the rejection reason if
	 * any, so the operator always sees something useful for the item they
	 * actually have an offer open on.
	 */
	public void showViewingQuote(ItemQuote quote)
	{
		renderTrade(view(quote), "Open offer", PanelTheme.GOLD,
			"QFA checked the prices for the item in your open offer.", null);
	}

	public void showPreviousViewingQuote(ItemQuote quote, @Nullable PersonalQuotes.Failure failure)
	{
		renderTrade(view(quote), "Open offer · Previous quote", PanelTheme.GOLD,
			"These are the last prices for the item in your open offer.",
			previousQuoteReason(failure));
	}

	/** Shown for {@link #showViewingQuote}'s item while its GET /api/quote/{item_id} fetch is still in flight. */
	public void showViewingQuoteLoading(int itemId)
	{
		clearDifferentItem(itemId);
		showStatus("Pricing item #" + itemId, "QFA is checking prices for the item in your open offer.");
	}

	/** Shown for {@link #showViewingQuote}'s item when no Quote can be shown for it, saying why. */
	public void showViewingQuoteUnavailable(int itemId, PersonalQuotes.Failure why)
	{
		clearDifferentItem(itemId);
		showMessage("No price for item #" + itemId, quoteFailure(why));
	}

	private static String previousQuoteReason(@Nullable PersonalQuotes.Failure failure)
	{
		return failure == null ? "Checking for a new quote." : quoteFailure(failure);
	}

	private static String quoteFailure(PersonalQuotes.Failure why)
	{
		switch (why)
		{
			case NOT_ASKABLE:
				return "QFA cannot price this item with the current coins, slots or trade time.";
			case REFUSED:
				return "The server has no price for this item.";
			default:
				return "The price check failed. QFA retries automatically.";
		}
	}

	public void showPersonalUnreachable()
	{
		fail(ReadSource.RECOMMENDATIONS);
	}

	public void clearPersonalUnreachable()
	{
		recover(ReadSource.RECOMMENDATIONS);
	}

	public void showQuoteUnreachable()
	{
		fail(ReadSource.QUOTE);
	}

	public void clearQuoteUnreachable()
	{
		recover(ReadSource.QUOTE);
	}

	public void showPortfolioUnreachable()
	{
		fail(ReadSource.PORTFOLIO);
	}

	public void clearPortfolioUnreachable()
	{
		recover(ReadSource.PORTFOLIO);
	}

	private void fail(ReadSource read)
	{
		outages.add(read);
		offlineNotice.setVisible(true);
	}

	private void recover(ReadSource read)
	{
		outages.remove(read);
		updateOfflineNotice();
	}

	private void updateOfflineNotice()
	{
		offlineNotice.setVisible(!outages.isEmpty() || connectionCard.checkFailed());
	}

	/**
	 * Clears the current trade while setup or recovery occupies the Sidebar.
	 */
	public void showNotConnected()
	{
		showMessage("Not connected", "Connect this RuneLite to your Account to see recommendations.");
	}

	public void showIdentificationPending()
	{
		showMessage("Identifying Character", "Log in to an ordinary world. Advice appears after this window reads your Character and game state.");
	}

	public void showUnsupportedMode()
	{
		showMessage("Unsupported game mode", "This mode has a separate economy. Log in on an ordinary world to use this Character's advice.");
	}

	public void showConfirmationNeeded()
	{
		showMessage("Confirm Character", "Confirm this character on the website, then return to RuneLite.");
	}

	public void showInactiveCharacter()
	{
		showAccessGuide(AccessGuide.inactive());
	}

	/**
	 * Replaces advice with what the Character's access needs, and offers the
	 * guide's remedies.
	 */
	public void showAccessGuide(AccessGuide guide)
	{
		clearTrade();
		showMessage(guide.title, guide.body);
		for (int i = 0; i < guide.remedies.size(); i++)
		{
			AccessGuide.Remedy remedy = guide.remedies.get(i);
			shownRemedies[i] = remedy;
			JButton button = remedyButtons[i];
			button.setText(remedy.label);
			button.setToolTipText(PanelTheme.tooltip(remedy.help));
			button.setVisible(true);
			messageOptions.add(Box.createVerticalStrut(6));
			messageOptions.add(button);
		}
	}

	/** Shows {@code notice} above the advice it leaves in place; null hides it. */
	public void showBillingNotice(@Nullable AccessGuide notice)
	{
		billingNotice.setVisible(notice != null);
		billingNoticeRemedy = notice == null || notice.remedies.isEmpty() ? null : notice.remedies.get(0);
		billingNoticeText.setText(notice == null ? "" : PanelTheme.wrapped(notice.body));
		billingNoticeText.setToolTipText(notice == null ? null : PanelTheme.tooltip(PanelTheme.escape(notice.body)));
		billingNoticeButton.setVisible(billingNoticeRemedy != null);
		if (billingNoticeRemedy != null)
		{
			billingNoticeButton.setText(billingNoticeRemedy.label);
			billingNoticeButton.setToolTipText(PanelTheme.tooltip(billingNoticeRemedy.help));
		}
	}

	/** What an access remedy does: open the website for this window's Character. */
	public void setRemedyAction(Consumer<AccessGuide.Remedy> action)
	{
		remedyAction = action;
	}

	/** Only the server's allocated units and sell prices remain after exhaustion. */
	public void showSellGuidance(List<SellGuidance> guidance)
	{
		showSellGuidance(guidance, itemId -> false);
	}

	public void showSellGuidance(List<SellGuidance> guidance, IntPredicate unverified)
	{
		showAccessGuide(AccessGuide.sellOnly());
		for (SellGuidance item : guidance)
		{
			messageOptions.add(new SellGuidanceRow(item, itemManager, unverified.test(item.itemId()), this::openHistory));
		}
	}

	/**
	 * Says the server refused to save a Decision. {@code reason} is one plain
	 * sentence for the tooltip. Shown until {@link #clearDecisionNotice()}.
	 */
	public void showDecisionNotice(String reason)
	{
		decisionNotice.setToolTipText(PanelTheme.tooltip(PanelTheme.escape(reason)
			+ " The recommendation you acted on is not affected. The notice goes away on the next recommendation."));
		decisionNotice.setVisible(true);
	}

	public void clearDecisionNotice()
	{
		decisionNotice.setVisible(false);
		decisionNotice.setToolTipText(null);
	}

	/** A redraw never selects a tab or edits the current query. */
	public void showLedger(StatsWindow window, StatsLedger ledger, long nowMs, long sessionStartMs)
	{
		portfolio.showLedger(window, ledger, nowMs, sessionStartMs);
	}

	void openHistory(int itemId, String name)
	{
		if (displayedCharacterId != null)
		{
			portfolio.openHistory(itemId, name);
			navigate(SidebarPage.HISTORY);
			getScrollPane().getVerticalScrollBar().setValue(0);
		}
	}

	/** Redraw the selected period without leaving Trade. Null while the first ledger is pending. */
	public void showStats(StatsWindow window, @Nullable StatsView view)
	{
		portfolio.showStats(window, view);
	}

	/** The first Flips read failed, so even the matched count is unknown. */
	public void showStatsUnavailable(StatsWindow window)
	{
		portfolio.unavailable(window);
	}

	/** Restore the saved period without reporting a new selection. */
	public void setStatsRange(StatsWindow window)
	{
		portfolio.setStatsRange(window);
	}

	/**
	 * Moves the tier picker without firing the operator's own callback -- the
	 * same rule as {@link #setStatsRange}, so restoring the remembered tier at
	 * startup does not read as a fresh pick and throw away the session the
	 * plugin has only just started.
	 */
	public void setTier(TradeHorizonTier tier)
	{
		settingTier = true;
		try
		{
			tierPicker.setSelectedItem(tier);
		}
		finally
		{
			settingTier = false;
		}
	}

	/** Where the session card's buttons go. Each must hand its work off the EDT at once. */
	public void setSessionActions(ConnectionCard.Actions actions)
	{
		connectionCard.setActions(actions);
	}

	/** The current Account and Linked device. EDT only. */
	public void showSession(SessionView view)
	{
		connectionCard.show(view);
		updateCharacter();
	}

	/** Names the logged-in Character the server resolved, or none. EDT only. */
	public void showCharacter(@Nullable CharacterDetection detection)
	{
		connectionCard.showCharacter(detection);
		updateCharacter();
	}

	/** The shown Character's access as the server last answered it. EDT only. */
	public void showAccess(@Nullable CharacterAccess access)
	{
		connectionCard.showAccess(access);
	}

	public void showGameContext(Context context)
	{
		connectionCard.showGameContext(context);
		updateCharacter();
	}

	private void updateCharacter()
	{
		updateOfflineNotice();
		CharacterDetection.Character character = connectionCard.character();
		String id = character == null ? null : character.characterId();
		if (!Objects.equals(id, displayedCharacterId))
		{
			displayedCharacterId = id;
			setOffers(List.of(), false);
			clearTrade();
			setStale(false);
			setScoreTime(null);
			clearDecisionNotice();
			showUnresolvedEvidence(0);
			showBillingNotice(null);
			clearPersonalUnreachable();
			clearQuoteUnreachable();
			clearPortfolioUnreachable();
			showIdentificationPending();
			portfolio.reset();
			navigate(SidebarPage.TRADE);
			return;
		}
		navigate(page);
	}

	/** A tab change never invokes onActivate or a picker callback. */
	void navigate(SidebarPage next)
	{
		CharacterDetection.Character character = connectionCard.character();
		if (character == null)
		{
			next = SidebarPage.CONNECTION;
			header.clear();
		}
		else
		{
			String label = character.displayLabel();
			header.display(next, label == null || label.isBlank() ? "Character" : label, connectionCard.session());
		}

		if (page != next)
		{
			page = next;
			portfolio.display(page);
			tradeWarning.setVisible(page == SidebarPage.TRADE);
			removeAll();
			JPanel content = page == SidebarPage.STATS || page == SidebarPage.HISTORY ? portfolio : connectionCard;
			add(page == SidebarPage.TRADE ? tradePage : content, BorderLayout.NORTH);
			getScrollPane().getVerticalScrollBar().setValue(0);
			revalidate();
			repaint();
		}
	}

	/** Only the Trade page can show an item for the Wiki shortcut. EDT only. */
	public boolean isTradeVisible()
	{
		return page == SidebarPage.TRADE;
	}

	public void setSkipHotkey(@Nullable String skipKey)
	{
		shortcut = skipKey;
	}

	/** Skip always acts on the Recommendation, including during a different open offer. */
	public void setSkipTarget(@Nullable ShortlistItem target)
	{
		skipAction.setVisible(target != null);
		if (target == null)
		{
			skipButton.setToolTipText(null);
			return;
		}
		String name = target.getName() == null || target.getName().isBlank()
			? "item #" + target.getItemId() : target.getName();
		String help = "Skip " + PanelTheme.escape(name) + " for this session.";
		String label = itemName.itemId() == target.getItemId() ? "Skip" : "Skip buy";
		skipButton.setText(shortcut == null ? label : label + "  " + shortcut);
		skipButton.setToolTipText(PanelTheme.tooltip(shortcut == null ? help
			: help + " Press " + PanelTheme.escape(shortcut) + " to skip."));
		// A custom key combination must leave Refresh and the horizon usable.
		if (skipButton.getPreferredSize().width + refreshButton.getPreferredSize().width
			+ tierPicker.getPreferredSize().width + 4 > PANEL_WIDTH - 2 * BORDER_OFFSET)
		{
			skipButton.setText(label);
		}
	}

	/** Score time of the visible numbers, in Unix seconds. */
	public void setScoreTime(@Nullable Double generatedAtEpochSeconds)
	{
		generatedAt = generatedAtEpochSeconds;
		updateItemHelp();
	}

	private void updateItemHelp()
	{
		itemName.describe(generatedAt == null ? "" : " These prices are from " + PanelTheme.age(generatedAt) + ".");
	}

	/** Keep the warning visible even at the bottom of a long disclosure. */
	public void setStale(boolean stale)
	{
		staleBadge.setVisible(stale);
	}

	/**
	 * A brief highlight on the trade card, played when the pinned
	 * candidate's numbers refresh in place from a new response -- tells
	 * the operator something moved without redrawing the whole card or
	 * moving their eye. A no-op if the trade card is not the one currently
	 * showing (e.g. an offer screen is open, or there is nothing to trade).
	 * One-shot; the {@link Timer} needs no field of its own since nothing
	 * else ever needs to cancel it early.
	 */
	public void flashUpdated()
	{
		if (body.getComponentCount() == 0 || body.getComponent(0) != tradeCard)
		{
			return;
		}
		// Hardcoded to PanelTheme.CARD (buildTradeCard's own background)
		// rather than read back from the component -- reading it would
		// capture PanelTheme.RAISED instead if a previous flash's timer
		// hasn't fired yet, leaving the card stuck highlighted.
		tradeCard.setBackground(PanelTheme.RAISED);
		Timer timer = new Timer(300, e -> tradeCard.setBackground(PanelTheme.CARD));
		timer.setRepeats(false);
		timer.start();
	}

	// ------------------------------------------------------------------
	// Rendering
	// ------------------------------------------------------------------

	public void showSale(int itemId, @Nullable String name, @Nullable Integer sell,
		@Nullable List<HeldBuy> buys, Prompt prompt)
	{
		showSale(itemId, name, sell, buys, prompt, null);
	}

	public void showSale(int itemId, @Nullable String name, @Nullable Integer sell,
		@Nullable List<HeldBuy> buys, Prompt prompt, @Nullable Integer available)
	{
		clearTrade();
		fillHint.setVisible(false);
		clearMessage();
		setBody(new SaleCard(itemId, name, sell, Holding.of(buys, itemId),
			taxConfigCache == null ? null : taxConfigCache.get(), prompt, itemManager, available, this::openHistory));
	}

	/** Bring a deliberately selected alternative into view without moving other pages. */
	public void revealTrade()
	{
		if (isTradeVisible())
		{
			getScrollPane().getVerticalScrollBar().setValue(0);
		}
	}

	public void collapseDetails()
	{
		details.collapse();
	}

	public void setPrompt(Prompt prompt)
	{
		buyAt.emphasize(prompt == Prompt.PRICE);
		quantity.emphasize(prompt == Prompt.QUANTITY);
	}

	private TradeView view(ShortlistItem item)
	{
		return TradeView.of(item, heldBuyPrice.apply(item.getItemId()));
	}

	private TradeView view(ItemQuote quote)
	{
		return TradeView.of(quote, heldBuyPrice.apply(quote.getItemId()));
	}

	/**
	 * @param kicker     the eyebrow above the item name -- why this item is on
	 *                    screen (the tool ranked it, or an offer is open).
	 * @param kickerColor blue for a recommendation, gold for a quote or open offer.
	 * @param kickerHelp  the eyebrow's tooltip, in Simplified Technical English.
	 * @param previousPriceReason why these are previous prices only, if applicable.
	 */
	private void renderTrade(TradeView view, String kicker, Color kickerColor, String kickerHelp,
		@Nullable String previousPriceReason)
	{
		if (view.itemId != itemName.itemId())
		{
			details.collapse();
		}
		itemName.setItem(view.itemId, view.name, itemManager);
		details.setHistory(HistoryLink.button(view.itemId, view.name, this::openHistory));

		eyebrow.setText(kicker);
		eyebrow.setForeground(kickerColor);
		eyebrow.setToolTipText(PanelTheme.tooltip(kickerHelp));
		updateItemHelp();

		List<String> notices = new ArrayList<>();
		if (previousPriceReason != null)
		{
			notices.add(previousPriceReason);
		}
		if (!view.hasSummary())
		{
			notices.add("No price plan is available.");
		}
		if (view.rejected != null)
		{
			if (view.hasSummary())
			{
				notices.add("Price guide only.");
			}
			notices.add("This item fails the " + view.rejected.replace('_', ' ') + " check.");
		}
		for (CapacityReason reason : view.capacityReasons)
		{
			notices.add(reason.notice());
		}
		caveat.setVisible(!notices.isEmpty());
		String warning = String.join(" ", notices);
		caveat.setText(notices.isEmpty() ? "" : PanelTheme.wrapped(warning));
		caveat.setToolTipText(notices.isEmpty() ? null : PanelTheme.tooltip(PanelTheme.escape(warning)));

		fillHint.setVisible(previousPriceReason == null && view.buy != null && view.sell != null
			&& view.qty != null && view.qty > 0);
		summary.setVisible(view.hasSummary());
		expectedProfit.setEstimate(view.eProfit);
		buyAt.setAmount(view.buy, buyRowColor(view.netUnit));
		quantity.setNumber(view.qty, PanelTheme.TEXT);
		totalCost.setAmount(view.totalCost(), PanelTheme.GOLD);
		sellAt.setVisible(true);
		sellAt.setAmount(view.sell, PanelTheme.ASK);
		details.display(view, breakEvenPrice(view.itemId, view.breakEvenBasis));
		details.clearEstimate();
		setBody(tradeCard);
	}

	/** The game can change items before a new Quote is ready to render. */
	private void clearDifferentItem(int itemId)
	{
		if (itemName.itemId() != ItemTitle.NO_ITEM && itemName.itemId() != itemId)
		{
			clearTrade();
		}
	}

	private void clearTrade()
	{
		itemName.clear();
		setSkipTarget(null);
		caveat.setText("");
		caveat.setToolTipText(null);
		for (StatRow row : new StatRow[]{expectedProfit, buyAt, quantity, totalCost, sellAt})
		{
			row.set("—", PanelTheme.DIM);
		}
		details.clear();
	}

	/**
	 * The buy row's colour: {@link PanelTheme#BID} if the trade is estimated
	 * profitable at the current recommended sell price, {@link PanelTheme#EVEN}
	 * at breakeven, {@link PanelTheme#LOSS} if unprofitable, dim if there is no
	 * fitted plan to judge it against. netUnit is already after-tax and
	 * effectively integer-valued (an integer sell/buy/tax difference), so
	 * rounding before comparing to zero avoids flagging a breakeven trade as a
	 * gain or loss on floating-point noise.
	 */
	private static Color buyRowColor(@Nullable Double netUnit)
	{
		if (netUnit == null)
		{
			return PanelTheme.DIM;
		}
		long rounded = Math.round(netUnit);
		if (rounded > 0)
		{
			return PanelTheme.BID;
		}
		return rounded < 0 ? PanelTheme.LOSS : PanelTheme.EVEN;
	}

	private void showMessage(String title, String direction)
	{
		showStatus(title, direction);
		messageBody.setText(PanelTheme.wrapped(direction));
		messageBody.setToolTipText(messageTitle.getToolTipText());
		messageBody.setVisible(true);
	}

	/** A one-line state needs no empty body, inactive remedies or old sell instructions. */
	private void showStatus(String title, String help)
	{
		clearMessage();
		messageTitle.setText(title);
		messageTitle.setToolTipText(PanelTheme.tooltip(PanelTheme.escape(help)));
		fillHint.setVisible(false);
		setBody(messageCard);
	}

	private void clearMessage()
	{
		messageOptions.removeAll();
		for (int i = 0; i < remedyButtons.length; i++)
		{
			remedyButtons[i].setVisible(false);
			shownRemedies[i] = null;
		}
		messageTitle.setText("");
		messageTitle.setToolTipText(null);
		messageBody.setText("");
		messageBody.setToolTipText(null);
		messageBody.setVisible(false);
	}

	/**
	 * How many of the connected partition's Offer observations the server
	 * retained without counting them. Zero hides the notice.
	 */
	public void showUnresolvedEvidence(int count)
	{
		unresolvedNotice.setText(PanelTheme.wrapped(PanelTheme.exact(count)
			+ (count == 1 ? " observation not counted" : " observations not counted")));
		unresolvedNotice.setVisible(count > 0);
	}

	private void setBody(JPanel card)
	{
		back.setVisible(false);
		if (body.getComponentCount() == 1 && body.getComponent(0) == card)
		{
			return;
		}
		if (card == tradeCard)
		{
			clearMessage();
		}
		body.removeAll();
		body.add(card, BorderLayout.CENTER);
		body.revalidate();
		body.repaint();
	}

	/**
	 * Null while the tax config has not landed: the arithmetic needs the
	 * server's tax rule and must never use a hardcoded rate.
	 */
	@Nullable
	private Long breakEvenPrice(int itemId, @Nullable Long basis)
	{
		if (basis == null || taxConfigCache == null)
		{
			return null;
		}
		TaxConfig taxConfig = taxConfigCache.get();
		if (taxConfig == null)
		{
			return null;
		}
		long price = BreakEven.breakEvenPrice(basis, itemId, taxConfig);
		return price > 0 ? price : null;
	}

	// ------------------------------------------------------------------
	// Construction
	// ------------------------------------------------------------------

	private JPanel buildDecisionNotice()
	{
		decisionNotice.setFont(PanelTheme.CONTROL);
		decisionNotice.setForeground(PanelTheme.LOSS);
		decisionNotice.setText("Decision not saved");
		decisionNotice.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 6, PanelTheme.GUTTER_PX));
		decisionNotice.setVisible(false);
		return row(decisionNotice);
	}

	private JPanel buildBillingNotice()
	{
		billingNoticeText.setFont(PanelTheme.BODY);
		billingNoticeText.setForeground(PanelTheme.TEXT);
		billingNoticeButton.addActionListener(e -> {
			if (billingNoticeRemedy != null)
			{
				remedyAction.accept(billingNoticeRemedy);
			}
		});
		JPanel card = new JPanel(new BorderLayout(0, 6));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createMatteBorder(0, 2, 0, 0, PanelTheme.GOLD),
			PanelTheme.pad(8, PanelTheme.GUTTER_PX - 1, 8, PanelTheme.GUTTER_PX)));
		card.add(billingNoticeText, BorderLayout.CENTER);
		card.add(billingNoticeButton, BorderLayout.SOUTH);
		billingNotice.setOpaque(false);
		billingNotice.setBorder(PanelTheme.pad(0, 0, 6, 0));
		billingNotice.add(card, BorderLayout.CENTER);
		billingNotice.setVisible(false);
		return row(billingNotice);
	}

	private JPanel buildWarnings()
	{
		offlineNotice.setName("offlineNotice");
		offlineNotice.setFont(PanelTheme.CONTROL);
		offlineNotice.setForeground(PanelTheme.LOSS);
		offlineNotice.setText("Offline · Data may be old");
		offlineNotice.setToolTipText(PanelTheme.tooltip(
			"QFA could not update some figures. Check the prices before you make an offer."));
		offlineNotice.setBorder(PanelTheme.pad(6, PanelTheme.GUTTER_PX, 0, 0));
		offlineNotice.setVisible(false);
		staleBadge.setFont(PanelTheme.CONTROL);
		staleBadge.setForeground(PanelTheme.LOSS);
		staleBadge.setToolTipText(PanelTheme.tooltip(
			"The server prices are older than usual. Check the prices before you make an offer."));
		staleBadge.setBorder(PanelTheme.pad(6, 0, 0, PanelTheme.GUTTER_PX));
		staleBadge.setVisible(false);
		tradeWarning.setOpaque(false);
		tradeWarning.setVisible(false);
		tradeWarning.add(staleBadge, BorderLayout.EAST);
		JPanel warnings = new JPanel(new BorderLayout());
		warnings.setOpaque(false);
		warnings.add(offlineNotice, BorderLayout.CENTER);
		warnings.add(tradeWarning, BorderLayout.EAST);
		return warnings;
	}

	private JPanel buildTradeCard()
	{
		eyebrow.setFont(PanelTheme.CONTROL);
		itemName.setBorder(PanelTheme.pad(8, PanelTheme.GUTTER_PX, 4, PanelTheme.GUTTER_PX));

		JPanel eyebrowRow = new JPanel(new BorderLayout());
		eyebrowRow.setOpaque(false);
		eyebrowRow.add(eyebrow, BorderLayout.WEST);
		back.setBorder(PanelTheme.pad(2, 6, 2, 6));
		back.addActionListener(e -> returnToList.run());
		eyebrowRow.add(back, BorderLayout.EAST);

		eyebrowRow.setBorder(PanelTheme.pad(8, PanelTheme.GUTTER_PX, 0, PanelTheme.GUTTER_PX));
		caveat.setFont(PanelTheme.BODY);
		caveat.setForeground(PanelTheme.EVEN);
		caveat.setBorder(PanelTheme.pad(2, PanelTheme.GUTTER_PX, 4, PanelTheme.GUTTER_PX));
		caveat.setVisible(false);

		JPanel card = new JPanel();
		card.setLayout(new BoxLayout(card, BoxLayout.Y_AXIS));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(BorderFactory.createLineBorder(PanelTheme.EDGE));
		card.add(row(eyebrowRow));
		card.add(row(itemName));
		card.add(row(caveat));
		card.add(summary);
		card.add(Box.createVerticalStrut(6));
		card.add(row(details));
		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		return card;
	}

	private JPanel buildMessageCard()
	{
		messageTitle.setFont(PanelTheme.CONTROL);
		messageTitle.setForeground(PanelTheme.TEXT);
		messageBody.setFont(PanelTheme.BODY);
		messageBody.setForeground(PanelTheme.DIM);
		messageBody.setBorder(PanelTheme.pad(5, 0, 0, 0));

		JPanel card = new JPanel();
		card.setLayout(new BoxLayout(card, BoxLayout.Y_AXIS));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(PanelTheme.card());
		card.add(row(messageTitle));
		card.add(row(messageBody));
		messageOptions.setLayout(new BoxLayout(messageOptions, BoxLayout.Y_AXIS));
		messageOptions.setOpaque(false);
		messageOptions.setAlignmentX(Component.LEFT_ALIGNMENT);
		card.add(messageOptions);
		for (int i = 0; i < remedyButtons.length; i++)
		{
			int index = i;
			remedyButtons[i].setAlignmentX(Component.LEFT_ALIGNMENT);
			remedyButtons[i].addActionListener(e -> {
				if (shownRemedies[index] != null)
				{
					remedyAction.accept(shownRemedies[index]);
				}
			});
		}

		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		return card;
	}

	/** Sidebar actions stay separate from game input. Fill is available inside an open GE prompt. */
	private JPanel buildActions(Consumer<TradeHorizonTier> onTierChanged)
	{
		fillHint.setName("gePromptHint");
		fillHint.setToolTipText(PanelTheme.tooltip("Check the number and press Enter to accept it."));
		fillHint.setFont(PanelTheme.BODY);
		fillHint.setBorder(PanelTheme.pad(6, PanelTheme.GUTTER_PX, 0, PanelTheme.GUTTER_PX));
		fillHint.setForeground(PanelTheme.DIM);

		stylePicker(tierPicker, TradeHorizonTier.M480.help());
		// The plugin calls setTier() with the remembered tier straight after
		// construction; this only keeps the control from opening on whichever
		// tier happens to be first in the enum before that lands.
		tierPicker.setSelectedItem(TradeHorizonTier.M480);
		tierPicker.addActionListener(e -> {
			if (settingTier)
			{
				return;
			}
			Object picked = tierPicker.getSelectedItem();
			if (picked instanceof TradeHorizonTier)
			{
				onTierChanged.accept((TradeHorizonTier) picked);
			}
		});

		JPanel buttonRow = new JPanel();
		buttonRow.setLayout(new BoxLayout(buttonRow, BoxLayout.X_AXIS));
		buttonRow.setOpaque(false);
		// Keep both actions beside the horizon even with the wider Linux sans face.
		skipButton.setBorder(PanelTheme.buttonBorder(2));
		refreshButton.setBorder(PanelTheme.buttonBorder(2));
		skipAction.add(skipButton);
		skipAction.add(Box.createHorizontalStrut(4));
		skipAction.setVisible(false);
		buttonRow.add(skipAction);
		buttonRow.add(refreshButton);
		buttonRow.add(Box.createHorizontalGlue());
		buttonRow.add(tierPicker);

		JPanel actions = new JPanel();
		actions.setLayout(new BoxLayout(actions, BoxLayout.Y_AXIS));
		actions.setOpaque(false);
		actions.setAlignmentX(Component.LEFT_ALIGNMENT);
		actions.add(row(buttonRow));
		actions.add(row(fillHint));
		return actions;
	}

	/**
	 * Swing's own combo box paints itself in the platform look and feel --
	 * on macOS that is a white pill with a blue arrow, which against
	 * {@link PanelTheme#CARD} reads as a different application dropped into
	 * the panel. Worse, Aqua ignores setBackground entirely, so colours alone
	 * cannot fix it; only replacing the UI delegate can. This gives the
	 * picker the Skip button's treatment instead -- raised fill, edge border,
	 * gold on the row under the cursor.
	 */
	private static void stylePicker(JComboBox<?> picker, String help)
	{
		picker.setUI(new BasicComboBoxUI()
		{
			@Override
			public void paintCurrentValueBackground(Graphics g, Rectangle bounds, boolean hasFocus)
			{
				// The default implementation fills from the look and feel's
				// own ComboBox.background, which several platforms hand back
				// as a near-white UIResource no matter what setBackground
				// says. Painting the fill outright is the only way to be sure
				// the closed control matches the card.
				g.setColor(PanelTheme.RAISED);
				g.fillRect(bounds.x, bounds.y, bounds.width, bounds.height);
			}

			@Override
			protected JButton createArrowButton()
			{
				// The default arrow is a platform-drawn button with its own
				// fill. A flat caret keeps the control reading as one block.
				JButton arrow = new BasicArrowButton(BasicArrowButton.SOUTH,
					PanelTheme.RAISED, PanelTheme.RAISED, PanelTheme.DIM, PanelTheme.RAISED);
				arrow.setBorder(BorderFactory.createEmptyBorder());
				return arrow;
			}
		});
		picker.setFont(PanelTheme.BODY);
		picker.setForeground(PanelTheme.TEXT);
		picker.setBackground(PanelTheme.RAISED);
		picker.setOpaque(true);
		picker.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(1, 0, 1, 0)));
		picker.setFocusable(false);
		picker.setCursor(new Cursor(Cursor.HAND_CURSOR));
		picker.setToolTipText(PanelTheme.tooltip(help));
		picker.setRenderer(new DefaultListCellRenderer()
		{
			@Override
			public Component getListCellRendererComponent(JList<?> list, Object value, int index,
				boolean isSelected, boolean cellHasFocus)
			{
				super.getListCellRendererComponent(list, value, index, isSelected, cellHasFocus);
				setFont(PanelTheme.BODY);
				// index == -1 is the closed control itself, which must never
				// look hovered; the highlight belongs to the open list only.
				boolean highlighted = isSelected && index >= 0;
				setBackground(highlighted ? PanelTheme.EDGE : PanelTheme.RAISED);
				setForeground(highlighted ? PanelTheme.GOLD : PanelTheme.TEXT);
				setBorder(PanelTheme.pad(1, 2, 1, 2));
				return this;
			}
		});

		// The widest label decides the width; without this the control takes
		// whatever the BoxLayout will give it and swallows the header.
		Dimension size = picker.getPreferredSize();
		picker.setPreferredSize(size);
		picker.setMaximumSize(size);
	}

	/**
	 * A group of rows, inset by the shared gutter so that every value in the
	 * card right-aligns to one column.
	 */
	private static JPanel group(StatRow... rows)
	{
		JPanel group = new JPanel();
		group.setLayout(new BoxLayout(group, BoxLayout.Y_AXIS));
		group.setOpaque(false);
		group.setAlignmentX(Component.LEFT_ALIGNMENT);
		group.setBorder(PanelTheme.pad(0, PanelTheme.GUTTER_PX, 0, PanelTheme.GUTTER_PX));
		for (StatRow row : rows)
		{
			group.add(row);
		}
		return group;
	}

	/**
	 * Wraps one component for a vertical BoxLayout. Swing lets a bare JLabel
	 * or JPanel report an unbounded maximum height, which BoxLayout then
	 * stretches into any leftover space and the card's rhythm falls apart;
	 * this holder pins the height to whatever the child currently needs, so
	 * rows stay tight even as their text changes.
	 */
	private static JPanel row(Component child)
	{
		JPanel holder = new JPanel(new BorderLayout())
		{
			@Override
			public Dimension getMaximumSize()
			{
				return new Dimension(Integer.MAX_VALUE, getPreferredSize().height);
			}
		};
		holder.setOpaque(false);
		holder.setAlignmentX(Component.LEFT_ALIGNMENT);
		holder.add(child, BorderLayout.CENTER);
		return holder;
	}
}
