package com.flipcopilot.ui;

import com.flipcopilot.api.ShortlistItem;
import java.awt.BorderLayout;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.JPanel;
import javax.swing.SwingConstants;
import net.runelite.client.ui.PluginPanel;

public class FlipCopilotPanel extends PluginPanel
{
	private final JLabel statusLabel;
	private final JLabel shortlistLabel;
	private final JButton skipButton;

	public FlipCopilotPanel(Runnable onSkip)
	{
		super();
		setLayout(new BorderLayout());

		statusLabel = new JLabel("Flip Copilot loaded", SwingConstants.CENTER);
		add(statusLabel, BorderLayout.NORTH);

		shortlistLabel = new JLabel(shortlistHtml("Waiting for shortlist…"), SwingConstants.CENTER);
		add(shortlistLabel, BorderLayout.CENTER);

		skipButton = new JButton("Skip");
		skipButton.addActionListener(e -> onSkip.run());
		JPanel south = new JPanel(new BorderLayout());
		south.add(skipButton, BorderLayout.CENTER);
		add(south, BorderLayout.SOUTH);
	}

	public void showTaxRate(double taxRate)
	{
		statusLabel.setText(String.format("GE tax rate: %.0f%%", taxRate * 100));
	}

	public void showServerUnreachable()
	{
		statusLabel.setText("<html><center>Server unreachable<br>(is `flip web` running?)</center></html>");
	}

	/** The candidate at `index` (0-based) of `total` cached shortlist rows. */
	public void showCandidate(ShortlistItem item, int index, int total)
	{
		shortlistLabel.setText(shortlistHtml(String.format(
			"Candidate %d of %d<br><b>%s</b><br>Buy %,d &rarr; Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f",
			index + 1, total, item.getName(), item.getBuy(), item.getSell(), item.getQty(), item.getScore())));
	}

	public void showNoCandidates()
	{
		shortlistLabel.setText(shortlistHtml("No candidates in the current shortlist"));
	}

	public void showShortlistUnreachable()
	{
		shortlistLabel.setText(shortlistHtml("Shortlist unreachable<br>(is `flip web` running?)"));
	}

	private static String shortlistHtml(String body)
	{
		return "<html><center>" + body + "</center></html>";
	}
}
