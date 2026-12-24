package com.qualityflippingalgorithm.ui;

import java.awt.GridBagConstraints;
import java.awt.GridBagLayout;
import java.util.EnumMap;
import java.util.List;
import java.util.Map;
import java.util.function.Consumer;
import javax.swing.ButtonGroup;
import javax.swing.JPanel;
import javax.swing.JToggleButton;

/** History and Stats share one period, and a redraw never triggers a new selection. */
final class PeriodPicker extends JPanel
{
	private final Map<StatsWindow, JToggleButton> periods = new EnumMap<>(StatsWindow.class);

	void select(StatsWindow window)
	{
		periods.get(window).setSelected(true);
	}

	PeriodPicker(Consumer<StatsWindow> onWindowChanged)
	{
		super(new GridBagLayout());
		setBackground(PanelTheme.RAISED);
		GridBagConstraints cell = new GridBagConstraints();
		cell.fill = GridBagConstraints.HORIZONTAL;
		cell.weightx = 1;
		ButtonGroup group = new ButtonGroup();
		for (StatsWindow window : List.of(StatsWindow.SESSION, StatsWindow.H1, StatsWindow.H12,
			StatsWindow.H24, StatsWindow.W1, StatsWindow.D30, StatsWindow.ALL))
		{
			JToggleButton button = PanelTheme.toggle(window.label(), window.help());
			periods.put(window, button);
			button.setBorder(PanelTheme.pad(7, 0, 7, 0));
			button.setBackground(PanelTheme.RAISED);
			button.setOpaque(true);
			button.getModel().addChangeListener(e -> {
				boolean selected = button.isSelected();
				button.setForeground(selected ? PanelTheme.INK : PanelTheme.TEXT);
				button.setBackground(selected ? PanelTheme.GOLD
					: button.getModel().isRollover() ? PanelTheme.EDGE : PanelTheme.RAISED);
			});
			button.addActionListener(e -> onWindowChanged.accept(window));
			group.add(button);
			add(button, cell);
		}
		select(StatsWindow.W1);
	}
}
