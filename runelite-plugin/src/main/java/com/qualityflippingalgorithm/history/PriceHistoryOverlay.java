package com.qualityflippingalgorithm.history;

import java.awt.BasicStroke;
import java.awt.Color;
import java.awt.Dimension;
import java.awt.FontMetrics;
import java.awt.Graphics2D;
import java.awt.Rectangle;
import java.awt.RenderingHints;
import java.awt.Stroke;
import java.awt.event.MouseEvent;
import java.awt.geom.Path2D;
import java.awt.geom.Point2D;
import java.time.ZoneId;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.api.Menu;
import net.runelite.api.MenuEntry;
import net.runelite.client.input.MouseAdapter;
import net.runelite.client.input.MouseManager;
import net.runelite.client.ui.FontManager;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayLayer;
import net.runelite.client.ui.overlay.OverlayPosition;

/**
 * Draws the read-only Price History graph over the Chatbox's chat lines.
 * It never touches a widget, so native titles and Suggestion lines are
 * untouched; it only draws while no prompt is open. Hovering shows the
 * nearest interval's time and both prices in place of the legend, keeping
 * the full plot visible. Native menus and submenus keep the release
 * and click even if a selection closes the menu on press,
 * bypassing later plugin listeners when covering Flipping Utilities.
 * Other mouse presses inside the graph are consumed, so
 * the Flipping Utilities chart underneath cannot set an offer price.
 * The input guard lives only while the graph is visible. Client ticks
 * release it even when a prompt opens between rendered frames.
 */
@Singleton
public class PriceHistoryOverlay extends Overlay
{
	static final float GRAPH_PRIORITY = PRIORITY_HIGH;
	static final String NO_TRADES = "No trades";
	static final String UNAVAILABLE = "History unavailable";

	private static final Color BACKGROUND = new Color(0x2B, 0x25, 0x1C);
	private static final Color GRID = new Color(255, 255, 255, 40);
	private static final Color TEXT = new Color(0xFF, 0x98, 0x1F);
	private static final Color MUTED = new Color(0xC8, 0xC8, 0xC8);
	static final Color INSTA_BUY = new Color(0x4C, 0xC9, 0x4C);
	static final Color INSTA_SELL = new Color(0xE0, 0x6A, 0x4A);
	private static final int PAD = 6;

	private final Client client;
	private final ChatboxPriceHistory history;
	// The area drawn last frame, read by the mouse listener on the AWT thread.
	private volatile Controls drawn;
	private MouseManager mouse;
	private MouseAdapter clickGuard;

	private enum PressOwner { GAME, GRAPH }

	private final class ClickGuard extends MouseAdapter
	{
		// AWT only. A drag can omit the click, so each press replaces the previous owner.
		private final Map<Integer, PressOwner> presses = new HashMap<>();

		@Override
		public MouseEvent mousePressed(MouseEvent event)
		{
			return route(event, null);
		}

		@Override
		public MouseEvent mouseReleased(MouseEvent event)
		{
			return route(event, presses.get(event.getButton()));
		}

		@Override
		public MouseEvent mouseClicked(MouseEvent event)
		{
			return route(event, presses.remove(event.getButton()));
		}

		private MouseEvent route(MouseEvent event, PressOwner owner)
		{
			// MouseManager still calls its first listener for blocked extra buttons.
			if (event.isConsumed())
			{
				return event;
			}
			Controls controls = drawn;
			java.awt.Point point = event.getPoint();
			boolean inside = controls != null && controls.frame.coverage.contains(point);
			int button = event.getButton();
			if (owner == null)
			{
				owner = inside && !controls.onMenu(point) ? PressOwner.GRAPH : PressOwner.GAME;
			}
			if (event.getID() == MouseEvent.MOUSE_PRESSED)
			{
				presses.put(button, owner);
			}
			if (!inside)
			{
				return event;
			}
			if (owner == PressOwner.GAME)
			{
				return controls.frame.coversChart ? new NativeMenuEvent(event) : event;
			}
			event.consume();
			if (event.getID() == MouseEvent.MOUSE_PRESSED && button == MouseEvent.BUTTON1)
			{
				selectRange(controls, point);
			}
			return event;
		}
	}

	@Inject
	public PriceHistoryOverlay(Client client, ChatboxPriceHistory history)
	{
		this.client = client;
		this.history = history;
		setPosition(OverlayPosition.DYNAMIC);
		setLayer(OverlayLayer.ABOVE_WIDGETS);
		setPriority(GRAPH_PRIORITY);
	}

	public void checkSelection()
	{
		if (drawn == null)
		{
			history.checkSelection();
		}
		else if (history.frame() == null)
		{
			show(null);
		}
	}

	public synchronized void start(MouseManager mouse)
	{
		this.mouse = mouse;
	}

	public synchronized void stop()
	{
		show(null);
		mouse = null;
	}

	// Stretched Mode inserts its coordinate translator at zero. Keep it ahead
	// of the guard, which must run before ordinary listeners like Flipping Utilities.
	private synchronized boolean show(Controls controls)
	{
		if (mouse == null)
		{
			return false;
		}
		if (drawn == null && controls != null)
		{
			clickGuard = new ClickGuard();
			mouse.registerMouseListener(client.isStretchedEnabled() ? 1 : 0, clickGuard);
		}
		else if (drawn != null && controls == null)
		{
			mouse.unregisterMouseListener(clickGuard);
			clickGuard = null;
		}
		drawn = controls;
		return controls != null;
	}

	private void selectRange(Controls controls, java.awt.Point point)
	{
		for (PriceHistoryRange range : PriceHistoryRange.values())
		{
			if (controls.button(range).contains(point))
			{
				history.selectRange(controls.frame, range);
				break;
			}
		}
	}

	// RuneLite 1.13.10 MouseManager checks isConsumed once after each listener,
	// then Hooks returns that same event to the game. Stop only the listener loop.
	private static final class NativeMenuEvent extends MouseEvent
	{
		private boolean inMouseManager = true;

		NativeMenuEvent(MouseEvent event)
		{
			super(event.getComponent(), event.getID(), event.getWhen(), event.getModifiersEx(),
				event.getX(), event.getY(), event.getXOnScreen(), event.getYOnScreen(),
				event.getClickCount(), event.isPopupTrigger(), event.getButton());
		}

		@Override
		public boolean isConsumed()
		{
			if (inMouseManager)
			{
				inMouseManager = false;
				return true;
			}
			return super.isConsumed();
		}
	}

	private static void collectMenus(Menu menu, List<Rectangle> bounds)
	{
		if (menu == null || menu.getMenuWidth() <= 0 || menu.getMenuHeight() <= 0)
		{
			return;
		}
		bounds.add(new Rectangle(menu.getMenuX(), menu.getMenuY(), menu.getMenuWidth(), menu.getMenuHeight()));
		for (MenuEntry entry : menu.getMenuEntries())
		{
			collectMenus(entry.getSubMenu(), bounds);
		}
	}

	@Override
	public Dimension render(Graphics2D graphics)
	{
		ChatboxPriceHistory.Frame frame = history.frame();
		if (frame == null)
		{
			show(null);
			return null;
		}
		Rectangle area = frame.area;
		graphics.setRenderingHint(RenderingHints.KEY_ANTIALIASING, RenderingHints.VALUE_ANTIALIAS_ON);
		graphics.setFont(FontManager.getRunescapeSmallFont());
		FontMetrics metrics = graphics.getFontMetrics();
		int line = metrics.getHeight();
		List<Rectangle> menus = List.of();
		if (client.isMenuOpen())
		{
			menus = new ArrayList<>();
			collectMenus(client.getMenu(), menus);
		}
		Controls controls = new Controls(frame, line + PAD, menus);
		if (!show(controls))
		{
			return null;
		}
		graphics.setColor(BACKGROUND);
		graphics.fill(frame.coverage);
		for (PriceHistoryRange range : PriceHistoryRange.values())
		{
			Rectangle button = controls.button(range);
			graphics.setColor(range == frame.range ? GRID : BACKGROUND);
			graphics.fill(button);
			graphics.setColor(range == frame.range ? TEXT : MUTED);
			graphics.drawString(range.label, button.x + (button.width - metrics.stringWidth(range.label)) / 2,
				button.y + (button.height - line) / 2 + metrics.getAscent());
		}
		int headerY = area.y + controls.height + PAD + metrics.getAscent();
		PriceSnapshot snapshot = frame.snapshot;
		if (snapshot == null || snapshot.outcome != PriceSnapshot.Outcome.TRADES)
		{
			drawLegend(graphics, metrics, area, headerY);
			String message = snapshot == null ? "Loading..." :
				snapshot.outcome == PriceSnapshot.Outcome.NO_TRADES ? NO_TRADES : UNAVAILABLE;
			graphics.setColor(TEXT);
			graphics.drawString(message, area.x + (area.width - metrics.stringWidth(message)) / 2,
				area.y + area.height / 2 + metrics.getAscent() / 2);
			return null;
		}
		Rectangle plotArea = new Rectangle(area.x + 2 * PAD, area.y + controls.height + line + 2 * PAD,
			area.width - 4 * PAD, area.height - controls.height - 3 * PAD - 2 * line);
		PriceHistoryPlot plot = PriceHistoryPlot.of(plotArea, snapshot);
		if (plot == null)
		{
			return null;
		}
		// The font is proportional, so even the maximum GP value can be narrower than a tick.
		List<Long> ticks = plot.ticks(line);
		int labelWidth = 0;
		for (long tick : ticks)
		{
			labelWidth = Math.max(labelWidth, metrics.stringWidth(PriceHistoryPlot.price(tick)));
		}
		plot.area.x += labelWidth;
		plot.area.width -= labelWidth;
		drawAxes(graphics, plot, ticks, metrics);
		drawHeaderAndGuide(graphics, plot, metrics, area, headerY);
		Stroke stroke = graphics.getStroke();
		graphics.setStroke(new BasicStroke(1.5f));
		drawLine(graphics, plot.runs(PricePoint.Side.LOW), INSTA_SELL);
		drawLine(graphics, plot.runs(PricePoint.Side.HIGH), INSTA_BUY);
		graphics.setStroke(stroke);
		return null;
	}

	private static void drawAxes(Graphics2D graphics, PriceHistoryPlot plot, List<Long> ticks, FontMetrics metrics)
	{
		Rectangle a = plot.area;
		for (long tick : ticks)
		{
			int y = (int) Math.round(plot.y(tick));
			graphics.setColor(GRID);
			graphics.drawLine(a.x, y, a.x + a.width, y);
			String label = PriceHistoryPlot.price(tick);
			graphics.setColor(MUTED);
			graphics.drawString(label, a.x - PAD - metrics.stringWidth(label), y + metrics.getAscent() / 2);
		}
		for (PriceHistoryPlot.TimeLabel label : plot.timeLabels(ZoneId.systemDefault(), metrics))
		{
			graphics.drawString(label.text, label.x, a.y + a.height + PAD + metrics.getAscent());
		}
	}

	private static void drawLine(Graphics2D graphics, List<List<Point2D.Double>> runs, Color color)
	{
		graphics.setColor(color);
		for (List<Point2D.Double> run : runs)
		{
			if (run.size() == 1)
			{
				Point2D.Double p = run.get(0);
				graphics.fillOval((int) Math.round(p.x) - 1, (int) Math.round(p.y) - 1, 3, 3);
				continue;
			}
			Path2D.Double path = new Path2D.Double();
			path.moveTo(run.get(0).x, run.get(0).y);
			for (int i = 1; i < run.size(); i++)
			{
				path.lineTo(run.get(i).x, run.get(i).y);
			}
			graphics.draw(path);
		}
	}

	private static void drawLegend(Graphics2D graphics, FontMetrics metrics, Rectangle area, int headerY)
	{
		graphics.setColor(INSTA_BUY);
		graphics.drawString("Insta-buy (high)", area.x + PAD, headerY);
		graphics.setColor(INSTA_SELL);
		graphics.drawString("Insta-sell (low)", area.x + PAD + metrics.stringWidth("Insta-buy (high)") + 2 * PAD, headerY);
	}

	private void drawHeaderAndGuide(Graphics2D graphics, PriceHistoryPlot plot, FontMetrics metrics, Rectangle area, int headerY)
	{
		net.runelite.api.Point mouse = client.getMouseCanvasPosition();
		PricePoint point = mouse != null ? plot.hover(mouse.getX(), mouse.getY()) : null;
		if (point == null)
		{
			drawLegend(graphics, metrics, area, headerY);
			return;
		}
		int x = (int) Math.round(plot.x(point.timestampSec));
		graphics.setColor(GRID);
		graphics.drawLine(x, plot.area.y, x, plot.area.y + plot.area.height);
		String text = plot.intervalText(point, ZoneId.systemDefault(), metrics, area.width - 2 * PAD);
		graphics.setColor(TEXT);
		graphics.drawString(text, area.x + PAD, headerY);
	}

	/** Geometry published together with the offer generation for AWT clicks. */
	private static final class Controls
	{
		final ChatboxPriceHistory.Frame frame;
		final int height;
		final List<Rectangle> menus;

		Controls(ChatboxPriceHistory.Frame frame, int height, List<Rectangle> menus)
		{
			this.frame = frame;
			this.height = height;
			this.menus = menus;
		}

		boolean onMenu(java.awt.Point point)
		{
			return menus.stream().anyMatch(menu -> menu.contains(point));
		}

		Rectangle button(PriceHistoryRange range)
		{
			Rectangle area = frame.area;
			int count = PriceHistoryRange.values().length;
			int left = area.x + area.width * range.ordinal() / count;
			int right = area.x + area.width * (range.ordinal() + 1) / count;
			return new Rectangle(left, area.y, right - left, height);
		}
	}
}
