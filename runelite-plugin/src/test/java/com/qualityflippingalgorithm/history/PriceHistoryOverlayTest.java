package com.qualityflippingalgorithm.history;

import com.flippingutilities.ui.widgets.OfferGraphChartOverlay;
import java.awt.Canvas;
import java.awt.FontMetrics;
import java.awt.Graphics2D;
import java.awt.Rectangle;
import java.awt.event.MouseEvent;
import java.awt.image.BufferedImage;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.List;
import net.runelite.api.Point;
import net.runelite.client.config.RuneLiteConfig;
import net.runelite.client.input.MouseAdapter;
import net.runelite.client.input.MouseManager;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayLayer;
import org.junit.Before;
import org.junit.Test;

import static com.qualityflippingalgorithm.history.OfferScreenFixture.menu;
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
	private PriceHistoryMode mode = PriceHistoryMode.AUTO;
	private boolean chartsEnabled = true;
	private final List<Overlay> competitors = new ArrayList<>();
	private final ChatboxPriceHistory history = new ChatboxPriceHistory(screen.client, () -> mode,
		() -> OtherPriceGraphs.detect(chartsEnabled && competitors.stream().anyMatch(OfferGraphChartOverlay.class::isInstance),
			predicate -> competitors.stream().anyMatch(predicate)),
		(itemId, selected, start, end, done) -> {
			if (reply != null)
			{
				done.accept(reply);
			}
		}, Runnable::run, () -> NOW,
		() -> range, selected -> range = selected);
	private final PriceHistoryOverlay overlay = new PriceHistoryOverlay(screen.client, history);
	private final BufferedImage canvas = new BufferedImage(800, 600, BufferedImage.TYPE_INT_ARGB);

	private MouseManager mouse;

	@Before
	public void start() throws Exception
	{
		java.lang.reflect.Constructor<MouseManager> constructor =
			MouseManager.class.getDeclaredConstructor(RuneLiteConfig.class);
		constructor.setAccessible(true);
		mouse = constructor.newInstance(new RuneLiteConfig() {});
		overlay.start(mouse);
	}

	@Test
	public void overrideKeepsTimeLabelsInsideTheFixedCanvas()
	{
		mode = PriceHistoryMode.OVERRIDE;
		competitors.add(new OfferGraphChartOverlay());
		history.update();
		int line = render().getHeight();

		// The oversized image exposes pixels that the 503px fixed canvas would clip.
		int chatBottom = screen.chatboxBounds.y + screen.chatboxBounds.height - OfferScreen.CHAT_BUTTONS_HEIGHT;
		int lastInk = -1;
		for (int y = chatBottom - line; y < canvas.getHeight(); y++)
		{
			for (int x = 1; x < screen.chatboxBounds.width; x++)
			{
				if (canvas.getRGB(x, y) != canvas.getRGB(0, y))
				{
					lastInk = y;
					break;
				}
			}
		}
		assertTrue("missing time labels", lastInk >= 0);
		assertTrue("time labels extend to y=" + lastInk, lastInk < 503);
	}

	@Test
	public void disablingChartsKeepsPriceTargetsCoveredUntilTheChartDisappears()
	{
		mode = PriceHistoryMode.OVERRIDE;
		OfferGraphChartOverlay chart = new OfferGraphChartOverlay();
		competitors.add(chart);
		chart.getBounds().setSize(509, 165);
		history.update();
		render();
		chartsEnabled = false;
		render();
		assertTrue(mouse.processMousePressed(press(200, 495)).isConsumed());
		chart.getBounds().setSize(0, 0);
		render();
		assertFalse(mouse.processMousePressed(press(200, 495)).isConsumed());
	}

	@Test
	public void overrideYieldsWhenChartCanDrawAtTheSamePriority()
	{
		mode = PriceHistoryMode.OVERRIDE;
		OfferGraphChartOverlay chart = new OfferGraphChartOverlay();
		chart.setPriority(overlay.getPriority());
		competitors.add(chart);
		history.update();
		render();
		assertEquals(1, screen.messages);
		assertFalse(mouse.processMousePressed(press(200, 400)).isConsumed());
	}

	@Test
	public void nativeMenuOverRangeButtonOwnsTheClick()
	{
		history.update();
		render();
		screen.menu = menu(new Rectangle(150, 300, 110, 60));
		render();
		assertFalse(mouse.processMousePressed(press(200, 345)).isConsumed());
		assertEquals(PriceHistoryRange.DAY, range);
		assertTrue(mouse.processMousePressed(press(200, 400)).isConsumed());
		screen.menu = null;
		render();
		assertTrue(mouse.processMousePressed(press(200, 345)).isConsumed());
	}

	@Test
	public void nativeMenuPreservesRuneLiteBlockingExtraButtons()
	{
		mode = PriceHistoryMode.OVERRIDE;
		competitors.add(new OfferGraphChartOverlay());
		history.update();
		screen.menu = menu(new Rectangle(150, 360, 110, 60));
		render();
		// Headless AWT does not allow constructing events with button numbers above 3.
		MouseEvent sideButton = new MouseEvent(new Canvas(), MouseEvent.MOUSE_PRESSED, 0, 0, 200, 400, 1, false)
		{
			@Override
			public int getButton()
			{
				return 4;
			}
		};
		assertTrue(mouse.processMousePressed(sideButton).isConsumed());
	}

	@Test
	public void nativeMenuEventsBypassUnderlyingPriceListenerEvenAfterSelectionClosesMenu()
	{
		mode = PriceHistoryMode.OVERRIDE;
		competitors.add(new OfferGraphChartOverlay());
		List<Integer> received = new ArrayList<>();
		mouse.registerMouseListener(new MouseAdapter()
		{
			@Override
			public MouseEvent mousePressed(MouseEvent event)
			{
				return record(event);
			}

			private MouseEvent record(MouseEvent event)
			{
				received.add(event.getID());
				event.consume();
				return event;
			}

			@Override
			public MouseEvent mouseReleased(MouseEvent event)
			{
				return record(event);
			}

			@Override
			public MouseEvent mouseClicked(MouseEvent event)
			{
				return record(event);
			}
		});
		history.update();
		screen.menu = menu(new Rectangle(150, 360, 110, 60));
		render();
		MouseEvent nativePress = mouse.processMousePressed(press(200, 400));
		assertTrue(received.isEmpty());
		assertFalse(nativePress.isConsumed());
		assertEquals(new java.awt.Point(200, 400), nativePress.getPoint());
		assertEquals(MouseEvent.BUTTON1, nativePress.getButton());
		screen.menu = null;
		render();
		// A second button can be pressed on the graph before the menu button lifts.
		assertTrue(mouse.processMousePressed(new MouseEvent(new Canvas(), MouseEvent.MOUSE_PRESSED,
			0, 0, 200, 400, 1, false, MouseEvent.BUTTON3)).isConsumed());
		assertFalse(mouse.processMouseReleased(new MouseEvent(new Canvas(), MouseEvent.MOUSE_RELEASED,
			0, 0, 200, 400, 1, false, MouseEvent.BUTTON1)).isConsumed());
		assertFalse(mouse.processMouseClicked(new MouseEvent(new Canvas(), MouseEvent.MOUSE_CLICKED,
			0, 0, 200, 400, 1, false, MouseEvent.BUTTON1)).isConsumed());
		assertTrue(received.isEmpty());
		assertTrue(mouse.processMousePressed(press(200, 400)).isConsumed());
		assertTrue(received.isEmpty());
	}

	@Test
	public void nestedMenuOutsideRootOwnsRangeButtonClick()
	{
		history.update();
		screen.menu = menu(new Rectangle(0, 240, 90, 90),
			menu(new Rectangle(90, 270, 90, 90), menu(new Rectangle(180, 300, 90, 90))));
		render();
		assertFalse(mouse.processMousePressed(press(200, 345)).isConsumed());
		assertEquals(PriceHistoryRange.DAY, range);
		assertTrue(mouse.processMousePressed(press(100, 370)).isConsumed());
	}

	@Test
	public void overrideCoversEarlierChartAndStopsItsPriceListenerUntilHidden()
	{
		OfferGraphChartOverlay competitor = new OfferGraphChartOverlay();
		int[] changes = {0};
		mouse.registerMouseListener(new MouseAdapter()
		{
			@Override
			public MouseEvent mousePressed(MouseEvent event)
			{
				changes[0]++;
				return event;
			}

			@Override
			public MouseEvent mouseClicked(MouseEvent event)
			{
				changes[0]++;
				return event;
			}
		});
		competitors.add(competitor);
		mode = PriceHistoryMode.OVERRIDE;
		assertEquals(competitor.getLayer(), overlay.getLayer());
		assertTrue(overlay.getPriority() > competitor.getPriority());
		for (PriceSnapshot result : new PriceSnapshot[] {reply, null,
			PriceSnapshot.of(NOW - 86400, NOW, 300, Arrays.asList(new PricePoint(NOW, null, null))),
			PriceSnapshot.unavailable(NOW - 86400, NOW, 300)})
		{
			history.close();
			reply = result;
			history.update();
			canvas.setRGB(200, 400, 0);
			render();
			int cleanPixel = canvas.getRGB(200, 400);
			Graphics2D graphics = canvas.createGraphics();
			competitor.render(graphics);
			graphics.dispose();
			render();
			assertEquals(cleanPixel, canvas.getRGB(200, 400));
			assertEquals("cover the chart below the plot", canvas.getRGB(0, 495), canvas.getRGB(200, 495));
			assertTrue(mouse.processMousePressed(press(200, 495)).isConsumed());
			mouse.processMousePressed(press(200, 400));
			mouse.processMouseClicked(new MouseEvent(new Canvas(), MouseEvent.MOUSE_CLICKED,
				0, 0, 200, 400, 1, false, MouseEvent.BUTTON1));
			assertEquals(0, changes[0]);
		}
		mouse.processMousePressed(press(200, 345));
		assertEquals(PriceHistoryRange.WEEK, range);
		mouse.processMousePressed(press(200, 300));
		assertEquals(1, changes[0]);
		mode = PriceHistoryMode.AUTO;
		render();
		assertFalse(mouse.processMousePressed(press(200, 400)).isConsumed());
		mode = PriceHistoryMode.OVERRIDE;
		render();
		assertTrue(mouse.processMousePressed(press(200, 400)).isConsumed());
		screen.openPricePrompt();
		render();
		mouse.processMousePressed(press(200, 400));
		assertEquals(3, changes[0]);
		screen.closePrompt();
		render();
		overlay.stop();
		mouse.processMousePressed(press(200, 400));
		assertEquals(4, changes[0]);
	}

	@Test
	public void stretchedCoordinatesAreTranslatedBeforePriceClicksAreBlocked()
	{
		screen.stretched = true;
		mouse.registerMouseListener(new MouseAdapter()
		{
			@Override
			public MouseEvent mousePressed(MouseEvent event)
			{
				return press(event.getX() / 2, event.getY() / 2);
			}
		});
		mouse.registerMouseListener(new MouseAdapter()
		{
			@Override
			public MouseEvent mousePressed(MouseEvent event)
			{
				assertEquals(200, event.getY());
				return event;
			}
		});
		mode = PriceHistoryMode.OVERRIDE;
		competitors.add(new OfferGraphChartOverlay());
		history.update();
		render();
		assertTrue(mouse.processMousePressed(press(400, 690)).isConsumed());
		assertEquals(PriceHistoryRange.WEEK, range);
		assertFalse(mouse.processMousePressed(press(400, 400)).isConsumed());
	}

	@Test
	public void autoExplainsUnsafeConflicts()
	{
		competitors.add(new ChatboxPriceGraphOverlay());
		history.update();
		assertEquals(1, screen.messages);
	}

	@Test
	public void unsafeGraphAppearingBetweenTicksReleasesInputAndExplainsOnce()
	{
		mode = PriceHistoryMode.OVERRIDE;
		history.update();
		render();
		assertTrue(mouse.processMousePressed(press(200, 400)).isConsumed());
		competitors.add(new ChatboxPriceGraphOverlay());
		canvas.setRGB(200, 400, 0);
		render();
		assertEquals(0, canvas.getRGB(200, 400));
		assertFalse(mouse.processMousePressed(press(200, 400)).isConsumed());
		history.update();
		history.update();
		assertEquals(1, screen.messages);
		competitors.clear();
		history.update();
		render();
		assertTrue(mouse.processMousePressed(press(200, 400)).isConsumed());
	}

	private static final class ChatboxPriceGraphOverlay extends Overlay
	{
		ChatboxPriceGraphOverlay()
		{
			setLayer(OverlayLayer.ALWAYS_ON_TOP);
		}

		@Override
		public java.awt.Dimension render(Graphics2D graphics)
		{
			return null;
		}
	}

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
		assertTrue(mouse.processMousePressed(press(200, 345)).isConsumed());
		assertEquals(PriceHistoryRange.WEEK, range);
		render();
		assertTrue(mouse.processMousePressed(press(470, 345)).isConsumed());
		assertEquals(PriceHistoryRange.YEAR, range);
	}

	@Test
	public void clicksInsideTheGraphAreConsumedSoTheyNeverReachTheOffer()
	{
		history.update();
		screen.mouse = new Point(200, 400);
		render();

		assertTrue(mouse.processMousePressed(press(200, 400)).isConsumed());
		assertTrue(mouse.processMouseReleased(new MouseEvent(new Canvas(), MouseEvent.MOUSE_RELEASED,
			0, 0, 200, 400, 1, false, MouseEvent.BUTTON1)).isConsumed());
		assertFalse("the chat tab buttons stay clickable", mouse.processMousePressed(press(200, 495)).isConsumed());
		assertFalse("the GE interface above stays clickable", mouse.processMousePressed(press(200, 300)).isConsumed());
	}

	@Test
	public void clicksPassOnceThePromptHidesTheGraph()
	{
		history.update();
		render();
		screen.openPricePrompt();
		overlay.checkSelection();

		assertFalse(mouse.processMousePressed(press(200, 400)).isConsumed());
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
