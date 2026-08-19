package com.flipcopilot.ui;

import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.ShortlistItem;
import com.flipcopilot.api.TaxConfig;
import com.flipcopilot.api.TaxConfigCache;
import com.flipcopilot.highlight.BreakEven;
import java.awt.BorderLayout;
import java.awt.Color;
import java.awt.Component;
import java.awt.Cursor;
import java.awt.Dimension;
import java.awt.event.MouseAdapter;
import java.awt.event.MouseEvent;
import javax.annotation.Nullable;
import javax.swing.BorderFactory;
import javax.swing.Box;
import javax.swing.BoxLayout;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.SwingConstants;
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
 * renderCurrentCandidate() is the single caller and already hops here via
 * SwingUtilities.invokeLater. The panel holds no state the plugin does not
 * own, with one exception: {@link #showShortlistUnreachable()} only shows the
 * offline notice and leaves the last good card standing, because a poll
 * failing while the operator is mid-offer must not blank the numbers they are
 * reading.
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

	private static final String SESSION_HELP =
		"The plugin does not read your flip log yet. This number is not live.";

	@Nullable
	private final ItemManager itemManager;
	@Nullable
	private final TaxConfigCache taxConfigCache;

	/**
	 * Only ever visible when the server is unreachable. A healthy connection
	 * is the normal case and gets no badge -- the panel's own numbers are the
	 * evidence it is working.
	 */
	private final JLabel offlineNotice = new JLabel();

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

	private final StatRow buyAt = StatRow.of("Buy at",
		"Type this price into your buy offer. The tool picks a price that fills in the buy window.");
	private final StatRow sellAt = StatRow.of("Sell at",
		"Type this price into your sell offer. You place this offer after the buy offer fills.");
	private final StatRow quantity = StatRow.of("Quantity",
		"Buy this many units. The buy limit caps this number. The buy limit is the most you can buy in 4 hours.");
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

	private final StatRow instaBuy = StatRow.of("Insta buy",
		"This is the price you pay if you buy the item now. The wiki reports this price.");
	private final StatRow instaSell = StatRow.of("Insta sell",
		"This is the price you get if you sell the item now. The wiki reports this price.");
	private final StatRow lastBuy = StatRow.of("Last buy",
		"This is the price you paid the last time you bought this item.");
	private final StatRow lastSell = StatRow.of("Last sell",
		"This is the price you got the last time you sold this item.");
	private final StatRow breakEven = StatRow.of("Break-even",
		"Sell at this price to make no profit and no loss. The plugin uses your last buy price and the sale tax.");

	private final StatRow sessionProfit = StatRow.of("Profit", SESSION_HELP);
	private final StatRow sessionFlips = StatRow.of("Flips", SESSION_HELP);
	private final StatRow sessionRoi = StatRow.of("ROI", SESSION_HELP);

	private final JLabel messageTitle = new JLabel("", SwingConstants.CENTER);
	private final JLabel messageBody = new JLabel("", SwingConstants.CENTER);

	private final JLabel fillHint = new JLabel();
	private final JButton skipButton;

	/** Item id currently drawn in the trade card, so a repaint of the same item does not reload its sprite. */
	private int shownItemId = NO_ITEM;

	public FlipCopilotPanel(Runnable onSkip)
	{
		this(onSkip, null, null);
	}

	/**
	 * @param itemManager    resolves item sprites; null degrades to a card with
	 *                       no icon rather than failing (the dev launcher and
	 *                       any headless construction pass null).
	 * @param taxConfigCache supplies the break-even row; null, or a cache the
	 *                       startup fetch has not filled yet, renders that one
	 *                       row as unknown.
	 */
	public FlipCopilotPanel(Runnable onSkip, @Nullable ItemManager itemManager,
		@Nullable TaxConfigCache taxConfigCache)
	{
		super();
		this.itemManager = itemManager;
		this.taxConfigCache = taxConfigCache;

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
			"Show the next item in the shortlist. The plugin goes back to the first item when a new shortlist arrives."));
		skipButton.addActionListener(e -> onSkip.run());

		JPanel column = new JPanel();
		column.setLayout(new BoxLayout(column, BoxLayout.Y_AXIS));
		column.setOpaque(false);
		column.add(buildOfflineNotice());
		column.add(row(body));
		column.add(Box.createVerticalStrut(6));
		column.add(buildActions());
		column.add(Box.createVerticalStrut(6));
		column.add(buildSessionCard());

		body.setOpaque(false);
		body.setAlignmentX(Component.LEFT_ALIGNMENT);
		tradeCard = buildTradeCard();
		messageCard = buildMessageCard();

		add(column, BorderLayout.NORTH);

		setConnected(true);
		showMessage("Waiting for a shortlist", "Start `flip web`, then open the Grand Exchange.");
	}

	// ------------------------------------------------------------------
	// Public API -- one method per state FlipCopilotPlugin can be in.
	// ------------------------------------------------------------------

	/** The candidate the skip pointer is currently on. */
	public void showCandidate(ShortlistItem item)
	{
		setConnected(true);
		renderTrade(TradeView.of(item), "Recommended buy", PanelTheme.BID,
			"The tool ranks this item first of the ones you have not skipped. Open a buy offer for it.");
	}

	public void showNoCandidates()
	{
		setConnected(true);
		showMessage("Nothing worth a slot", "The latest shortlist came back empty. It refreshes every few minutes.");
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
		renderTrade(TradeView.of(item), "Open offer", PanelTheme.GOLD,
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
	 * vetted recommendation.
	 */
	public void showViewingQuote(ItemQuote quote)
	{
		setConnected(true);
		if (!quote.hasQuote())
		{
			showMessage(quote.getName(), "No suggested price. There is not enough recent price history for this item.");
			return;
		}
		renderTrade(TradeView.of(quote), "Open offer", PanelTheme.GOLD,
			"You have an offer screen open for this item. The item is not in the shortlist, so the tool priced it on demand.");
	}

	/** Shown for {@link #showViewingQuote}'s item while its GET /api/quote/{item_id} fetch is still in flight. */
	public void showViewingQuoteLoading(int itemId)
	{
		showMessage("Pricing item #" + itemId, "Fetching a suggested price.");
	}

	/** Shown for {@link #showViewingQuote}'s item when its GET /api/quote/{item_id} fetch failed (unknown item id, or `flip web` unreachable). */
	public void showViewingQuoteUnavailable(int itemId)
	{
		showMessage("No price for item #" + itemId,
			"The server did not return a quote. Check that `flip web` is running.");
	}

	/**
	 * Shows the offline notice and leaves the card alone -- the numbers on
	 * screen are the last good ones and stay readable while the server is
	 * down. Only a panel that never had a candidate falls back to the message
	 * state.
	 */
	public void showShortlistUnreachable()
	{
		setConnected(false);
		if (shownItemId == NO_ITEM)
		{
			showMessage("Server unreachable", "Run `flip web`, then this panel fills in on its own.");
		}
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

	/** Shows how old the server's shortlist is, from GET /api/live-shortlist's `generated_at`. */
	public void setShortlistAge(@Nullable Double generatedAtEpochSeconds)
	{
		itemName.setToolTipText(PanelTheme.tooltip(generatedAtEpochSeconds == null
			? "The server has not made a shortlist yet."
			: "The server made this shortlist " + PanelTheme.age(generatedAtEpochSeconds) + "."));
	}

	// ------------------------------------------------------------------
	// Rendering
	// ------------------------------------------------------------------

	/**
	 * @param kicker      the eyebrow above the item name -- why this item is on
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

		caveat.setVisible(view.rejected != null);
		if (view.rejected != null)
		{
			caveat.setText(wrapped("Unvetted price — this item fails " + view.rejected + "."));
		}

		Long breakEvenPrice = breakEvenPrice(view.itemId, view.lastBuyPrice);
		spreadRail.setSpread(view.buy, view.sell, view.instaBuy, view.instaSell, breakEvenPrice);

		buyAt.set(PanelTheme.exact(view.buy) + " gp", PanelTheme.BID);
		sellAt.set(PanelTheme.exact(view.sell) + " gp", PanelTheme.ASK);
		quantity.set(PanelTheme.exact(view.qty), PanelTheme.TEXT);
		totalCost.set(PanelTheme.compact((long) view.buy * view.qty) + " gp", PanelTheme.GOLD);

		profitEach.set(PanelTheme.exact(Math.round(view.netUnit)) + " gp", PanelTheme.signColor(view.netUnit));
		roi.set(view.buy > 0 ? PanelTheme.percent(view.netUnit / view.buy) : "—", PanelTheme.signColor(view.netUnit));
		expectedProfit.set(PanelTheme.compact(Math.round(view.eProfit)) + " gp", PanelTheme.signColor(view.eProfit));
		slotRate.set(PanelTheme.compact(Math.round(view.score)) + " gp", PanelTheme.TEXT);

		setPrice(instaBuy, view.instaBuy, PanelTheme.ASK);
		setPrice(instaSell, view.instaSell, PanelTheme.BID);
		setPrice(lastBuy, view.lastBuyPrice, PanelTheme.BID);
		setPrice(lastSell, view.lastSellPrice, PanelTheme.ASK);
		setPrice(breakEven, breakEvenPrice, PanelTheme.EVEN);

		setBody(tradeCard);
	}

	/** A known price in its side's colour; an unknown one as a dim dash. */
	private static void setPrice(StatRow row, @Nullable Number price, Color known)
	{
		row.set(price == null ? "—" : PanelTheme.exact(price.longValue()), price == null ? PanelTheme.DIM : known);
	}

	private void showMessage(String title, String direction)
	{
		messageTitle.setText(title);
		messageBody.setText("<html><div style='text-align:center;width:" + TEXT_WRAP_PX + "px'>"
			+ direction + "</div></html>");
		setBody(messageCard);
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
		offlineNotice.setVisible(!connected);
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
	 * The sell price at which the operator breaks even against their own last
	 * buy, after tax -- null when they have never bought the item, or when the
	 * startup fetch of GET /api/tax-config has not landed yet (the arithmetic
	 * is exact but it needs the server's tax rule, never a hardcoded rate).
	 */
	@Nullable
	private Long breakEvenPrice(int itemId, @Nullable Integer yourLastBuy)
	{
		if (yourLastBuy == null || taxConfigCache == null)
		{
			return null;
		}
		TaxConfig taxConfig = taxConfigCache.get();
		if (taxConfig == null)
		{
			return null;
		}
		long price = BreakEven.breakEvenPrice(yourLastBuy, itemId, taxConfig);
		return price > 0 ? price : null;
	}

	// ------------------------------------------------------------------
	// Construction
	// ------------------------------------------------------------------

	private JPanel buildOfflineNotice()
	{
		offlineNotice.setFont(PanelTheme.EYEBROW);
		offlineNotice.setForeground(PanelTheme.LOSS);
		offlineNotice.setText("SERVER OFFLINE — RUN `flip web`");
		offlineNotice.setToolTipText(PanelTheme.tooltip(
			"The plugin cannot reach the flip server. Start the server with `flip web`. "
				+ "The numbers below stay on screen, but they get old."));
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
		JPanel headings = new JPanel();
		headings.setLayout(new BoxLayout(headings, BoxLayout.Y_AXIS));
		headings.setOpaque(false);
		headings.add(row(eyebrow));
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
		card.add(statBlock(buyAt, sellAt, quantity, totalCost));
		card.add(Box.createVerticalStrut(8));
		card.add(sectionHeader("If it fills",
			"These numbers apply only after both offers fill. They are estimates, not a promise."));
		card.add(group(profitEach, roi, expectedProfit, slotRate));
		card.add(Box.createVerticalStrut(8));
		card.add(sectionHeader("Wiki, right now",
			"These are the last prices the item traded at. The OSRS wiki reports them. They are not the tool's suggestion."));
		card.add(group(instaBuy, instaSell));
		card.add(Box.createVerticalStrut(8));
		card.add(sectionHeader("Your trades",
			"These are your own last offers for this item. The plugin reads them from your offer history."));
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

		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		return card;
	}

	/**
	 * Skip is the panel's only button. Filling a price or a quantity is
	 * hotkey-only on purpose: a button that writes into a live Grand Exchange
	 * box is one stray click away from a real offer, and the hotkey already
	 * requires the operator to have opened the box first.
	 */
	private JPanel buildActions()
	{
		fillHint.setFont(PanelTheme.SMALL);
		fillHint.setForeground(PanelTheme.DIM);

		JPanel actions = new JPanel();
		actions.setLayout(new BoxLayout(actions, BoxLayout.Y_AXIS));
		actions.setOpaque(false);
		actions.setAlignmentX(Component.LEFT_ALIGNMENT);
		actions.add(row(skipButton));
		actions.add(row(fillHint));
		return actions;
	}

	/**
	 * Realized session performance. The figures are placeholders until the
	 * plugin reads GET /api/flips (FIFO-matched completed flips) -- the block
	 * ships visible and labelled so the panel's shape does not change when
	 * that lands.
	 */
	private JPanel buildSessionCard()
	{
		sessionProfit.setPending();
		sessionFlips.setPending();
		sessionRoi.setPending();

		JLabel note = new JLabel("Not connected to your flip log yet.");
		note.setFont(PanelTheme.SMALL);
		note.setForeground(PanelTheme.TBD);

		JPanel card = new JPanel();
		card.setLayout(new BoxLayout(card, BoxLayout.Y_AXIS));
		card.setBackground(PanelTheme.CARD);
		card.setBorder(PanelTheme.card());
		card.setAlignmentX(Component.LEFT_ALIGNMENT);
		card.add(sectionHeader("Session",
			"This is what you made since the session started."));
		card.add(sessionProfit);
		card.add(sessionFlips);
		card.add(sessionRoi);
		card.add(Box.createVerticalStrut(4));
		card.add(row(note));
		return card;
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
