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
import javax.swing.plaf.basic.BasicHTML;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

/** Operate on the visible component tree on the EDT. No game client or display required. */
public final class SidebarFixture
{
	static final String DEVICE = "6f1c1a3e-7d0b-4f0e-9a43-0c6f7a1d2b55";
	private static final SessionView CONNECTED = SessionViews.bound(Phase.CONNECTED, "Op Alpha",
		PluginIdentity.AccountStatus.ACTIVE, DEVICE, null);

	private SidebarFixture()
	{
	}

	static QfaPanel connected()
	{
		QfaPanel panel = new QfaPanel(() -> { }, window -> { }, tier -> { });
		connect(panel);
		return panel;
	}

	public static void connect(QfaPanel panel)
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

	static void checkTitle(Container root, String name, String tooltipText)
	{
		ItemTitle title = visible(root, ItemTitle.class).get(0);
		List<JLabel> lines = visible(title, JLabel.class);
		assertEquals(name, lines.stream().map(JLabel::getText)
			.filter(text -> !text.isEmpty()).collect(Collectors.joining(" ")));
		for (JLabel line : lines)
		{
			assertNull("an item name is never markup",
				line.getClientProperty(BasicHTML.propertyKey));
			assertTrue(line.getText(), line.getPreferredSize().width <= line.getWidth());
			assertTrue(line.getToolTipText().contains(tooltipText));
		}
	}

	static JLabel label(Container root, String value)
	{
		return visible(root, JLabel.class).stream().filter(label -> value.equals(label.getText())).findFirst()
			.orElseThrow(() -> new AssertionError("Missing " + value));
	}

	public static boolean skipVisibleFor(Container root, String item)
	{
		return visible(root, AbstractButton.class).stream()
			.anyMatch(b -> b.getToolTipText() != null && b.getToolTipText().contains(item));
	}

	public static boolean promptInstructionsVisible(Container root)
	{
		return visible(root, JLabel.class).stream()
			.anyMatch(label -> "gePromptHint".equals(label.getName()) && !label.getText().isBlank());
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

	public static <T> List<T> visible(Container root, Class<T> type)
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
