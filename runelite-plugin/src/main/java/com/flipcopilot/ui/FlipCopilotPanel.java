package com.flipcopilot.ui;

import java.awt.BorderLayout;
import javax.swing.JLabel;
import javax.swing.SwingConstants;
import net.runelite.client.ui.PluginPanel;

public class FlipCopilotPanel extends PluginPanel
{
	private final JLabel statusLabel;

	public FlipCopilotPanel()
	{
		super();
		setLayout(new BorderLayout());

		statusLabel = new JLabel("Flip Copilot loaded", SwingConstants.CENTER);
		add(statusLabel, BorderLayout.NORTH);
	}

	public void showTaxRate(double taxRate)
	{
		statusLabel.setText(String.format("GE tax rate: %.0f%%", taxRate * 100));
	}

	public void showServerUnreachable()
	{
		statusLabel.setText("<html><center>Server unreachable<br>(is `flip web` running?)</center></html>");
	}
}
