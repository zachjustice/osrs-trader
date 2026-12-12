package com.flipcopilot.ui;

import com.flipcopilot.api.CharacterAccess;
import com.flipcopilot.api.CharacterDetection;
import com.flipcopilot.PersonalQuotes;
import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.SellGuidance;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.auth.SessionView;
import com.flipcopilot.ui.ConnectionCard.Context;
import com.flipcopilot.highlight.BreakEven;
import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Cursor;
import java.awt.Dimension;
import java.awt.Graphics;
import java.awt.Rectangle;
import java.awt.event.MouseAdapter;
import java.awt.event.MouseEvent;
import java.util.ArrayList;
import java.util.List;
import java.util.function.Consumer;
import java.util.function.IntFunction;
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
import javax.swing.SwingConstants;
import javax.swing.Timer;
import javax.swing.plaf.basic.BasicArrowButton;
import javax.swing.plaf.basic.BasicComboBoxUI;
import net.runelite.client.game.ItemManager;
import net.runelite.client.ui.PluginPanel;
import net.runelite.client.util.AsyncBufferedImage;

/**
 * The Sidebar.
 *
 * The panel answers three questions, in this order, and its layout is that
 * order: what should I trade right now (hero), why is it worth a slot (the
 * spread rail and the model's own numbers), and what do I already know about
 * this item (the wiki's live prices and the operator's own last trades).
 * Actions sit at the bottom, where a hand rests, and never move.
 *
 * See {@link PanelTheme} for the colour and font rules every widget here
 * follows -- in particular that blue always means the buy side and orange
 * always means the sell side, matching the in-game overlays.
 *
 * Every {@code show*} method is EDT-only; FlipCopilotPlugin's
 * renderCurrentCandidate() and renderStats() are the only callers and both
 * already hop here via SwingUtilities.invokeLater. The panel holds no state
 * the plugin does not own, with one exception:
 * {@link #showPersonalUnreachable()} only reports the failure and leaves the
 * last good figures standing, because a poll failing while the operator is
 * mid-offer must not blank the numbers they are reading.
 */
public class FlipCopilotPanel extends PluginPanel
{
	/**
	 * Wrap width for the panel's two multi-line strings, in px. Swing's HTML
	 * renderer will not wrap a JLabel without one, and PluginPanel's own
	 * width minus the scroll bar, the panel border, and a card's border and
	 * padding is what is actually left to write in.
	 */
	private static final int TEXT_WRAP_PX = 162;

	/**
	 * Horizontal inset shared by every label/value group in the trade card.
	 * The emphasised block needs padding inside its fill; the plain groups
	 * take the same inset so all four sections' values right-align to a
	 * single column instead of stepping in and out with the fill.
	 */
	private static final int GUTTER_PX = 6;

	/** {@link #shownItemId} before the card has ever drawn an item. */
	private static final int NO_ITEM = -1;
	private static final String PERSONAL_OFFLINE_TEXT = "SERVER OFFLINE — RETRYING";

	/**
	 * The Stats card counts flips only: one buy matched to one sell. The
	 * server pairs them oldest buy first. A sell with no buy to match, such
	 * as loot you cleared out, is not a flip and is not counted here.
	 */
	private static final String FLIPS_ONLY_HELP =
		"This number counts finished flips only. A flip is one buy and then one sell of the same item. "
			+ "The tool does not count a sale of an item you did not buy.";

	@Nullable
	private final ItemManager itemManager;
	@Nullable
	private final TaxConfigCache taxConfigCache;
	/** See the constructor's `heldBuyPrice` parameter. */
	private final IntFunction<Long> heldBuyPrice;

	/**
	 * Only ever visible when the server is unreachable. A healthy connection
	 * is the normal case and gets no badge -- the panel's own numbers are the
	 * evidence it is working.
	 */
	private final JLabel offlineNotice = new JLabel();
	private boolean recommendationsUnreachable;
	private boolean quoteUnreachable;
	private boolean portfolioUnreachable;
	private final JLabel decisionNotice = new JLabel();
	/** Acknowledged evidence the server keeps but does not count; never part of a Flip or an Offer here. */
	private final JLabel unresolvedNotice = new JLabel();

	/** The Plugin-session card and its holder. */
	private final ConnectionCard connectionCard = new ConnectionCard();
	private final JPanel connectionHolder = new JPanel(new BorderLayout());

	/**
	 * Holds exactly one of the trade card or the message card. A CardLayout
	 * would size this to the taller of the two forever, leaving a dead gap
	 * under a short message; swapping the child instead lets the panel
	 * collapse to whatever it is actually showing.
	 */
	private final JPanel body = new JPanel(new BorderLayout());
	private JPanel tradeCard;
	private JPanel messageCard;

	private final JLabel icon = new JLabel();
	private final JLabel eyebrow = new JLabel();
	private final JLabel itemName = new JLabel();
	private final JLabel caveat = new JLabel();
	private final SpreadRail spreadRail = new SpreadRail();

	/**
	 * Shown next to the eyebrow once the last POST /api/recommendations
	 * response's `score_generated_at_ms` is older than {@code
	 * FlipCopilotPlugin.STALE_AFTER_SECONDS} -- a display fact only: it never
	 * dims or hides the numbers themselves, it just tells the operator the
	 * score run behind them is old. {@link #setStale} toggles it; the plugin
	 * recomputes the age on a timer (see FlipCopilotPlugin.renderStaleness)
	 * so the badge can appear even between responses, not only when a fresh
	 * one lands.
	 */
	private final JLabel staleBadge = new JLabel("STALE");

	private final StatRow buyAt = StatRow.of("Buy at",
		"Type this price into your buy offer. The tool picks a price that fills in the buy window.");
	private final StatRow sellAt = StatRow.of("Sell at",
		"Type this price into your sell offer. You place this offer after the buy offer fills.");
	private final StatRow quantity = StatRow.of("Quantity",
		"Buy this many units. The buy limit caps this number. The buy limit is the most you can buy in 4 hours.");
	private final StatRow maxBuyLimit = StatRow.of("Max buy limit",
		"This is the most of this item you can still buy in the next 4 hours. It can be more than the quantity above.");
	private final StatRow totalCost = StatRow.of("Total cost",
		"This is the gold you spend. It is the buy price times the quantity.");

	private final StatRow profitEach = StatRow.of("Profit / ea",
		"This is the gold you make on one unit. The tool takes the sale tax off first.");
	private final StatRow roi = StatRow.of("ROI",
		"This is the profit as a part of the buy price. Example: 4% means you make 4 gp for each 100 gp you spend.");
	private final StatRow expectedProfit = StatRow.of("Expected profit",
		"This is the gold you make on the whole trade. The tool makes this number smaller if an offer can fail to fill.");
	private final StatRow slotRate = StatRow.of("gp / slot-hr",
		"This is the gold one Grand Exchange slot makes in one hour. The tool ranks items by this number. "
			+ "You have only 8 slots, so the slots limit you, not the gold.");

	private final StatRow instaSell = StatRow.of("Insta sell",
		"This is the price you get if you sell the item now. The wiki reports this price.");
	private final StatRow instaBuy = StatRow.of("Insta buy",
		"This is the price you pay if you buy the item now. The wiki reports this price.");
	private final StatRow lastBuy = StatRow.of("Last buy",
		"This is the price you paid the last time you bought this item.");
	private final StatRow lastSell = StatRow.of("Last sell",
		"This is the price you got the last time you sold this item.");
	private final StatRow breakEven = StatRow.of("Break-even",
		"Sell at this price to make no profit and no loss. The plugin uses the sale tax and your buy price. "
			+ "While you hold items from a buy, it uses your last buy price. "
			+ "Otherwise it uses the buy price on this card.");

	private final StatRow statsProfit = StatRow.of("Profit",
		"This is the gold you made in the time range. The tool takes the sale tax off first. " + FLIPS_ONLY_HELP);
	private final StatRow statsFlips = StatRow.of("Flips",
		"This is how many flips finished in the time range. " + FLIPS_ONLY_HELP);
	private final StatRow statsRoi = StatRow.of("ROI",
		"This is the profit as a part of the gold you spent. Example: 4% means you made 4 gp for each 100 gp you spent. "
			+ FLIPS_ONLY_HELP);

	/** Explains an empty or unavailable card; hidden as soon as there are numbers. */
	private final JLabel statsNote = new JLabel();

	private final JComboBox<StatsWindow> statsPicker = new JComboBox<>(StatsWindow.values());

	/**
	 * The round trip the shortlist is asked for. It sits in the actions row
	 * beside Refresh, not in the Stats card's header, because it changes what
	 * the trade card is showing -- it is part of the ask, not a way of reading
	 * back what already happened.
	 */
	private final JComboBox<TradeHorizonTier> tierPicker = new JComboBox<>(TradeHorizonTier.values());

	/**
	 * True while {@link #showStats} is setting the picker's selection, so the
	 * plugin's own render does not bounce back through the listener as if the
	 * operator had chosen the range.
	 */
	private boolean settingWindow;

	/** {@link #settingWindow}'s counterpart for {@link #tierPicker}. */
	private boolean settingTier;

	private final JLabel messageTitle = new JLabel("", SwingConstants.CENTER);
	private final JLabel messageBody = new JLabel("", SwingConstants.CENTER);
	/**
	 * The message card's access remedies ({@link AccessGuide}), at most two.
	 * Like the connection card's buttons they only open the website; they
	 * never touch the game.
	 */
	private final JButton[] remedyButtons = {flatButton(""), flatButton("")};
	private final AccessGuide.Remedy[] shownRemedies = new AccessGuide.Remedy[2];
	private Consumer<AccessGuide.Remedy> remedyAction = remedy -> { };

	/**
	 * The billing notice beside advice the Character keeps (a pending or
	 * failed payment, or renewal grace), with its one remedy.
	 */
	private final JPanel billingNotice = new JPanel(new BorderLayout(0, 4));
	private final JLabel billingNoticeText = new JLabel();
	private final JButton billingNoticeButton = flatButton("");
	@Nullable
	private AccessGuide.Remedy billingNoticeRemedy;

	private final JLabel fillHint = new JLabel();
	private final JButton skipButton;
	private final JButton refreshButton;

	/** Item id currently drawn in the trade card, so a repaint of the same item does not reload its sprite. */
	private int shownItemId = NO_ITEM;

	private final Runnable onPanelOpened;

	public FlipCopilotPanel(Runnable onSkip, Consumer<StatsWindow> onWindowChanged,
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
	 *                       card. The panel holds no flip data of its own, so
	 *                       the plugin answers by slicing its ledger and
	 *                       calling {@link #showStats} back.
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
	 *                       null. Break-even shows only while it is non-null
	 *                       for the item on the card. Called on the EDT, so
	 *                       it must be safe to read from there.
	 */
	public FlipCopilotPanel(Runnable onSkip, Runnable onRefresh, Consumer<StatsWindow> onWindowChanged,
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
		getWrappedPanel().setBackground(PanelTheme.INK);

		skipButton = flatButton("Skip");
		skipButton.setToolTipText(PanelTheme.tooltip(
			"Do not trade this item right now. The tool will not suggest it again this session, "
				+ "and shows you the next best item instead."));
		skipButton.addActionListener(e -> onSkip.run());

		refreshButton = flatButton("Refresh");
		refreshButton.setToolTipText(PanelTheme.tooltip(
			"Ask the server for a fresh shortlist now, instead of waiting for the next automatic check."));
		refreshButton.addActionListener(e -> onRefresh.run());

		connectionHolder.setOpaque(false);
		connectionHolder.setBorder(PanelTheme.pad(0, 0, 6, 0));
		connectionHolder.add(connectionCard, BorderLayout.CENTER);
		connectionHolder.setVisible(false);

		JPanel column = new JPanel();
		column.setLayout(new BoxLayout(column, BoxLayout.Y_AXIS));
		column.setOpaque(false);
		column.add(row(connectionHolder));
		column.add(buildOfflineNotice());
		unresolvedNotice.setFont(PanelTheme.EYEBROW);
		unresolvedNotice.setForeground(PanelTheme.DIM);
		unresolvedNotice.setToolTipText(PanelTheme.tooltip("This is the number of Offer observations "
			+ "that the server keeps but does not count. They are not in your Flips. They do not change your "
			+ "Offers or your totals. A copy stays on this computer."));
		unresolvedNotice.setVisible(false);
		column.add(row(unresolvedNotice));
		column.add(buildDecisionNotice());
		column.add(buildBillingNotice());
		column.add(row(body));
		column.add(Box.createVerticalStrut(6));
		column.add(buildActions(onTierChanged));
		column.add(Box.createVerticalStrut(6));
		column.add(buildStatsCard(onWindowChanged));

		body.setOpaque(false);
		body.setAlignmentX(Component.LEFT_ALIGNMENT);
		tradeCard = buildTradeCard();
		messageCard = buildMessageCard();

		add(column, BorderLayout.NORTH);

		setConnected(true);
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
	// Public API -- one method per state FlipCopilotPlugin can be in.
	// ------------------------------------------------------------------

	/** The item currently pinned to the trade card (see FlipCopilotPlugin's RecommendationSession). */
	public void showCandidate(ShortlistItem item)
	{
		setConnected(true);
		renderTrade(view(item), "Recommended buy", PanelTheme.BID,
			"The tool ranks this item first of the ones you have not skipped. Open a buy offer for it.");
	}

	/**
	 * Shown for the pinned candidate once it has dropped out of the live
	 * POST /api/recommendations response -- the card stays on screen even
	 * then, so FlipCopilotPlugin fetches an on-demand
	 * GET /api/quote/{item_id} for it instead (the same mechanism
	 * {@link #showViewingQuote} uses), which also carries the item's
	 * `rejected` reason if it now fails a filter -- shown as the caveat, not
	 * a reason to hide the card.
	 */
	public void showCandidateFromQuote(ItemQuote quote)
	{
		setConnected(true);
		renderTrade(view(quote), "Recommended buy", PanelTheme.BID,
			"The tool ranked this item first. Its price or a filter has since moved, so these numbers are a fresh, on-demand quote.");
	}

	public void showNoCandidates()
	{
		setConnected(true);
		showMessage("Nothing worth a slot", "The latest shortlist came back empty. It refreshes every few minutes.");
	}

	/** Shown instead of {@link #showNoCandidates} when every GE slot already holds an open offer, so gold left over is not the blocker. */
	public void showAllSlotsFilled()
	{
		setConnected(true);
		showMessage("All slots filled", "Every Grand Exchange slot has an open offer. Wait for one to finish or cancel one to free a slot.");
	}

	/**
	 * Shown instead of {@link #showCandidate} while the player has an Offer
	 * Setup screen open for a shortlisted item -- lets them see that item's
	 * numbers while they are actually looking at it, in place of whichever
	 * candidate the skip pointer happens to be sitting on.
	 * {@link com.flipcopilot.FlipCopilotPlugin} switches back to showCandidate
	 * once the offer screen closes.
	 */
	public void showViewingCandidate(ShortlistItem item)
	{
		setConnected(true);
		renderTrade(view(item), "Open offer", PanelTheme.GOLD,
			"You have an offer screen open for this item. The panel shows this item, not the ranked one.");
	}

	/**
	 * Same as {@link #showViewingCandidate}, but for an open offer whose item
	 * is not in the current shortlist -- {@link com.flipcopilot.FlipCopilotPlugin}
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
		setConnected(true);
		renderTrade(view(quote), "Open offer", PanelTheme.GOLD,
			"You have an offer screen open for this item. The item is not in the shortlist, so the tool priced it on demand.");
	}

	/** Shown for {@link #showViewingQuote}'s item while its GET /api/quote/{item_id} fetch is still in flight. */
	public void showViewingQuoteLoading(int itemId)
	{
		showMessage("Pricing item #" + itemId, "Fetching a suggested price.");
	}

	/** Shown for {@link #showViewingQuote}'s item when no Quote can be shown for it, saying why. */
	public void showViewingQuoteUnavailable(int itemId, PersonalQuotes.Failure why)
	{
		String detail;
		switch (why)
		{
			case NOT_ASKABLE:
				detail = "It cannot be priced with your current coins and free slots.";
				break;
			case REFUSED:
				detail = "The server has no price for this item.";
				break;
			default:
				detail = "The server did not return a quote. Check that the server is reachable.";
				break;
		}
		showMessage("No price for item #" + itemId, detail);
	}

	/**
	 * Shows the offline notice and leaves the card alone -- the numbers on
	 * screen are the last good ones and stay readable while the server is
	 * down. Only a panel that never had a candidate falls back to the message
	 * state.
	 */
	public void showPersonalUnreachable()
	{
		recommendationsUnreachable = true;
		showPersonalOfflineNotice();
	}

	/** A failed Quote keeps the shared notice visible until a Quote succeeds. */
	public void showQuoteUnreachable()
	{
		quoteUnreachable = true;
		showPersonalOfflineNotice();
	}

	/** A failed last-buy or Flips read keeps the shared notice visible until one succeeds. */
	public void showPortfolioUnreachable()
	{
		portfolioUnreachable = true;
		showPersonalOfflineNotice();
	}

	public void clearPortfolioUnreachable()
	{
		portfolioUnreachable = false;
		setConnected(true);
	}

	private void showPersonalOfflineNotice()
	{
		offlineNotice.setText(PERSONAL_OFFLINE_TEXT);
		offlineNotice.setToolTipText(PanelTheme.tooltip(
			"The Account server did not answer. The plugin will retry. The numbers below get old."));
		setConnected(false);
		if (shownItemId == NO_ITEM)
		{
			showMessage("Server unreachable", "The server did not answer. This panel fills in on its own.");
		}
	}

	/** A current recommendation or a session reset ends the Recommendations outage. */
	public void clearPersonalUnreachable()
	{
		recommendationsUnreachable = false;
		setConnected(true);
	}

	public void clearQuoteUnreachable()
	{
		quoteUnreachable = false;
		setConnected(true);
	}

	/**
	 * Shown instead of a candidate while no Account is connected. The connection
	 * card above carries the button that fixes it, or says the Server address
	 * is not set.
	 */
	public void showNotConnected()
	{
		setConnected(true);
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
		showMessage("Confirm Character", "Use Confirm on website in the Connection card, then return to RuneLite. Use Check character if this does not change.");
	}

	public void showInactiveCharacter()
	{
		showMessage("Character access inactive", "Manage this Character's slot on the website. The Connection card explains its status.");
	}

	/**
	 * Replaces advice with what the Character's access needs, and offers the
	 * guide's remedies.
	 */
	public void showAccessGuide(AccessGuide guide)
	{
		showMessage(guide.title, escape(guide.body));
		for (int i = 0; i < remedyButtons.length; i++)
		{
			AccessGuide.Remedy remedy = i < guide.remedies.size() ? guide.remedies.get(i) : null;
			shownRemedies[i] = remedy;
			remedyButtons[i].setVisible(remedy != null);
			if (remedy != null)
			{
				remedyButtons[i].setText(remedy.label);
				remedyButtons[i].setToolTipText(PanelTheme.tooltip(remedy.help));
			}
		}
	}

	/** Shows {@code notice} above the advice it leaves in place; null hides it. */
	public void showBillingNotice(@Nullable AccessGuide notice)
	{
		billingNotice.setVisible(notice != null);
		billingNoticeRemedy = notice == null || notice.remedies.isEmpty() ? null : notice.remedies.get(0);
		if (notice != null)
		{
			billingNoticeText.setText(wrapped(escape(notice.body)));
			billingNoticeText.setToolTipText(PanelTheme.tooltip(notice.body));
		}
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

	/**
	 * The Free allowance is spent and buys counted against it still need a
	 * sell: one line per item, with no buy price or quantity, so the card can
	 * finish those trades but never start another.
	 */
	public void showSellGuidance(List<SellGuidance> guidance)
	{
		StringBuilder lines = new StringBuilder();
		for (SellGuidance g : guidance)
		{
			if (lines.length() > 0)
			{
				lines.append("<br>");
			}
			String name = escape(g.name());
			if (g.units() > 0)
			{
				lines.append("Sell ").append(PanelTheme.exact(g.units())).append(" ").append(name);
				if (g.sell() != null)
				{
					lines.append(" at ").append(PanelTheme.exact(g.sell())).append(" gp");
				}
			}
			if (g.activeBuyOffers() > 0)
			{
				if (g.units() > 0)
				{
					lines.append("<br>");
				}
				lines.append("Sell ").append(name).append(" when its buy offer fills");
			}
		}
		showMessage("Finish your trades", lines.toString());
	}


	/**
	 * Says the server refused to save a Decision. {@code reason} is one plain
	 * sentence for the tooltip. Shown until {@link #clearDecisionNotice()}.
	 */
	public void showDecisionNotice(String reason)
	{
		decisionNotice.setToolTipText(PanelTheme.tooltip(reason
			+ " The recommendation you acted on is not affected. The notice goes away on the next recommendation."));
		decisionNotice.setVisible(true);
	}

	public void clearDecisionNotice()
	{
		decisionNotice.setVisible(false);
	}

	/**
	 * Draws one time range's realized flip performance in the Stats card.
	 *
	 * The card is independent of the trade card above it: a shortlist poll
	 * never touches these rows, and these rows never blank the candidate. So
	 * this method also owns the picker's selection, which lets the plugin
	 * restore the range after a rebuild without the operator's pick and the
	 * plugin's render fighting each other.
	 */
	public void showStats(StatsWindow window, StatsView view)
	{
		setStatsRange(window);

		if (view.isEmpty())
		{
			// Zeroes here would claim the operator flipped and made nothing.
			// No flip closed in this range at all, which is a different fact.
			statsProfit.set("—", PanelTheme.DIM);
			statsFlips.set("0", PanelTheme.DIM);
			statsRoi.set("—", PanelTheme.DIM);
			setStatsNote("No flip finished in this range.");
			return;
		}

		statsProfit.set(PanelTheme.compact(view.profit) + " gp", PanelTheme.signColor(view.profit));
		statsFlips.set(PanelTheme.exact(view.flips), PanelTheme.TEXT);
		Double roi = view.roi();
		if (roi == null)
		{
			statsRoi.set("—", PanelTheme.DIM);
		}
		else
		{
			statsRoi.set(PanelTheme.percent(roi), PanelTheme.signColor(roi));
		}
		setStatsNote(null);
	}

	/**
	 * Moves the picker without firing the operator's own callback, so the
	 * plugin can restore a remembered range at startup (and keep the control
	 * honest on every redraw) without that looking like a fresh pick.
	 */
	public void setStatsRange(StatsWindow window)
	{
		settingWindow = true;
		try
		{
			statsPicker.setSelectedItem(window);
		}
		finally
		{
			settingWindow = false;
		}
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

	private void setStatsNote(@Nullable String text)
	{
		statsNote.setVisible(text != null);
		if (text != null)
		{
			statsNote.setText(wrapped(text));
		}
	}

	/** Where the session card's buttons go. Each must hand its work off the EDT at once. */
	public void setSessionActions(ConnectionCard.Actions actions)
	{
		connectionCard.setActions(actions);
	}

	/** Draws the Plugin session: which Account and Linked device this RuneLite feeds. EDT only. */
	public void showSession(SessionView view)
	{
		connectionCard.show(view);
		connectionHolder.setVisible(true);
		revalidate();
		repaint();
	}

	/** Names the logged-in Character on the session card, or none. EDT only. */
	public void showCharacter(@Nullable CharacterDetection detection)
	{
		connectionCard.showCharacter(detection);
		revalidate();
		repaint();
	}

	/** The shown Character's access as the server last answered it. EDT only. */
	public void showAccess(@Nullable CharacterAccess access)
	{
		connectionCard.showAccess(access);
		revalidate();
		repaint();
	}

	public void showGameContext(Context context)
	{
		connectionCard.showGameContext(context);
		revalidate();
		repaint();
	}

	/** Labels the Skip button and the fill caption with their configured hotkeys; pass null for an unset keybind. */
	public void setHotkeys(@Nullable String skipKey, @Nullable String fillKey)
	{
		skipButton.setText(skipKey == null ? "Skip" : "Skip  " + skipKey);
		// Filling is hotkey-only. With no button to point at, this caption is
		// the only place the operator learns the key, so it states the whole
		// rule: open a box first, then press it.
		fillHint.setText(wrapped(fillKey == null
			? "Set a fill hotkey in the plugin config to fill prices."
			: "Press " + fillKey + " to fill an open price or quantity box."));
	}

	/** Shows how old the server's shortlist is, from POST /api/recommendations' `score_generated_at_ms`. */
	public void setShortlistAge(@Nullable Double generatedAtEpochSeconds)
	{
		itemName.setToolTipText(PanelTheme.tooltip(generatedAtEpochSeconds == null
			? "The server has not made a shortlist yet."
			: "The server made this shortlist " + PanelTheme.age(generatedAtEpochSeconds) + "."));
	}

	/**
	 * Toggles the "STALE" badge next to the eyebrow -- see
	 * {@link #staleBadge}'s field comment. Purely a display fact: it never
	 * touches the numbers or removes the card, only marks them as coming
	 * from an old score run.
	 */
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
	 * @param kickerColor blue for a recommendation, gold for an open offer.
	 * @param kickerHelp  the eyebrow's tooltip, in Simplified Technical English.
	 */
	private void renderTrade(TradeView view, String kicker, Color kickerColor, String kickerHelp)
	{
		if (view.itemId != shownItemId)
		{
			shownItemId = view.itemId;
			setIcon(view.itemId);
		}

		eyebrow.setText(kicker.toUpperCase());
		eyebrow.setForeground(kickerColor);
		eyebrow.setToolTipText(PanelTheme.tooltip(kickerHelp));
		itemName.setText(view.name);

		List<String> notices = new ArrayList<>();
		if (view.rejected != null)
		{
			notices.add("Unvetted price — this item fails " + view.rejected + ".");
		}
		for (CapacityReason reason : view.capacityReasons)
		{
			notices.add(reason.notice());
		}
		caveat.setVisible(!notices.isEmpty());
		if (!notices.isEmpty())
		{
			caveat.setText(wrapped(String.join(" ", notices)));
		}

		Long breakEvenPrice = breakEvenPrice(view.itemId, view.breakEvenBasis);
		if (view.buy != null && view.sell != null)
		{
			spreadRail.setSpread(view.buy, view.sell, view.instaBuy, view.instaSell, breakEvenPrice);
		}
		else
		{
			spreadRail.clear();
		}

		if (view.buy != null)
		{
			buyAt.set(PanelTheme.exact(view.buy) + " gp", buyRowColor(view.netUnit));
		}
		else
		{
			buyAt.set("—", PanelTheme.DIM);
		}
		if (view.sell != null)
		{
			sellAt.set(PanelTheme.exact(view.sell) + " gp", PanelTheme.ASK);
		}
		else
		{
			sellAt.set("—", PanelTheme.DIM);
		}
		if (view.qty != null)
		{
			quantity.set(PanelTheme.exact(view.qty), PanelTheme.TEXT);
		}
		else
		{
			quantity.set("—", PanelTheme.DIM);
		}
		maxBuyLimit.set(PanelTheme.exact(view.remainingBuyLimit), PanelTheme.TEXT);
		if (view.buy != null && view.qty != null)
		{
			totalCost.set(PanelTheme.compact((long) view.buy * view.qty) + " gp", PanelTheme.GOLD);
		}
		else
		{
			totalCost.set("—", PanelTheme.DIM);
		}

		if (view.netUnit != null)
		{
			profitEach.set(PanelTheme.exact(Math.round(view.netUnit)) + " gp", PanelTheme.signColor(view.netUnit));
		}
		else
		{
			profitEach.set("—", PanelTheme.DIM);
		}
		if (view.netUnit != null && view.buy != null && view.buy > 0)
		{
			roi.set(PanelTheme.percent(view.netUnit / view.buy), PanelTheme.signColor(view.netUnit));
		}
		else
		{
			roi.set("—", PanelTheme.DIM);
		}
		if (view.eProfit != null)
		{
			expectedProfit.set(PanelTheme.compact(Math.round(view.eProfit)) + " gp", PanelTheme.signColor(view.eProfit));
		}
		else
		{
			expectedProfit.set("—", PanelTheme.DIM);
		}
		if (view.score != null)
		{
			slotRate.set(PanelTheme.compact(Math.round(view.score)) + " gp", PanelTheme.TEXT);
		}
		else
		{
			slotRate.set("—", PanelTheme.DIM);
		}

		setPrice(instaBuy, view.instaBuy, PanelTheme.ASK);
		setPrice(instaSell, view.instaSell, PanelTheme.BID);
		setPrice(lastBuy, view.lastBuyPrice, PanelTheme.BID);
		setPrice(lastSell, view.lastSellPrice, PanelTheme.ASK);
		// A tax config still loading shows a dash rather than hiding the row.
		breakEven.setVisible(view.breakEvenBasis != null);
		setPrice(breakEven, breakEvenPrice, PanelTheme.EVEN);

		setBody(tradeCard);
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

	/** A known price in its side's colour; an unknown one as a dim dash. */
	private static void setPrice(StatRow row, @Nullable Number price, Color known)
	{
		row.set(price == null ? "—" : PanelTheme.exact(price.longValue()), price == null ? PanelTheme.DIM : known);
	}

	private static String escape(String text)
	{
		return text.replace("&", "&amp;").replace("<", "&lt;").replace(">", "&gt;");
	}

	private void showMessage(String title, String direction)
	{
		for (JButton remedy : remedyButtons)
		{
			remedy.setVisible(false);
		}
		messageTitle.setText(title);
		messageBody.setText("<html><div style='text-align:center;width:" + TEXT_WRAP_PX + "px'>"
			+ direction + "</div></html>");
		setBody(messageCard);
	}

	/**
	 * How many of the connected partition's Offer observations the server
	 * retained without counting them. Zero hides the notice.
	 */
	public void showUnresolvedEvidence(int count)
	{
		unresolvedNotice.setText(count + " RETAINED, NOT COUNTED");
		unresolvedNotice.setVisible(count > 0);
	}

	private void setBody(JPanel card)
	{
		if (body.getComponentCount() == 1 && body.getComponent(0) == card)
		{
			return;
		}
		body.removeAll();
		body.add(card, BorderLayout.CENTER);
		body.revalidate();
		body.repaint();
	}

	private void setConnected(boolean connected)
	{
		offlineNotice.setVisible(recommendationsUnreachable || quoteUnreachable || portfolioUnreachable || !connected);
	}

	private void setIcon(int itemId)
	{
		icon.setIcon(null);
		if (itemManager == null)
		{
			return;
		}
		AsyncBufferedImage image = itemManager.getImage(itemId);
		if (image != null)
		{
			image.addTo(icon);
		}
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
		decisionNotice.setFont(PanelTheme.EYEBROW);
		decisionNotice.setForeground(PanelTheme.LOSS);
		decisionNotice.setText("DECISION NOT SAVED");
		decisionNotice.setBorder(PanelTheme.pad(0, 2, 6, 2));
		decisionNotice.setVisible(false);
		return row(decisionNotice);
	}

	private JPanel buildBillingNotice()
	{
		billingNoticeText.setFont(PanelTheme.SMALL);
		billingNoticeText.setForeground(PanelTheme.TEXT);
		billingNoticeButton.addActionListener(e -> {
			if (billingNoticeRemedy != null)
			{
				remedyAction.accept(billingNoticeRemedy);
			}
		});
		JPanel action = new JPanel(new BorderLayout());
		action.setOpaque(false);
		action.add(billingNoticeButton, BorderLayout.WEST);
		billingNotice.setBackground(PanelTheme.CARD);
		billingNotice.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(PanelTheme.EDGE), PanelTheme.pad(6, 6, 6, 6)));
		billingNotice.add(billingNoticeText, BorderLayout.CENTER);
		billingNotice.add(action, BorderLayout.SOUTH);
		billingNotice.setVisible(false);
		JPanel holder = row(billingNotice);
		holder.setBorder(PanelTheme.pad(0, 0, 6, 0));
		return holder;
	}

	private JPanel buildOfflineNotice()
	{
		offlineNotice.setFont(PanelTheme.EYEBROW);
		offlineNotice.setForeground(PanelTheme.LOSS);
		offlineNotice.setText(PERSONAL_OFFLINE_TEXT);
		offlineNotice.setToolTipText(PanelTheme.tooltip(
			"The Account server did not answer. The plugin will retry. The numbers below get old."));
		offlineNotice.setBorder(PanelTheme.pad(0, 2, 6, 2));
		offlineNotice.setVisible(false);
		return row(offlineNotice);
	}

	private JPanel buildTradeCard()
	{
		icon.setPreferredSize(new Dimension(36, 32));
		icon.setVerticalAlignment(SwingConstants.CENTER);

		eyebrow.setFont(PanelTheme.EYEBROW);
		itemName.setFont(PanelTheme.HERO);
		itemName.setForeground(PanelTheme.TEXT);

		staleBadge.setFont(PanelTheme.EYEBROW);
		staleBadge.setForeground(PanelTheme.LOSS);
		staleBadge.setToolTipText(PanelTheme.tooltip(
			"The server has not made a new shortlist in a while. These prices are older than usual."));
		staleBadge.setVisible(false);

		JPanel eyebrowRow = new JPanel(new BorderLayout());
		eyebrowRow.setOpaque(false);
		eyebrowRow.add(eyebrow, BorderLayout.WEST);
		eyebrowRow.add(staleBadge, BorderLayout.EAST);

		JPanel headings = new JPanel();
		headings.setLayout(new BoxLayout(headings, BoxLayout.Y_AXIS));
		headings.setOpaque(false);
		headings.add(row(eyebrowRow));
		headings.add(row(itemName));

		JPanel hero = new JPanel(new BorderLayout(8, 0));
		hero.setOpaque(false);
		hero.add(icon, BorderLayout.WEST);
		hero.add(headings, BorderLayout.CENTER);

		caveat.setFont(PanelTheme.SMALL);
		caveat.setForeground(PanelTheme.EVEN);
		caveat.setToolTipText(PanelTheme.tooltip(
			"This item fails one of the tool's checks. The tool still gives you a price. "
				+ "The price is a guide only. Do not read it as a recommendation."));
		caveat.setVisible(false);

		JPanel card = new JPanel();
		card.setLayout(new BoxLayout(card, BoxLayout.Y_AXIS));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(PanelTheme.card());
		card.add(row(hero));
		card.add(row(caveat));
		card.add(Box.createVerticalStrut(6));
		card.add(sectionHeader("Spread",
			"The bar shows the gap you try to capture. You buy at the blue end. You sell at the orange end."));
		card.add(row(spreadRail));
		card.add(Box.createVerticalStrut(6));
		card.add(statBlock(buyAt, sellAt, quantity, maxBuyLimit, totalCost));
		card.add(Box.createVerticalStrut(8));
		card.add(sectionHeader("If it fills",
			"These numbers apply only after both offers fill. They are estimates, not a promise."));
		card.add(group(profitEach, roi, expectedProfit, slotRate));
		card.add(Box.createVerticalStrut(8));
		card.add(sectionHeader("Wiki, right now",
			"These are the last prices the item traded at. The OSRS wiki reports them. They are not the tool's suggestion."));
		// Low price first, then high -- the same order as "Buy at" over "Sell
		// at" above and as the Spread Rail's left-to-right run, so a price
		// never changes sides as the eye moves down the card. Insta sell is
		// the low one: it is what a buyer will pay you right now.
		card.add(group(instaSell, instaBuy));
		card.add(Box.createVerticalStrut(8));
		card.add(sectionHeader("Your trades",
			"These are your own last offers for this item. The plugin reads them from your server's offer history."));
		card.add(group(lastBuy, lastSell, breakEven));

		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		return card;
	}

	private JPanel buildMessageCard()
	{
		messageTitle.setFont(PanelTheme.VALUE_BOLD);
		messageTitle.setForeground(PanelTheme.TEXT);
		messageBody.setFont(PanelTheme.SMALL);
		messageBody.setForeground(PanelTheme.DIM);

		JPanel card = new JPanel();
		card.setLayout(new BoxLayout(card, BoxLayout.Y_AXIS));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(20, 8, 20, 8)));
		messageTitle.setAlignmentX(Component.CENTER_ALIGNMENT);
		messageBody.setAlignmentX(Component.CENTER_ALIGNMENT);
		card.add(messageTitle);
		card.add(Box.createVerticalStrut(6));
		card.add(messageBody);
		for (int i = 0; i < remedyButtons.length; i++)
		{
			int index = i;
			remedyButtons[i].setAlignmentX(Component.CENTER_ALIGNMENT);
			remedyButtons[i].addActionListener(e -> {
				if (shownRemedies[index] != null)
				{
					remedyAction.accept(shownRemedies[index]);
				}
			});
			remedyButtons[i].setVisible(false);
			card.add(Box.createVerticalStrut(8));
			card.add(remedyButtons[i]);
		}

		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		return card;
	}

	/**
	 * Skip and Refresh are the panel's only buttons -- both read-only requests
	 * to the server, never a write. Filling a price or a quantity stays
	 * hotkey-only on purpose: a button that writes into a live Grand Exchange
	 * box is one stray click away from a real offer, and the hotkey already
	 * requires the operator to have opened the box first.
	 */
	private JPanel buildActions(Consumer<TradeHorizonTier> onTierChanged)
	{
		fillHint.setFont(PanelTheme.SMALL);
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
		buttonRow.add(skipButton);
		buttonRow.add(Box.createHorizontalStrut(6));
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
	 * Realized performance over the picked time range. The card owns no data:
	 * the plugin holds the ledger of matched flips and answers the picker by
	 * calling {@link #showStats} back, the same division of labour the Skip
	 * button already follows.
	 */
	private JPanel buildStatsCard(Consumer<StatsWindow> onWindowChanged)
	{
		statsProfit.setPending();
		statsFlips.setPending();
		statsRoi.setPending();

		statsNote.setFont(PanelTheme.SMALL);
		statsNote.setForeground(PanelTheme.TBD);
		statsNote.setText(wrapped("Reading your flip log."));

		stylePicker(statsPicker,
			"Pick the time range for the numbers above. Session means since you logged in.");
		// The plugin calls setStatsRange() with the remembered range straight
		// after construction; this only keeps the control from opening on
		// whichever range happens to be first in the enum before that lands.
		statsPicker.setSelectedItem(StatsWindow.SESSION);
		statsPicker.addActionListener(e -> {
			if (settingWindow)
			{
				return;
			}
			Object picked = statsPicker.getSelectedItem();
			if (picked instanceof StatsWindow)
			{
				onWindowChanged.accept((StatsWindow) picked);
			}
		});

		JPanel card = new JPanel();
		card.setLayout(new BoxLayout(card, BoxLayout.Y_AXIS));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(PanelTheme.card());
		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		card.add(buildStatsHeader());
		card.add(group(statsProfit, statsFlips, statsRoi));
		card.add(Box.createVerticalStrut(4));
		card.add(row(statsNote));
		return card;
	}

	/** The card's title and its range picker, on one line. */
	private JPanel buildStatsHeader()
	{
		JLabel header = new JLabel("STATS");
		header.setFont(PanelTheme.EYEBROW);
		header.setForeground(PanelTheme.DIM);
		header.setToolTipText(PanelTheme.tooltip(
			"This is what your finished flips made. Pick a time range on the right. " + FLIPS_ONLY_HELP));

		JPanel line = new JPanel(new BorderLayout());
		line.setOpaque(false);
		line.setBorder(PanelTheme.pad(0, GUTTER_PX, 3, GUTTER_PX));
		line.add(header, BorderLayout.WEST);
		line.add(statsPicker, BorderLayout.EAST);
		return row(line);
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
		picker.setFont(PanelTheme.SMALL);
		picker.setForeground(PanelTheme.TEXT);
		picker.setBackground(PanelTheme.RAISED);
		picker.setOpaque(true);
		picker.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(1, 4, 1, 2)));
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
				setFont(PanelTheme.SMALL);
				// index == -1 is the closed control itself, which must never
				// look hovered; the highlight belongs to the open list only.
				boolean highlighted = isSelected && index >= 0;
				setBackground(highlighted ? PanelTheme.EDGE : PanelTheme.RAISED);
				setForeground(highlighted ? PanelTheme.GOLD : PanelTheme.TEXT);
				setBorder(PanelTheme.pad(1, 4, 1, 4));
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
		group.setBorder(PanelTheme.pad(0, GUTTER_PX, 0, GUTTER_PX));
		for (StatRow row : rows)
		{
			group.add(row);
		}
		return group;
	}

	/**
	 * The one emphasised group: the numbers the operator is about to type into
	 * a prompt. It keeps the same gutter as a plain group, so filling it does
	 * not move its values out of the column.
	 */
	private static JPanel statBlock(StatRow... rows)
	{
		JPanel block = group(rows);
		block.setOpaque(true);
		block.setBackground(PanelTheme.RAISED);
		block.setBorder(PanelTheme.pad(6, GUTTER_PX, 6, GUTTER_PX));
		return block;
	}

	private static JPanel sectionHeader(String text, String help)
	{
		JLabel header = new JLabel(text.toUpperCase());
		header.setFont(PanelTheme.EYEBROW);
		header.setForeground(PanelTheme.DIM);
		header.setToolTipText(PanelTheme.tooltip(help));
		header.setBorder(PanelTheme.pad(0, GUTTER_PX, 3, GUTTER_PX));
		return row(header);
	}

	private static JButton flatButton(String text)
	{
		JButton button = new JButton(text);
		button.setFont(PanelTheme.VALUE);
		button.setForeground(PanelTheme.TEXT);
		button.setBackground(PanelTheme.RAISED);
		button.setBorder(BorderFactory.createCompoundBorder(
			BorderFactory.createLineBorder(PanelTheme.EDGE),
			PanelTheme.pad(5, 4, 5, 4)));
		button.setFocusPainted(false);
		button.setCursor(new Cursor(Cursor.HAND_CURSOR));
		button.addMouseListener(new MouseAdapter()
		{
			@Override
			public void mouseEntered(MouseEvent e)
			{
				button.setBackground(PanelTheme.EDGE);
				button.setForeground(PanelTheme.GOLD);
			}

			@Override
			public void mouseExited(MouseEvent e)
			{
				button.setBackground(PanelTheme.RAISED);
				button.setForeground(PanelTheme.TEXT);
			}
		});
		return button;
	}

	/** Swing will not wrap a JLabel without an explicit width; this supplies one. */
	private static String wrapped(String text)
	{
		return "<html><div style='width:" + TEXT_WRAP_PX + "px'>" + text + "</div></html>";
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
