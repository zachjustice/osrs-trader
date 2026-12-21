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
import java.util.List;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.client.input.MouseAdapter;
import net.runelite.client.ui.FontManager;
import net.runelite.client.ui.overlay.Overlay;
import net.runelite.client.ui.overlay.OverlayLayer;
import net.runelite.client.ui.overlay.OverlayPosition;

/**
 * Draws the read-only Price History graph over the Chatbox's chat lines.
 * It never touches a widget, so native titles and Suggestion lines are
 * untouched; it only draws while no prompt is open. Hovering shows the
 * nearest interval's time and both prices. Mouse presses inside the graph
 * are consumed, so a click there can never reach anything that changes an
 * offer.
 */
@Singleton
public class PriceHistoryOverlay extends Overlay
{
	static final String NO_TRADES = "No trades";
	static final String UNAVAILABLE = "History unavailable";

	private static final Color BACKGROUND = new Color(0x2B, 0x25, 0x1C, 235);
	private static final Color GRID = new Color(255, 255, 255, 40);
	private static final Color TEXT = new Color(0xFF, 0x98, 0x1F);
	private static final Color MUTED = new Color(0xC8, 0xC8, 0xC8);
	static final Color INSTA_BUY = new Color(0x4C, 0xC9, 0x4C);
	static final Color INSTA_SELL = new Color(0xE0, 0x6A, 0x4A);
	private static final int PAD = 6;
	private static final int TIME_LABELS = 4;

	private final Client client;
	private final ChatboxPriceHistory history;
	// The area drawn last frame, read by the mouse listener on the AWT thread.
	private volatile Rectangle drawn;

	private final MouseAdapter clickGuard = new MouseAdapter()
	{
		@Override
		public MouseEvent mousePressed(MouseEvent event)
		{
			return consumeInside(event);
		}

		@Override
		public MouseEvent mouseReleased(MouseEvent event)
		{
			return consumeInside(event);
		}

		@Override
		public MouseEvent mouseClicked(MouseEvent event)
		{
			return consumeInside(event);
		}
	};

	@Inject
	public PriceHistoryOverlay(Client client, ChatboxPriceHistory history)
	{
		this.client = client;
		this.history = history;
		setPosition(OverlayPosition.DYNAMIC);
		setLayer(OverlayLayer.ABOVE_WIDGETS);
	}

	/** Register with MouseManager while the overlay is added. */
	public MouseAdapter clickGuard()
	{
		return clickGuard;
	}

	MouseEvent consumeInside(MouseEvent event)
	{
		Rectangle area = drawn;
		if (area != null && area.contains(event.getPoint()))
		{
			event.consume();
		}
		return event;
	}

	@Override
	public Dimension render(Graphics2D graphics)
	{
		ChatboxPriceHistory.Frame frame = history.frame();
		if (frame == null || frame.snapshot == null)
		{
			drawn = null;
			return null;
		}
		Rectangle area = frame.area;
		drawn = area;
		graphics.setRenderingHint(RenderingHints.KEY_ANTIALIASING, RenderingHints.VALUE_ANTIALIAS_ON);
		graphics.setFont(FontManager.getRunescapeSmallFont());
		graphics.setColor(BACKGROUND);
		graphics.fill(area);
		FontMetrics metrics = graphics.getFontMetrics();
		int line = metrics.getHeight();
		int headerY = area.y + PAD + metrics.getAscent();
		graphics.setColor(INSTA_BUY);
		graphics.drawString("Insta-buy (high)", area.x + PAD, headerY);
		graphics.setColor(INSTA_SELL);
		graphics.drawString("Insta-sell (low)", area.x + PAD + metrics.stringWidth("Insta-buy (high)") + 2 * PAD, headerY);
		graphics.setColor(MUTED);
		String range = "1d";
		graphics.drawString(range, area.x + area.width - PAD - metrics.stringWidth(range), headerY);

		PriceSnapshot snapshot = frame.snapshot;
		if (snapshot.outcome != PriceSnapshot.Outcome.TRADES)
		{
			String message = snapshot.outcome == PriceSnapshot.Outcome.NO_TRADES ? NO_TRADES : UNAVAILABLE;
			graphics.setColor(TEXT);
			graphics.drawString(message, area.x + (area.width - metrics.stringWidth(message)) / 2,
				area.y + area.height / 2 + metrics.getAscent() / 2);
			return null;
		}
		int labelWidth = metrics.stringWidth(PriceHistoryPlot.gp(Integer.MAX_VALUE).replace(" gp", ""));
		Rectangle plotArea = new Rectangle(area.x + PAD + labelWidth + PAD, area.y + PAD + line + PAD,
			area.width - 3 * PAD - labelWidth - PAD, area.height - 3 * PAD - 2 * line);
		PriceHistoryPlot plot = PriceHistoryPlot.of(plotArea, snapshot);
		if (plot == null)
		{
			return null;
		}
		drawAxes(graphics, plot, metrics);
		Stroke stroke = graphics.getStroke();
		graphics.setStroke(new BasicStroke(1.5f));
		drawLine(graphics, plot.runs(PricePoint.Side.LOW), INSTA_SELL);
		drawLine(graphics, plot.runs(PricePoint.Side.HIGH), INSTA_BUY);
		graphics.setStroke(stroke);
		drawHover(graphics, plot, metrics, area, headerY);
		return null;
	}

	private static void drawAxes(Graphics2D graphics, PriceHistoryPlot plot, FontMetrics metrics)
	{
		Rectangle a = plot.area;
		for (long tick : plot.ticks())
		{
			int y = (int) Math.round(plot.y(tick));
			graphics.setColor(GRID);
			graphics.drawLine(a.x, y, a.x + a.width, y);
			String label = String.format("%,d", tick);
			graphics.setColor(MUTED);
			graphics.drawString(label, a.x - PAD - metrics.stringWidth(label), y + metrics.getAscent() / 2);
		}
		ZoneId zone = ZoneId.systemDefault();
		long span = plot.snapshot.endSec - plot.snapshot.startSec;
		for (int i = 0; i <= TIME_LABELS; i++)
		{
			long t = plot.snapshot.startSec + span * i / TIME_LABELS;
			String label = PriceHistoryPlot.time(t, zone);
			int x = (int) Math.round(plot.x(t)) - metrics.stringWidth(label) / 2;
			x = Math.max(a.x, Math.min(x, a.x + a.width - metrics.stringWidth(label)));
			graphics.drawString(label, x, a.y + a.height + PAD + metrics.getAscent());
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

	private void drawHover(Graphics2D graphics, PriceHistoryPlot plot, FontMetrics metrics, Rectangle area, int headerY)
	{
		net.runelite.api.Point mouse = client.getMouseCanvasPosition();
		PricePoint point = mouse != null ? plot.hover(mouse.getX(), mouse.getY()) : null;
		if (point == null)
		{
			return;
		}
		int x = (int) Math.round(plot.x(point.timestampSec));
		graphics.setColor(GRID);
		graphics.drawLine(x, plot.area.y, x, plot.area.y + plot.area.height);
		String text = PriceHistoryPlot.hoverText(point, ZoneId.systemDefault());
		int width = metrics.stringWidth(text);
		int left = area.x + area.width - PAD - width;
		graphics.setColor(BACKGROUND);
		graphics.fillRect(left - PAD, area.y + PAD / 2, width + 2 * PAD, metrics.getHeight() + PAD);
		graphics.setColor(TEXT);
		graphics.drawString(text, left, headerY);
	}
}
