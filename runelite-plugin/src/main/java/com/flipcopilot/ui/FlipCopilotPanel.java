package com.flipcopilot.ui;

import com.flipcopilot.api.ShortlistItem;
import java.awt.BorderLayout;
import java.awt.GridLayout;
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
			"Candidate %d of %d<br><b>%s</b><br>Buy %,d<br>Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f",
			index + 1, total, item.getName(), item.getBuy(), item.getSell(), item.getQty(), item.getScore())));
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
			"Viewing (offer open)<br><b>%s</b><br>Buy %,d<br>Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f",
			item.getName(), item.getBuy(), item.getSell(), item.getQty(), item.getScore())));
	}

	/** Same as {@link #showViewingCandidate} but for an open offer whose item isn't in the current shortlist. */
	public void showViewingUnknownItem(int itemId)
	{
		shortlistLabel.setText(shortlistHtml(String.format("Viewing item #%,d<br>(not in current shortlist)", itemId)));
	}

	public void showShortlistUnreachable()
	{
		shortlistLabel.setText(shortlistHtml("Live shortlist unreachable<br>(is `flip web` running?)"));
	}

	private static String shortlistHtml(String body)
	{
		return "<html><center>" + body + "</center></html>";
	}
}
