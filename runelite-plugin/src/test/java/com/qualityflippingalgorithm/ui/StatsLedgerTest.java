package com.qualityflippingalgorithm.ui;

import com.qualityflippingalgorithm.api.FlipStats;
import com.google.gson.Gson;
import org.junit.Test;
import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

/**
 * Covers the arithmetic behind the Stats card: which lots a range holds, and
 * what the three figures come to. Deliberately no panel -- StatsLedger is
 * Swing-free so this can stay a plain unit test.
 */
public class StatsLedgerTest
{
	private static final Gson GSON = new Gson();

	private static final long HOUR_MS = 3_600_000L;

	private static StatsLedger ledger(String lotsJson)
	{
		return StatsLedger.of(GSON.fromJson("{\"items\":[{\"lots\":[" + lotsJson + "]}]}", FlipStats.class));
	}

	private static String lot(long sellCompletedAtMs, long profit, long buyCost)
	{
		return "{\"sell_completed_at_ms\":" + sellCompletedAtMs
			+ ",\"profit\":" + profit + ",\"buy_cost\":" + buyCost + "}";
	}

	@Test
	public void emptyLedgerSlicesToNothing()
	{
		StatsView view = StatsLedger.empty().slice(Long.MIN_VALUE);

		assertTrue(view.isEmpty());
		assertEquals(0, view.flips);
		assertEquals(0L, view.profit);
		assertNull(view.roi());
	}

	@Test
	public void aResponseWithNoLotsSlicesToNothing()
	{
		assertTrue(ledger("").slice(Long.MIN_VALUE).isEmpty());
	}

	@Test
	public void sumsProfitFlipsAndCostAcrossItems()
	{
		StatsLedger ledger = StatsLedger.of(GSON.fromJson(
			"{\"items\":[{\"lots\":[" + lot(1000L, 500L, 10_000L) + "]},"
				+ "{\"lots\":[" + lot(2000L, 250L, 5_000L) + "]}]}", FlipStats.class));

		StatsView view = ledger.slice(Long.MIN_VALUE);

		assertEquals(2, view.flips);
		assertEquals(750L, view.profit);
		assertEquals(15_000L, view.buyCost);
		assertEquals(0.05d, view.roi(), 1e-9);
	}

	@Test
	public void lotsWithNoSellCompletionAreDropped()
	{
		StatsLedger ledger = ledger(
			"{\"sell_completed_at_ms\":null,\"profit\":999,\"buy_cost\":999}," + lot(1000L, 500L, 10_000L));

		StatsView view = ledger.slice(Long.MIN_VALUE);

		assertEquals(1, view.flips);
		assertEquals(500L, view.profit);
	}

	@Test
	public void aLotClosingExactlyOnTheBoundaryCounts()
	{
		StatsLedger ledger = ledger(lot(5000L, 100L, 1_000L));

		assertEquals(1, ledger.slice(5000L).flips);
		assertEquals(0, ledger.slice(5001L).flips);
	}

	@Test
	public void aNarrowRangeHoldsOnlyItsOwnLots()
	{
		long now = 100L * HOUR_MS;
		StatsLedger ledger = ledger(
			// Out of order on purpose: the ledger sorts before it sums.
			lot(now - 30L * HOUR_MS, 5_000L, 100_000L) + ","
				+ lot(now - 30_000L, 900L, 20_000L) + ","
				+ lot(now - 6L * HOUR_MS, -300L, 8_000L));

		StatsView lastHour = ledger.slice(StatsWindow.H1.startMs(now, now));
		assertEquals(1, lastHour.flips);
		assertEquals(900L, lastHour.profit);

		StatsView lastDay = ledger.slice(StatsWindow.H24.startMs(now, now));
		assertEquals(2, lastDay.flips);
		assertEquals(600L, lastDay.profit);
		assertEquals(28_000L, lastDay.buyCost);

		StatsView all = ledger.slice(StatsWindow.ALL.startMs(now, now));
		assertEquals(3, all.flips);
		assertEquals(5_600L, all.profit);
	}

	@Test
	public void sessionRangeStartsAtLogin()
	{
		long now = 100L * HOUR_MS;
		long loggedInAt = now - 2L * HOUR_MS;
		StatsLedger ledger = ledger(
			lot(loggedInAt - 60_000L, 7_000L, 70_000L) + "," + lot(loggedInAt + 60_000L, 400L, 4_000L));

		StatsView session = ledger.slice(StatsWindow.SESSION.startMs(now, loggedInAt));

		assertEquals(1, session.flips);
		assertEquals(400L, session.profit);
	}

	@Test
	public void roiIsUnknownRatherThanZeroWhenNothingWasSpent()
	{
		StatsView view = ledger(lot(1000L, 250L, 0L)).slice(Long.MIN_VALUE);

		assertEquals(250L, view.profit);
		assertNull(view.roi());
	}

	@Test
	public void aLosingRangeReportsANegativeProfitAndRoi()
	{
		StatsView view = ledger(lot(1000L, -2_000L, 40_000L)).slice(Long.MIN_VALUE);

		assertEquals(-2_000L, view.profit);
		assertEquals(-0.05d, view.roi(), 1e-9);
	}
}
