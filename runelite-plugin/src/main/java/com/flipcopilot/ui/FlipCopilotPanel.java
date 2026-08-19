package com.flipcopilot.ui;

import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.ShortlistItem;
import java.awt.BorderLayout;
import java.awt.GridLayout;
import javax.annotation.Nullable;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.SwingConstants;
import net.runelite.client.ui.PluginPanel;

public class FlipCopilotPanel extends PluginPanel
{
	private static final String FILL_TOOLTIP_SUFFIX = " -- click the offer's box first to open it, same as typing by hand";

	private final JLabel shortlistLabel;
	private final JButton skipButton;
	private final JButton fillPriceButton;
	private final JButton fillQuantityButton;

	public FlipCopilotPanel(Runnable onSkip, Runnable onFillPrice, Runnable onFillQuantity)
	{
		super();
		setLayout(new BorderLayout());

		shortlistLabel = new JLabel(shortlistHtml("Waiting for shortlist…"), SwingConstants.CENTER);
		add(shortlistLabel, BorderLayout.CENTER);

		skipButton = new JButton("Skip");
		skipButton.addActionListener(e -> onSkip.run());

		fillPriceButton = new JButton("Fill price");
		fillPriceButton.setToolTipText("Fills the open Price Prompt with this candidate's price" + FILL_TOOLTIP_SUFFIX);
		fillPriceButton.addActionListener(e -> onFillPrice.run());

		fillQuantityButton = new JButton("Fill qty");
		fillQuantityButton.setToolTipText("Fills the open Quantity Prompt with this candidate's quantity" + FILL_TOOLTIP_SUFFIX);
		fillQuantityButton.addActionListener(e -> onFillQuantity.run());

		JPanel fillButtons = new JPanel(new GridLayout(1, 2));
		fillButtons.add(fillPriceButton);
		fillButtons.add(fillQuantityButton);

		JPanel south = new JPanel(new BorderLayout());
		south.add(skipButton, BorderLayout.NORTH);
		south.add(fillButtons, BorderLayout.SOUTH);
		add(south, BorderLayout.SOUTH);
	}

	/** The candidate at `index` (0-based) of `total` cached shortlist rows. */
	public void showCandidate(ShortlistItem item, int index, int total)
	{
		shortlistLabel.setText(shortlistHtml(String.format(
			"Candidate %d of %d<br><b>%s</b><br>Buy %,d<br>Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f%s",
			index + 1, total, item.getName(), item.getBuy(), item.getSell(), item.getQty(), item.getScore(),
			marketContextHtml(item.getInstaBuy(), item.getInstaSell(), item.getLastBuyPrice(), item.getLastSellPrice()))));
	}

	public void showNoCandidates()
	{
		shortlistLabel.setText(shortlistHtml("No candidates in the current live shortlist"));
	}

	/**
	 * Shown instead of {@link #showCandidate} while the player has a "Set
	 * up offer" screen open for a shortlisted item -- lets them see that
	 * item's numbers while they're actually looking at it, in place of
	 * whichever candidate the skip pointer happens to be sitting on.
	 * {@link com.flipcopilot.FlipCopilotPlugin} switches back to
	 * showCandidate once the offer screen closes.
	 */
	public void showViewingCandidate(ShortlistItem item)
	{
		shortlistLabel.setText(shortlistHtml(String.format(
			"Viewing (offer open)<br><b>%s</b><br>Buy %,d<br>Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f%s",
			item.getName(), item.getBuy(), item.getSell(), item.getQty(), item.getScore(),
			marketContextHtml(item.getInstaBuy(), item.getInstaSell(), item.getLastBuyPrice(), item.getLastSellPrice()))));
	}

	/**
	 * Same as {@link #showViewingCandidate}, but for an open offer whose item
	 * isn't in the current shortlist -- {@link com.flipcopilot.FlipCopilotPlugin}
	 * fetches an on-demand quote for it (GET /api/quote/{item_id}) instead so
	 * the operator still sees a suggested price/quantity, e.g. for birdhouse
	 * loot they're offloading that was never going to be a ranked flip.
	 * `quote.getRejected()` non-null means the item itself fails one of the
	 * shortlist's own filter checks -- shown as a caveat, not hidden, so the
	 * operator knows this price is unvetted rather than mistaking it for a
	 * vetted recommendation.
	 */
	public void showViewingQuote(ItemQuote quote)
	{
		String context = marketContextHtml(quote.getInstaBuy(), quote.getInstaSell(),
			quote.getLastBuyPrice(), quote.getLastSellPrice());
		if (!quote.hasQuote())
		{
			shortlistLabel.setText(shortlistHtml(String.format(
				"Viewing (offer open)<br><b>%s</b><br>No suggested price<br>(insufficient price history)%s",
				quote.getName(), context)));
			return;
		}
		String caveat = quote.getRejected() != null
			? "<br><i>Not a recommended flip (" + quote.getRejected() + ")</i>"
			: "";
		shortlistLabel.setText(shortlistHtml(String.format(
			"Viewing (offer open)<br><b>%s</b><br>Buy %,d<br>Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f%s%s",
			quote.getName(), quote.getBuy(), quote.getSell(), quote.getQty(), quote.getScore(), context, caveat)));
	}

	/** Shown for {@link #showViewingQuote}'s item while its GET /api/quote/{item_id} fetch is still in flight. */
	public void showViewingQuoteLoading(int itemId)
	{
		shortlistLabel.setText(shortlistHtml(String.format("Viewing item #%,d<br>(fetching suggested price…)", itemId)));
	}

	/** Shown for {@link #showViewingQuote}'s item when its GET /api/quote/{item_id} fetch failed (unknown item id, or `flip web` unreachable). */
	public void showViewingQuoteUnavailable(int itemId)
	{
		shortlistLabel.setText(shortlistHtml(String.format("Viewing item #%,d<br>(no suggested price available)", itemId)));
	}

	public void showShortlistUnreachable()
	{
		shortlistLabel.setText(shortlistHtml("Live shortlist unreachable<br>(is `flip web` running?)"));
	}

	private static String shortlistHtml(String body)
	{
		return "<html><center>" + body + "</center></html>";
	}

	/**
	 * Appended to every view that shows a suggested buy/sell price: the
	 * wiki's own last-trade prices (insta buy/sell -- what the item last
	 * actually traded at, as distinct from the fitted suggestion above it)
	 * and the operator's own most recent offers for the item, pre-tax. Each
	 * of the four values gets its own line; a null value renders "-" (no
	 * wiki snapshot, or the operator has never bought/sold it).
	 */
	private static String marketContextHtml(@Nullable Integer instaBuy, @Nullable Integer instaSell,
		@Nullable Integer lastBuyPrice, @Nullable Integer lastSellPrice)
	{
		return String.format("<br>Insta buy: %s<br>Insta sell: %s<br>Your last buy: %s<br>Your last sell: %s",
			fmtOrDash(instaBuy), fmtOrDash(instaSell), fmtOrDash(lastBuyPrice), fmtOrDash(lastSellPrice));
	}

	private static String fmtOrDash(@Nullable Integer value)
	{
		return value != null ? String.format("%,d", value) : "-";
	}
}
