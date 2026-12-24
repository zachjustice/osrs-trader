package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.auth.PluginIdentity;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.SessionView.Phase;
import com.qualityflippingalgorithm.auth.SessionViews;
import java.awt.Component;
import java.awt.Container;
import java.io.IOException;
import java.util.ArrayList;
import java.util.List;
import java.util.stream.Collectors;
import javax.swing.AbstractButton;
import javax.swing.JLabel;

/** Operate on the visible component tree on the EDT. No game client or display required. */
public final class SidebarFixture
{
	static final String DEVICE = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
	private static final SessionView CONNECTED = SessionViews.bound(Phase.CONNECTED, "Op Alpha",
		PluginIdentity.AccountStatus.ACTIVE, DEVICE, null);

	private SidebarFixture()
	{
	}

	static void connect(QfaPanel panel)
	{
		panel.showSession(CONNECTED);
		try
		{
			panel.showCharacter(ConnectionCardTest.detection("character-detection-response.json"));
		}
		catch (IOException e)
		{
			throw new AssertionError(e);
		}
	}

	public static List<String> labels(Container root)
	{
		return visible(root, JLabel.class).stream().map(JLabel::getText).collect(Collectors.toList());
	}

	public static boolean shows(Container root, String value)
	{
		return visible(root, JLabel.class).stream().anyMatch(label -> label.getText() != null
			&& label.getText().contains(value)) || visible(root, AbstractButton.class).stream()
			.anyMatch(button -> button.getText() != null && button.getText().contains(value));
	}

	public static boolean showsValue(Container root, String amount)
	{
		return visible(root, JLabel.class).stream().anyMatch(label -> amount.equals(label.getText()));
	}

	public static AbstractButton button(Container root, String name)
	{
		return visible(root, AbstractButton.class).stream()
			.filter(button -> name.equals(button.getText())).findFirst()
			.orElseThrow(() -> new AssertionError("No accessible control for " + name));
	}

	static <T> List<T> visible(Container root, Class<T> type)
	{
		List<T> matches = new ArrayList<>();
		for (Component child : root.getComponents())
		{
			if (!child.isVisible())
			{
				continue;
			}
			if (type.isInstance(child))
			{
				matches.add(type.cast(child));
			}
			else if (child instanceof Container)
			{
				matches.addAll(visible((Container) child, type));
			}
		}
		return matches;
	}

	static void layout(Container root)
	{
		root.doLayout();
		for (Component child : root.getComponents())
		{
			if (child instanceof Container)
			{
				layout((Container) child);
			}
		}
	}
}
