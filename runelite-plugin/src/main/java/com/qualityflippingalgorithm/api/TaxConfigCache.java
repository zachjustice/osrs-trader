package com.qualityflippingalgorithm.api;

import javax.annotation.Nullable;
import javax.inject.Singleton;

/**
 * Holds the most recently fetched {@link TaxConfig}, populated by
 * QfaPlugin's startup (and periodic refresh) fetch of
 * GET /api/tax-config. Read by anything that needs to port flip/tax.py's
 * arithmetic into Java (e.g. the sell-offer break-even highlighter) without
 * each doing its own fetch.
 */
@Singleton
public class TaxConfigCache
{
	@Nullable
	private volatile TaxConfig taxConfig;

	@Nullable
	public TaxConfig get()
	{
		return taxConfig;
	}

	public void set(TaxConfig taxConfig)
	{
		this.taxConfig = taxConfig;
	}
}
