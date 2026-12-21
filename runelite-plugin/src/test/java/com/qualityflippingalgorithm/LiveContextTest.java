package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.ActiveOffer;
import java.util.List;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.fail;

public class LiveContextTest
{
	@Test
	public void memberKeepsEightSlotsOnFreeWorld()
	{
		LiveContext context = new LiveContext(1_000, 7, List.of(new ActiveOffer(7, 554, true)), 0,
			"member", true);
		assertEquals(7, context.freeSlots());
		assertEquals(7, context.activeOffers().get(0).slot());
	}

	@Test
	public void freeCharacterRemainsLimitedToThreeSlots()
	{
		for (int freeSlots : new int[]{4, 8})
		{
			try
			{
				new LiveContext(1_000, freeSlots, List.of(), 0, "f2p", true);
				fail("accepted " + freeSlots + " free Slots for a F2P Character");
			}
			catch (IllegalArgumentException expected)
			{
				// The client must reject an impossible game-state read before sending it.
			}
		}
	}
}
