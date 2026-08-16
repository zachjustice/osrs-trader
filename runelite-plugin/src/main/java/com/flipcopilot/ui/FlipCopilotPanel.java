package com.flipcopilot.ui;

import java.awt.BorderLayout;
import javax.swing.JLabel;
import javax.swing.SwingConstants;
import net.runelite.client.ui.PluginPanel;

public class FlipCopilotPanel extends PluginPanel
{
	public FlipCopilotPanel()
	{
		super();
		setLayout(new BorderLayout());

		JLabel placeholder = new JLabel("Flip Copilot loaded", SwingConstants.CENTER);
		add(placeholder, BorderLayout.NORTH);
	}
}
