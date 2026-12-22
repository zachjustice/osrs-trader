package com.qualityflippingalgorithm.history;

import java.awt.Canvas;
import java.awt.FontMetrics;
import java.awt.Rectangle;
import java.awt.geom.Point2D;
import java.time.ZoneOffset;
import java.util.Arrays;
import java.util.List;
import net.runelite.client.ui.FontManager;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

public class PriceHistoryPlotTest
{
	// A 1,000 px wide plot over a 1,000 s window puts one second on one pixel.
	private static final Rectangle AREA = new Rectangle(100, 50, 1000, 120);
	private static final PricePoint A = new PricePoint(100, 200, 100);
	private static final PricePoint B = new PricePoint(400, null, 150);
	private static final PricePoint C = new PricePoint(700, 190, null);
	private static final PricePoint D = new PricePoint(1000, 180, 120);
	private static final PriceSnapshot SNAPSHOT = PriceSnapshot.of(0, 1000, 300, Arrays.asList(A, B, C, D));

	private static PriceHistoryPlot plot()
	{
		return PriceHistoryPlot.of(AREA, SNAPSHOT);
	}

	private static List<Double> xs(List<Point2D.Double> run)
	{
		Double[] xs = new Double[run.size()];
		for (int i = 0; i < xs.length; i++)
		{
			xs[i] = run.get(i).x;
		}
		return Arrays.asList(xs);
	}

	@Test
	public void eachLineBreaksOnlyWhereItsOwnAverageIsMissing()
	{
		List<List<Point2D.Double>> high = plot().runs(PricePoint.Side.HIGH);
		List<List<Point2D.Double>> low = plot().runs(PricePoint.Side.LOW);

		assertEquals(2, high.size());
		assertEquals(Arrays.asList(200.0), xs(high.get(0)));
		assertEquals(Arrays.asList(800.0, 1100.0), xs(high.get(1)));
		assertEquals(2, low.size());
		assertEquals(Arrays.asList(200.0, 500.0), xs(low.get(0)));
		assertEquals(Arrays.asList(1100.0), xs(low.get(1)));
	}

	@Test
	public void anAbsentIntervalBreaksBothLines()
	{
		PriceSnapshot skipped = PriceSnapshot.of(0, 1000, 300, Arrays.asList(
			new PricePoint(100, 150, 140), new PricePoint(400, 150, 140), new PricePoint(1000, 150, 140)));
		PriceHistoryPlot plot = PriceHistoryPlot.of(AREA, skipped);

		assertEquals(2, plot.runs(PricePoint.Side.HIGH).size());
		assertEquals(2, plot.runs(PricePoint.Side.LOW).size());
	}

	@Test
	public void theTimeAxisIsTheWholeWindowNotTheTradedSpan()
	{
		PriceHistoryPlot plot = plot();

		assertEquals("data starting late keeps the window start at the left edge", 100.0, plot.x(0), 1e-9);
		assertEquals(200.0, plot.x(A.timestampSec), 1e-9);
		assertEquals(1100.0, plot.x(1000), 1e-9);
	}

	@Test
	public void pricesMapOntoTheSharedAxis()
	{
		// Values 100-200 scale to 90-210 GP across the 120 px plot height.
		PriceHistoryPlot plot = plot();

		assertEquals(170.0, plot.y(90), 1e-9);
		assertEquals(50.0, plot.y(210), 1e-9);
		assertEquals(160.0, plot.y(100), 1e-9);
	}

	@Test
	public void hoverPicksTheNearestIntervalInsideThePlotOnly()
	{
		PriceHistoryPlot plot = plot();

		assertSame(B, plot.hover(649, 100));
		assertSame(C, plot.hover(651, 100));
		assertSame(A, plot.hover(100, 100));
		assertNull("left of the plot", plot.hover(99, 100));
		assertNull("below the plot", plot.hover(500, 170));
	}

	@Test
	public void hoverShowsTimeAndBothPricesWithADashForAMissingValue()
	{
		FontMetrics metrics = new Canvas().getFontMetrics(FontManager.getRunescapeSmallFont());
		PricePoint point = new PricePoint(1_700_006_100L, 1_234_567, 1_200_000);
		String both = plot().intervalText(point, ZoneOffset.UTC, metrics, AREA.width);
		assertTrue(both, both.startsWith("23:55"));
		assertTrue(both, both.contains("1,234,567 gp"));
		assertTrue(both, both.contains("1,200,000 gp"));

		String missingHigh = plot().intervalText(B, ZoneOffset.UTC, metrics, AREA.width);
		assertTrue(missingHigh, missingHigh.matches(".*Insta-buy " + PriceHistoryPlot.MISSING + " .*Insta-sell 150 gp"));
		String missingLow = plot().intervalText(C, ZoneOffset.UTC, metrics, AREA.width);
		assertTrue(missingLow, missingLow.matches(".*Insta-buy 190 gp .*Insta-sell " + PriceHistoryPlot.MISSING));
	}

	@Test
	public void weeklyDatesFitBetweenTheWindowEdgesOnNarrowPlots()
	{
		FontMetrics metrics = new Canvas().getFontMetrics(FontManager.getRunescapeSmallFont());
		long end = 1_716_854_400L; // May 28, 2024 at midnight UTC.
		PriceSnapshot week = PriceSnapshot.of(end - 604800, end, 3600, Arrays.asList(new PricePoint(end, 120, 100)));
		Rectangle narrow = new Rectangle(82, 42, 206, 30);
		List<PriceHistoryPlot.TimeLabel> labels = PriceHistoryPlot.of(narrow, week).timeLabels(ZoneOffset.UTC, metrics);

		assertEquals("May 21", labels.get(0).text);
		assertEquals("May 28", labels.get(labels.size() - 1).text);
		int right = narrow.x;
		for (PriceHistoryPlot.TimeLabel label : labels)
		{
			assertTrue(label.text + " overlaps the previous date", label.x >= right);
			right = label.x + metrics.stringWidth(label.text);
		}
		assertTrue(right <= narrow.getMaxX());
	}

	@Test
	public void compactHoverKeepsTheDateTimeAndExactPricesOnOneLine()
	{
		FontMetrics metrics = new Canvas().getFontMetrics(FontManager.getRunescapeSmallFont());
		PricePoint point = new PricePoint(1_716_926_400L, 2_000_000_008, 2_000_000_000);
		PriceSnapshot week = PriceSnapshot.of(point.timestampSec - 604800, point.timestampSec, 300, Arrays.asList(point));
		int width = 288; // 300 px Chatbox with 6 px padding on each side.
		String text = PriceHistoryPlot.of(AREA, week).intervalText(point, ZoneOffset.UTC, metrics, width);

		assertTrue(text, text.startsWith("May 28 20:00"));
		assertTrue(text, text.contains("2,000,000,008"));
		assertTrue(text, text.contains("2,000,000,000"));
		assertTrue(text + " needs " + metrics.stringWidth(text) + " px", metrics.stringWidth(text) <= width);
	}

	@Test
	public void emptyAndFailedSnapshotsHaveNothingToPlot()
	{
		PriceSnapshot empty = PriceSnapshot.of(0, 1000, 300, Arrays.asList(new PricePoint(100, null, null)));
		assertEquals(PriceSnapshot.Outcome.NO_TRADES, empty.outcome);
		assertNull(PriceHistoryPlot.of(AREA, empty));
		assertNull(PriceHistoryPlot.of(AREA, PriceSnapshot.unavailable(0, 1000, 300)));
	}
}
