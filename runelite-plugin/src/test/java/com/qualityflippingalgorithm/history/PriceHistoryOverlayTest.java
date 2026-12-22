package com.qualityflippingalgorithm.history;

import java.awt.Canvas;
import java.awt.FontMetrics;
import java.awt.Graphics2D;
import java.awt.Rectangle;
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

	private FontMetrics render()
	{
		Graphics2D graphics = canvas.createGraphics();
		try
		{
			overlay.render(graphics);
			return graphics.getFontMetrics();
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
	public void gpLabelsHaveRoomForOneLineAtMinimumHeight()
	{
		screen.chatboxBounds.setSize(OfferScreen.MIN_WIDTH, OfferScreen.MIN_HEIGHT + OfferScreen.CHAT_BUTTONS_HEIGHT);
		reply = PriceSnapshot.of(NOW - 86400, NOW, 300, Arrays.asList(new PricePoint(NOW, 118, 102)));
		history.update();
		int line = render().getHeight();

		// Sample grid lines in an empty column, away from the price dots and text.
		Rectangle area = history.frame().area;
		int previous = -line;
		int count = 0;
		for (int y = area.y + 40; y < area.y + area.height - line; y++)
		{
			if (canvas.getRGB(area.width - 30, y) != canvas.getRGB(area.width - 1, y))
			{
				assertTrue("GP labels only " + (y - previous) + " pixels apart", y - previous >= line);
				previous = y;
				count++;
			}
		}
		assertTrue("the axis needs a scale", count >= 2);
	}

	@Test
	public void longRangeHoverStaysInsideTheSmallestChatbox()
	{
		screen.chatboxBounds.setBounds(200, 338, OfferScreen.MIN_WIDTH, OfferScreen.MIN_HEIGHT + OfferScreen.CHAT_BUTTONS_HEIGHT);
		range = PriceHistoryRange.YEAR;
		reply = PriceSnapshot.of(NOW - 31536000, NOW, 86400, Arrays.asList(
			new PricePoint(NOW - 15768000, 2_000_000_008, 2_000_000_000)));
		history.update();
		Rectangle area = history.frame().area;
		screen.mouse = new Point(400, 395);
		render();

		// The hover text reaches past the normal legend. The only green dot is the upper price.
		boolean hoverVisible = false;
		boolean highVisible = false;
		for (int y = area.y; y < area.y + area.height; y++)
		{
			for (int x = 0; x < canvas.getWidth(); x++)
			{
				int pixel = canvas.getRGB(x, y);
				if (!area.contains(x, y))
				{
					assertEquals("prices and hover must stay inside the Chatbox", 0, pixel);
				}
				else if (y >= area.y + 40)
				{
					highVisible |= pixel == PriceHistoryOverlay.INSTA_BUY.getRGB();
				}
				else if (y >= area.y + 20 && x > area.getMaxX() - 60)
				{
					hoverVisible |= pixel != canvas.getRGB(area.x, y);
				}
			}
		}
		assertTrue("the interval must appear in the header", hoverVisible);
		assertTrue("hover must leave the upper price visible", highVisible);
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
