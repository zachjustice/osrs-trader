package com.flipcopilot.ui;

import com.flipcopilot.api.ShortlistItem;
import java.awt.BorderLayout;
import javax.swing.JLabel;
import javax.swing.SwingConstants;
import net.runelite.client.ui.PluginPanel;

public class FlipCopilotPanel extends PluginPanel
{
	private final JLabel statusLabel;
	private final JLabel shortlistLabel;

	public FlipCopilotPanel()
	{
		super();
		setLayout(new BorderLayout());

		statusLabel = new JLabel("Flip Copilot loaded", SwingConstants.CENTER);
		add(statusLabel, BorderLayout.NORTH);

		shortlistLabel = new JLabel(shortlistHtml("Waiting for shortlist…"), SwingConstants.CENTER);
		add(shortlistLabel, BorderLayout.CENTER);
	}

	public void showTaxRate(double taxRate)
	{
		statusLabel.setText(String.format("GE tax rate: %.0f%%", taxRate * 100));
	}

	public void showServerUnreachable()
	{
		statusLabel.setText("<html><center>Server unreachable<br>(is `flip web` running?)</center></html>");
	}

	/** Candidate #1 of the latest cached shortlist. No skip yet (Commit 6). */
	public void showTopCandidate(ShortlistItem item)
	{
		shortlistLabel.setText(shortlistHtml(String.format(
			"<b>%s</b><br>Buy %,d &rarr; Sell %,d<br>Qty %,d<br>gp/slot-hr %,.0f",
			item.getName(), item.getBuy(), item.getSell(), item.getQty(), item.getScore())));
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
