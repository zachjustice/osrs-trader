package com.qualityflippingalgorithm.history;

/** The trailing window and corresponding Wiki average interval. */
public enum PriceHistoryRange
{
	DAY("1d", 1, "5m", 300),
	WEEK("1wk", 7, "1h", 3600),
	MONTH("1mo", 30, "6h", 21600),
	YEAR("1yr", 365, "24h", 86400);

	final String label;
	final long durationSec;
	final String timestep;
	final long stepSec;

	PriceHistoryRange(String label, long days, String timestep, long stepSec)
	{
		this.label = label;
		this.durationSec = days * 86400;
		this.timestep = timestep;
		this.stepSec = stepSec;
	}
}
