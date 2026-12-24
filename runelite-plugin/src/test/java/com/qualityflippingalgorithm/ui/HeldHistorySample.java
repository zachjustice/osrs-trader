package com.qualityflippingalgorithm.ui;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.api.FlipStats;

import static com.qualityflippingalgorithm.ui.HistorySample.DAY;
import static com.qualityflippingalgorithm.ui.HistorySample.NOW;

/** One purchase, a partial sale at a loss and a profitable final sale. */
public final class HeldHistorySample
{
	private static final String ITEM = "{\"item_id\":385,\"item_name\":\"Shark\",";
	private static final long BUY = NOW - 7 * DAY;
	private static final String PURCHASE = ITEM + "\"bought\":600,\"bought_at_ms\":" + BUY;
	private static final String FIRST = ITEM + "\"qty\":200,\"buy_price\":940,\"sell_price\":927,"
		+ "\"tax\":3600,\"buy_cost\":188000,\"profit\":-6200,\"buy_completed_at_ms\":" + BUY
		+ ",\"sell_completed_at_ms\":" + (NOW - DAY) + "}";
	private static final String LAST = ITEM + "\"qty\":400,\"buy_price\":940,\"sell_price\":1000,"
		+ "\"tax\":8000,\"buy_cost\":376000,\"profit\":16000,\"buy_completed_at_ms\":" + BUY
		+ ",\"sell_completed_at_ms\":" + NOW + "}";

	public static final String OPEN = "{\"items\":[],\"held_buys\":[" + PURCHASE + ",\"remaining\":600,\"cost\":564000}]}";
	public static final String PARTIAL = "{\"items\":[{\"lots\":[" + FIRST + "]}],\"held_buys\":["
		+ PURCHASE + ",\"remaining\":400,\"cost\":376000}]}";
	public static final String SOLD = "{\"items\":[{\"lots\":[" + FIRST + "," + LAST + "]}],\"held_buys\":[]}";

	static StatsLedger ledger(String response)
	{
		return StatsLedger.of(new Gson().fromJson(response, FlipStats.class));
	}
}
