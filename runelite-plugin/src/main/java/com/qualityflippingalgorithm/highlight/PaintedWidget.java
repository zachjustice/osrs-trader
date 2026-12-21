package com.qualityflippingalgorithm.highlight;

import javax.annotation.Nullable;
import net.runelite.api.widgets.Widget;

/**
 * Owns one widget location for either the buy or sell highlighter. The capture
 * follows the actual widget instance. Switching offer sides keeps the original
 * color when the game reuses the widget, and releases from the former owner
 * cannot undo the successor's paint. Client thread only.
 */
final class PaintedWidget
{
	enum Owner
	{
		BUY, SELL
	}

	private static final class Capture
	{
		private final Owner owner;
		private final Widget widget;
		private final int originalColor;

		private Capture(Owner owner, Widget widget, int originalColor)
		{
			this.owner = owner;
			this.widget = widget;
			this.originalColor = originalColor;
		}
	}

	@Nullable
	private Capture capture;

	/** Claims a widget and returns its color prior to either side's paint. */
	int claim(Owner owner, Widget next)
	{
		if (capture == null || capture.widget != next)
		{
			restore();
			capture = new Capture(owner, next, next.getTextColor());
		}
		else if (capture.owner != owner)
		{
			capture = new Capture(owner, next, capture.originalColor);
		}
		return capture.originalColor;
	}

	/** Restores the captured widget only if the caller still owns it. */
	void release(Owner owner)
	{
		if (capture != null && capture.owner == owner)
		{
			restore();
		}
	}

	private void restore()
	{
		if (capture != null)
		{
			capture.widget.setTextColor(capture.originalColor);
			capture = null;
		}
	}
}
