package com.qualityflippingalgorithm.history;

/**
 * Which graph may occupy the Chatbox during offer setup or inspection. Off never draws or
 * requests history. Auto draws unless another detected price graph is
 * showing there (see {@link OtherPriceGraphs}).
 */
public enum PriceHistoryMode
{
	OFF("Off"),
	AUTO("Auto");

	private final String label;

	PriceHistoryMode(String label)
	{
		this.label = label;
	}

	@Override
	public String toString()
	{
		return label;
	}
}
