package com.qualityflippingalgorithm.ui;

import static org.junit.Assert.assertEquals;

import java.util.List;
import org.junit.Test;

public class CapacityReasonTest
{
	@Test
	public void parseKeepsTheServerOrderAndSkipsUnknownNames()
	{
		assertEquals(List.of(CapacityReason.OPEN_OFFER, CapacityReason.GOLD),
			CapacityReason.parse(List.of("open_offer", "a_reason_from_a_newer_server", "gold")));
	}

	@Test
	public void everyServerReasonIsKnown()
	{
		// internal/tradelog/web/quote_api.go's capacityReason constants.
		assertEquals(5, CapacityReason.parse(
			List.of("held_item", "open_offer", "slots", "gold", "buy_limit_estimate")).size());
	}
}
