package com.qualityflippingalgorithm.history;

import java.awt.Rectangle;
import java.awt.geom.Point2D;
import java.time.Instant;
import java.time.ZoneId;
import java.time.format.DateTimeFormatter;
import java.util.ArrayList;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * Places a snapshot with trades inside a plot rectangle. The time axis is
 * the snapshot's whole fixed window, and each line breaks on its own where
 * its average is missing or an interval is absent.
 */
final class PriceHistoryPlot
{
	private static final DateTimeFormatter MONTH_DAY = DateTimeFormatter.ofPattern("MMM d");
	private static final DateTimeFormatter DATE_TIME = DateTimeFormatter.ofPattern("MMM d HH:mm");
	private static final DateTimeFormatter HOUR_MINUTE = DateTimeFormatter.ofPattern("HH:mm");
	// A plain hyphen: the RuneScape small font has no en dash glyph.
	static final String MISSING = "-";

	final Rectangle area;
	final PriceSnapshot snapshot;
	final PriceAxis axis;

	private PriceHistoryPlot(Rectangle area, PriceSnapshot snapshot, PriceAxis axis)
	{
		this.area = area;
		this.snapshot = snapshot;
		this.axis = axis;
	}

	/** Null unless the snapshot has trades to draw. */
	@Nullable
	static PriceHistoryPlot of(Rectangle area, PriceSnapshot snapshot)
	{
		PriceAxis axis = snapshot.outcome == PriceSnapshot.Outcome.TRADES ? PriceAxis.fit(snapshot) : null;
		return axis == null ? null : new PriceHistoryPlot(new Rectangle(area), snapshot, axis);
	}

	double x(long timestampSec)
	{
		double span = Math.max(1, snapshot.endSec - snapshot.startSec);
		return area.x + (timestampSec - snapshot.startSec) / span * area.width;
	}

	double y(long gp)
	{
		return area.y + area.height - (double) (gp - axis.lower) / (axis.upper - axis.lower) * area.height;
	}

	/** Connected runs of one line; a run of a single point is drawn as a dot. */
	List<List<Point2D.Double>> runs(PricePoint.Side side)
	{
		List<List<Point2D.Double>> runs = new ArrayList<>();
		List<Point2D.Double> run = null;
		long previous = Long.MIN_VALUE;
		for (PricePoint point : snapshot.points)
		{
			Integer value = point.value(side);
			boolean adjacent = run != null && point.timestampSec - previous <= snapshot.stepSec;
			if (value == null)
			{
				run = null;
				continue;
			}
			if (!adjacent)
			{
				run = new ArrayList<>();
				runs.add(run);
			}
			run.add(new Point2D.Double(x(point.timestampSec), y(value)));
			previous = point.timestampSec;
		}
		return runs;
	}

	/** The interval nearest the mouse, or null when the mouse is outside the plot. */
	@Nullable
	PricePoint hover(int mouseX, int mouseY)
	{
		if (!area.contains(mouseX, mouseY))
		{
			return null;
		}
		PricePoint nearest = null;
		double distance = Double.MAX_VALUE;
		for (PricePoint point : snapshot.points)
		{
			double d = Math.abs(x(point.timestampSec) - mouseX);
			if (d < distance)
			{
				nearest = point;
				distance = d;
			}
		}
		return nearest;
	}

	List<Long> ticks()
	{
		return Collections.unmodifiableList(axis.ticks());
	}

	String axisTime(long timestampSec, ZoneId zone)
	{
		return (multiDay() ? MONTH_DAY : HOUR_MINUTE)
			.format(Instant.ofEpochSecond(timestampSec).atZone(zone));
	}

	String intervalText(PricePoint point, ZoneId zone)
	{
		String date = multiDay()
			? DATE_TIME.format(Instant.ofEpochSecond(point.timestampSec).atZone(zone))
			: time(point.timestampSec, zone);
		return hoverText(point, date);
	}

	private boolean multiDay()
	{
		return snapshot.endSec - snapshot.startSec > PriceHistoryRange.DAY.durationSec;
	}

	static String hoverText(PricePoint point, ZoneId zone)
	{
		return hoverText(point, time(point.timestampSec, zone));
	}

	private static String hoverText(PricePoint point, String date)
	{
		return date + "   Insta-buy " + gp(point.high) + "   Insta-sell " + gp(point.low);
	}

	static String time(long timestampSec, ZoneId zone)
	{
		return HOUR_MINUTE.format(Instant.ofEpochSecond(timestampSec).atZone(zone));
	}

	static String gp(@Nullable Number value)
	{
		return value == null ? MISSING : String.format("%,d gp", value.longValue());
	}
}
