package com.qualityflippingalgorithm.history;

import java.awt.Canvas;
import java.awt.Graphics2D;
import java.awt.event.MouseEvent;
import java.awt.image.BufferedImage;
import java.util.Arrays;
import net.runelite.api.Point;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotEquals;
import static org.junit.Assert.assertTrue;

public class PriceHistoryOverlayTest
{
	private static final long NOW = 1_700_006_400L;

	private final OfferScreenFixture screen = new OfferScreenFixture();
	private PriceSnapshot reply = PriceSnapshot.of(NOW - 86_400, NOW, 300, Arrays.asList(
		new PricePoint(NOW - 600, 120, 100), new PricePoint(NOW - 300, null, 105), new PricePoint(NOW, 130, null)));
	private PriceHistoryRange range = PriceHistoryRange.DAY;
	private final ChatboxPriceHistory history = new ChatboxPriceHistory(screen.client, () -> PriceHistoryMode.AUTO,
		() -> false, (itemId, selected, start, end, done) -> done.accept(reply), Runnable::run, () -> NOW,
		() -> range, selected -> range = selected);
	private final PriceHistoryOverlay overlay = new PriceHistoryOverlay(screen.client, history);
	private final BufferedImage canvas = new BufferedImage(800, 600, BufferedImage.TYPE_INT_ARGB);

	private void render()
	{
		Graphics2D graphics = canvas.createGraphics();
		try
		{
			overlay.render(graphics);
		}
		finally
		{
			graphics.dispose();
		}
	}

	private static MouseEvent press(int x, int y)
	{
		return new MouseEvent(new Canvas(), MouseEvent.MOUSE_PRESSED, 0, 0, x, y, 1, false, MouseEvent.BUTTON1);
	}

	@Test
	public void longRangeHoverStaysInsideTheSmallestChatbox()
	{
		screen.chatboxBounds.setBounds(200, 338, OfferScreen.MIN_WIDTH, 165);
		range = PriceHistoryRange.YEAR;
		reply = PriceSnapshot.of(NOW - 31536000, NOW, 86400, Arrays.asList(
			new PricePoint(NOW - 15768000, 2147483647, 2147483640)));
		history.update();
		screen.mouse = new Point(400, 410);
		render();
		for (int x = 0; x < screen.chatboxBounds.x; x++)
		{
			for (int y = 338; y < 480; y++)
			{
				assertEquals("hover must not draw left of the Chatbox", 0, canvas.getRGB(x, y));
			}
		}
	}

	@Test
	public void rangeButtonsConsumeClicksAndWorkWhenHistoryIsUnavailable()
	{
		reply = PriceSnapshot.unavailable(NOW - 86400, NOW, 300);
		history.update();
		render();
		assertTrue(overlay.clickGuard().mousePressed(press(200, 345)).isConsumed());
		assertEquals(PriceHistoryRange.WEEK, range);
		render();
		assertTrue(overlay.clickGuard().mousePressed(press(470, 345)).isConsumed());
		assertEquals(PriceHistoryRange.YEAR, range);
	}

	@Test
	public void clicksInsideTheGraphAreConsumedSoTheyNeverReachTheOffer()
	{
		history.update();
		screen.mouse = new Point(200, 400);
		render();

		assertTrue(overlay.clickGuard().mousePressed(press(200, 400)).isConsumed());
		assertTrue(overlay.clickGuard().mouseReleased(press(200, 400)).isConsumed());
		assertFalse("the chat tab buttons stay clickable", overlay.clickGuard().mousePressed(press(200, 495)).isConsumed());
		assertFalse("the GE interface above stays clickable", overlay.clickGuard().mousePressed(press(200, 300)).isConsumed());
	}

	@Test
	public void clicksPassOnceThePromptHidesTheGraph()
	{
		history.update();
		render();
		screen.openPricePrompt();
		render();

		assertFalse(overlay.clickGuard().mousePressed(press(200, 400)).isConsumed());
	}

	@Test
	public void emptyAndFailedRepliesStillCoverTheChatArea()
	{
		for (PriceSnapshot message : new PriceSnapshot[] {
			PriceSnapshot.of(NOW - 86_400, NOW, 300, Arrays.asList(new PricePoint(NOW, null, null))),
			PriceSnapshot.unavailable(NOW - 86_400, NOW, 300)})
		{
			reply = message;
			screen.showOverview();
			history.update();
			screen.showSetup(4151);
			history.update();
			int before = canvas.getRGB(400, 350);
			render();

			assertNotEquals("the message panel is drawn over the chat lines", before, canvas.getRGB(400, 350));
			assertEquals(0, canvas.getRGB(400, 330));
			canvas.setRGB(400, 350, 0);
		}
	}
}
