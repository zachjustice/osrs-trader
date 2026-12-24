package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.SidebarFixture.visible;
import static org.junit.Assert.assertThrows;
import static org.junit.Assert.assertTrue;

import java.awt.Container;
import java.awt.Dimension;
import java.awt.Rectangle;
import java.awt.image.BufferedImage;
import javax.swing.AbstractButton;
import javax.swing.JComboBox;
import javax.swing.JComponent;
import javax.swing.JLabel;
import javax.swing.JScrollBar;
import javax.swing.JTextField;
import javax.swing.JViewport;
import javax.swing.SwingUtilities;
import javax.swing.plaf.basic.BasicHTML;
import net.runelite.client.util.AsyncBufferedImage;
import org.junit.Test;

public class SidebarLayoutTest
{
	@Test
	public void amountsAndControlsFitAcrossThePreviewCatalog() throws Exception
	{
		PanelPreview.onEdt(() -> {
			for (String mode : PanelPreview.MODES)
			{
				check(mode, PanelPreview.layout(mode));
			}
		});
	}

	@Test
	public void aLoadedSpriteStillLeavesRoomForTheFullName() throws Exception
	{
		PanelPreview.onEdt(() -> {
			Container root = PanelPreview.layout("large-order-details");
			ItemTitle title = visible(root, ItemTitle.class).get(0);
			AsyncBufferedImage sprite = new AsyncBufferedImage(null, 36, 32, BufferedImage.TYPE_INT_ARGB);
			title.setTitle(title.getAccessibleContext().getAccessibleName(), sprite);
			SidebarFixture.layout(root);
			check("loading sprite", root);
			sprite.loaded();
			SidebarFixture.layout(root);
			check("loaded sprite", root);
			assertTrue(visible(title, JLabel.class).stream().anyMatch(label -> label.getIcon() != null
				&& label.getWidth() >= 36 && label.getHeight() >= 32));
		});
	}

	@Test
	public void reportTheStateAndClippedControl() throws Exception
	{
		PanelPreview.onEdt(() -> {
			Container root = PanelPreview.layout("session-storage");
			AbstractButton reconnect = SidebarFixture.button(root, "Reconnect");
			reconnect.setSize(10, reconnect.getHeight());
			AssertionError error = assertThrows(AssertionError.class, () -> check("session-storage", root));
			assertTrue(error.getMessage().contains("session-storage"));
			assertTrue(error.getMessage().contains("Reconnect"));
		});
	}

	private static void check(String mode, Container root)
	{
		for (JLabel label : visible(root, JLabel.class))
		{
			if (label.getIcon() != null || label.getText() != null && !label.getText().isEmpty())
			{
				check(mode, label, label.getText());
			}
		}
		for (AbstractButton button : visible(root, AbstractButton.class))
		{
			if (!(button.getParent() instanceof JScrollBar) && !(button.getParent() instanceof JComboBox))
			{
				check(mode, button, button.getText());
			}
		}
		for (JComboBox<?> picker : visible(root, JComboBox.class))
		{
			check(mode, picker, String.valueOf(picker.getSelectedItem()));
		}
		for (JTextField field : visible(root, JTextField.class))
		{
			check(mode, field, field.getText());
		}
	}

	private static void check(String mode, JComponent control, String text)
	{
		Dimension preferred = control.getPreferredSize();
		Rectangle bounds = new Rectangle(control.getSize());
		String description = mode + " " + control.getClass().getSimpleName() + " [" + text + "]";
		// RuneLite only provides vertical scrolling. Never let a programmatic
		// horizontal scroll rescue a component beyond the right edge.
		JViewport viewport = (JViewport)
			SwingUtilities.getAncestorOfClass(JViewport.class, control);
		if (viewport != null)
		{
			int x = SwingUtilities.convertPoint(control, 0, 0, viewport).x;
			assertTrue(description + " outside viewport at " + x, x >= 0 && x + bounds.width <= viewport.getWidth());
		}
		control.scrollRectToVisible(bounds);
		assertTrue(description + " unreachable " + bounds + " visible " + control.getVisibleRect(),
			control.getVisibleRect().contains(bounds));
		assertTrue(description + " height " + bounds.height + " needs " + preferred.height,
			bounds.height >= preferred.height);

		// Prose wraps and text fields scroll internally. Only literal names can
		// elide, and the player must be able to read the whole name on hover.
		if (control instanceof JTextField)
		{
			int insets = control.getInsets().left + control.getInsets().right;
			assertTrue(description + " too narrow to edit", bounds.width >= insets
				+ control.getFontMetrics(control.getFont()).charWidth('W'));
			return;
		}
		if (control.getClientProperty(BasicHTML.propertyKey) != null)
		{
			return;
		}
		boolean fullNameOnHover = Boolean.TRUE.equals(control.getClientProperty("html.disable"))
			&& control.getToolTipText() != null && control.getToolTipText().contains(PanelTheme.escape(text));
		assertTrue(description + " width " + bounds.width + " needs " + preferred.width,
			bounds.width >= preferred.width || fullNameOnHover);
	}
}
