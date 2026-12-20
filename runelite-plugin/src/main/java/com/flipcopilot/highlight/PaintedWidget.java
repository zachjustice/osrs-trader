package com.flipcopilot.highlight;

import javax.annotation.Nullable;
import net.runelite.api.widgets.Widget;

/**
 * One widget instance a highlighter has painted, with the text color it had
 * before. Restoring targets that instance, never a fresh lookup by id: the
 * client can replace the widget at the same id, and the replacement has its
 * own color to keep. Client thread only.
 */
final class PaintedWidget
{
	@Nullable
	private Widget widget;
	private int originalColor;

	/**
	 * Takes ownership of {@code next} and returns its original color. A
	 * different instance owned before is restored first, so a replacement
	 * never inherits the color captured from the widget it replaced.
	 */
	int claim(Widget next)
	{
		if (widget != next)
		{
			release();
			widget = next;
			originalColor = next.getTextColor();
		}
		return originalColor;
	}

	/** Restores the owned widget, if any, and ends ownership. Idempotent. */
	void release()
	{
		if (widget != null)
		{
			widget.setTextColor(originalColor);
			widget = null;
		}
	}
}
