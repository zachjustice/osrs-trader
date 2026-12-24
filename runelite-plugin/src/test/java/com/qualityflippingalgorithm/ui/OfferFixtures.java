package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.offers.CapturedOffer;
import java.util.List;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;

import static net.runelite.api.GrandExchangeOfferState.BOUGHT;
import static net.runelite.api.GrandExchangeOfferState.BUYING;
import static net.runelite.api.GrandExchangeOfferState.SELLING;
import static net.runelite.api.GrandExchangeOfferState.SOLD;

final class OfferFixtures
{
	static List<CapturedOffer> active()
	{
		return List.of(slot(0, BUYING, 554, "Fire rune", 4, 378, 1000),
			slot(1, SELLING, 385, "Shark", 927, 200, 600),
			slot(2, BUYING, 561, "Nature rune", 158, 0, 1232));
	}

	static List<CapturedOffer> member()
	{
		List<CapturedOffer> rows = new java.util.ArrayList<>(active());
		rows.add(slot(3, SELLING, 1965, "Cabbage", 4, 198, 5000));
		rows.add(slot(4, BUYING, 11212, "Dragon arrow", 1550, 5, 2000));
		rows.add(slot(5, BUYING, 563, "Law rune", 121, 2500, 3000));
		rows.add(slot(6, SELLING, 4151, "Abyssal whip", 1200000, 2, 5));
		rows.add(slot(7, BOUGHT, 556, "Air rune", 5, 2000, 2000));
		return rows;
	}

	static List<CapturedOffer> collectedSoon()
	{
		return List.of(active().get(0), slot(1, SOLD, 385, "Shark", 927, 600, 600),
			slot(2, BOUGHT, 561, "Nature rune", 158, 1232, 1232));
	}

	static CapturedOffer slot(int slot, GrandExchangeOfferState state, int id, String name, long price,
		int filled, int total)
	{
		return new CapturedOffer(slot, new GrandExchangeOffer()
		{
			public GrandExchangeOfferState getState() { return state; }
			public int getItemId() { return id; }
			public int getQuantitySold() { return filled; }
			public int getTotalQuantity() { return total; }
			public long getPrice() { return price; }
			public long getSpent() { return price * filled; }
		}, name);
	}
}
