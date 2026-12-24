package com.qualityflippingalgorithm.ui;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.api.FlipStats;
import java.time.Instant;

/** Earlier purchases and an inclusive week boundary, with overlapping names and IDs. */
final class HistorySample
{
	static final long NOW = Instant.parse("2026-09-08T12:00:00Z").toEpochMilli();
	static final long DAY = 86_400_000L;

	static StatsLedger ledger()
	{
		String first = sale(12, "Rune arrow", 7, 100, 940, 1000, 2000, 94000, 4000);
		String second = sale(12, "Rune arrow", 3, 400, 940, 927, 7200, 376000, -12400);
		String third = sale(120, "Rune arrowtips", 1, 250, 4, 7, 0, 1000, 750);
		String fourth = sale(120, "Rune arrowtips", 30, 50, 8, 5, 0, 400, -150);
		String prior = sale(120, "Rune arrowtips", 31, 10, 9, 10, 0, 90, 10);
		return StatsLedger.of(new Gson().fromJson("{\"items\":[{\"lots\":[" + first + "," + second
			+ "]},{\"lots\":[" + third + "," + fourth + "," + prior + "]}],\"held_buys\":[]}", FlipStats.class));
	}

	private static String sale(int item, String name, int daysAgo, int quantity, int buy, int sell, int tax,
		int cost, int profit)
	{
		return "{\"item_id\":" + item + ",\"item_name\":\"" + name + "\",\"qty\":" + quantity
			+ ",\"buy_completed_at_ms\":" + (NOW - 40 * DAY) + ",\"sell_completed_at_ms\":" + (NOW - daysAgo * DAY)
			+ ",\"buy_price\":" + buy + ",\"sell_price\":" + sell + ",\"tax\":" + tax + ",\"buy_cost\":" + cost
			+ ",\"profit\":" + profit + "}";
	}
}
