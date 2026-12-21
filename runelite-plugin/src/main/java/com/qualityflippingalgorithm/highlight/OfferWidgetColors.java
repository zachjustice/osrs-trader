package com.qualityflippingalgorithm.highlight;

import javax.inject.Singleton;

/** The two GE offer price locations shared by the buy and sell highlighters. */
@Singleton
public final class OfferWidgetColors
{
	final PaintedWidget chatboxInput = new PaintedWidget();
	final PaintedWidget priceField = new PaintedWidget();
}
