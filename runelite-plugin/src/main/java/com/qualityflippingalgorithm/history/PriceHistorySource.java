package com.qualityflippingalgorithm.history;

import java.util.function.Consumer;

/** Loads one item's trailing history window. Replies arrive on any thread, exactly once. */
interface PriceHistorySource
{
	void fetch(int itemId, PriceHistoryRange range, long startSec, long endSec, Consumer<PriceSnapshot> done);
}
