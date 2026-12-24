package com.qualityflippingalgorithm.ui;

import static com.qualityflippingalgorithm.ui.SidebarFixture.*;
import static org.junit.Assert.*;

import com.qualityflippingalgorithm.api.ShortlistItem;
import java.awt.Container;
import java.util.List;
import java.util.concurrent.atomic.AtomicReference;
import javax.swing.JButton;
import javax.swing.JLabel;
import javax.swing.SwingUtilities;
import org.junit.Test;

public class AlternativesTest
{
	@Test
	public void fourRankedOptionsFitAndTheChosenQuoteOpensLocally() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = connected();
			List<ShortlistItem> items = PanelPreview.options();
			AtomicReference<ShortlistItem> selected = new AtomicReference<>();
			panel.showAlternatives(items, 561, selected::set);
			Container root = panel.getWrappedPanel();
			root.setSize(242, 600);
			layout(root);
			int bottom = 0;
			for (String cost : List.of("194,656 gp", "463,398 gp", "462,000 gp", "246,775 gp"))
			{
				JLabel amount = label(root, cost);
				int y = SwingUtilities.convertPoint(amount, 0, amount.getHeight(), root).y;
				assertTrue(cost, y > bottom && y <= 600);
				bottom = y;
			}
			visible(root, JButton.class).stream().filter(b -> "Rune arrow".equals(b.getAccessibleContext()
				.getAccessibleName())).findFirst().orElseThrow().doClick(0);
			assertSame(items.get(2), selected.get());
			panel.showNoCandidates();
			assertFalse(shows(root, "463,398 gp"));
		});
	}
}
