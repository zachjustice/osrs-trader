package com.qualityflippingalgorithm.ui;

import java.util.ArrayList;
import java.util.Collection;
import java.util.List;

/**
 * One personal constraint the server names in a Quote's {@code
 * capacity_reasons} (internal/tradelog/web/quote_api.go's {@code
 * capacityReason}), with the Sidebar's sentence for it. A reason explains why
 * this Account cannot take the whole proposal; a market or profile rejection
 * is reported separately.
 */
enum CapacityReason
{
	HELD_ITEM("held_item", "You still hold purchased units."),
	OPEN_OFFER("open_offer", "This item has an active Offer."),
	SLOTS("slots", "No free Slots for a new buy."),
	GOLD("gold", "Spendable gold limits this buy."),
	BUY_LIMIT_ESTIMATE("buy_limit_estimate", "The estimated four-hour buy limit reduces this buy.");

	private final String wireName;
	private final String notice;

	CapacityReason(String wireName, String notice)
	{
		this.wireName = wireName;
		this.notice = notice;
	}

	String notice()
	{
		return notice;
	}

	/** The known reasons among {@code wireNames}, in their order. A name this Plugin does not know is skipped, not an error. */
	static List<CapacityReason> parse(Collection<String> wireNames)
	{
		List<CapacityReason> out = new ArrayList<>();
		for (String name : wireNames)
		{
			for (CapacityReason reason : values())
			{
				if (reason.wireName.equals(name))
				{
					out.add(reason);
				}
			}
		}
		return List.copyOf(out);
	}
}
