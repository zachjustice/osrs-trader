package com.qualityflippingalgorithm.ui;

import java.awt.Color;
import java.util.List;
import javax.swing.JTextField;
import javax.swing.JToggleButton;
import javax.swing.SwingUtilities;
import net.runelite.api.GrandExchangeOfferState;
import org.junit.Test;

import static com.qualityflippingalgorithm.ui.SidebarFixture.*;
import static org.junit.Assert.*;

public class HistoryLinkTest
{
	@Test
	public void fullSlotOpensExactTradesAndRefreshingDoesNotRestartEmphasis() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			QfaPanel panel = HistoryTest.history();
			JTextField search = visible(panel, JTextField.class).get(0);
			Color base = search.getBackground();
			search.setText("arrow");
			button(panel, "30d").doClick(0);
			button(panel, "Low net").doClick(0);
			for (int jump = 0; jump < 2; jump++)
			{
				panel.navigate(SidebarPage.TRADE);
				panel.setOffers(List.of(OfferFixtures.active().get(0),
					OfferFixtures.slot(1, GrandExchangeOfferState.SOLD, 12, "Rune arrow", 927, 400, 400),
					OfferFixtures.active().get(2)), true);
				panel.showAllSlotsFilled();
				JToggleButton slot = visible(panel, JToggleButton.class).get(1);
				if (!slot.isSelected())
				{
					slot.doClick(0);
				}
				button(panel, "Item history").doClick(0);
				assertTrue(search.getText().contains("12") && search.getText().contains("Rune arrow"));
				assertNotEquals(base, search.getBackground());
				assertTrue(button(panel, "30d").isSelected());
				assertTrue(showsValue(panel, "-12,400 gp"));
				assertFalse(showsValue(panel, "+750 gp"));
				if (jump == 0)
				{
					panel.navigate(SidebarPage.TRADE);
					assertEquals(base, search.getBackground());
				}
			}
			search.setText("120");
			assertEquals(base, search.getBackground());
			panel.showLedger(StatsWindow.D30, HistorySample.ledger(), HistorySample.NOW, 0);
			assertEquals(base, search.getBackground());
			assertTrue(showsValue(panel, "+750 gp"));
			assertFalse(showsValue(panel, "-12,400 gp"));
			button(panel, "Clear").doClick(0);
			button(panel, "Back").doClick(0);
			assertEquals("arrow", search.getText());
			assertTrue(button(panel, "Low net").isSelected());
		});
	}

	@Test
	public void emphasisFadesWithoutEditingTheField() throws Exception
	{
		SwingUtilities.invokeAndWait(() -> {
			JTextField search = new JTextField("12 · Rune arrow");
			FilterCue cue = new FilterCue(search);
			cue.start(0);
			int initial = search.getBackground().getRed();
			cue.advance(1_000_000_000L);
			int middle = search.getBackground().getRed();
			cue.advance(1_800_000_000L);
			assertTrue(initial > middle && middle > search.getBackground().getRed());
			assertEquals(PanelTheme.CARD, search.getBackground());
			assertEquals("12 · Rune arrow", search.getText());
		});
	}
}
