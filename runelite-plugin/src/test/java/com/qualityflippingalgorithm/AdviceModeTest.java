package com.qualityflippingalgorithm;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.AdviceMode.Kind;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.google.gson.Gson;
import java.util.List;
import org.junit.Test;

public class AdviceModeTest
{
	private static final List<SellGuidance> GUIDANCE = List.of(new Gson().fromJson(
		"{\"item_id\":555,\"name\":\"Water rune\",\"units\":40,\"active_buy_offers\":1,\"sell\":7}", SellGuidance.class));
	private static final long RESET = 1_787_359_402_000L;

	@Test
	public void buyAdviceTurnsSellOnlyAndRecoversAtTheAnswersRevision()
	{
		AdviceMode buy = AdviceMode.initial();
		assertEquals(Kind.BUY, buy.kind());

		AdviceMode sellOnly = buy.exhausted(3, GUIDANCE, RESET);
		assertEquals(Kind.SELL_ONLY, sellOnly.kind());
		assertEquals(3, sellOnly.since());
		assertEquals(GUIDANCE, sellOnly.guidance());
		assertEquals(Long.valueOf(RESET), sellOnly.resetAtMs());

		AdviceMode restored = sellOnly.restored(5);
		assertEquals(Kind.BUY, restored.kind());
		assertEquals(5, restored.revision());
		assertEquals("Quotes asked while sell-only are not buy plans", 5, restored.since());
		assertTrue(restored.guidance().isEmpty());
		assertNull(restored.resetAtMs());
	}

	@Test
	public void anOlderAnswerCannotChangeTheMode()
	{
		AdviceMode sellOnly = AdviceMode.initial().exhausted(4, GUIDANCE, RESET);

		assertFalse(sellOnly.accepts(3));
		assertSame("an older reply cannot reopen buy advice", sellOnly, sellOnly.restored(3));
		AdviceMode restored = sellOnly.restored(6);
		assertSame("an older reply cannot close it again", restored, restored.exhausted(5, GUIDANCE, RESET));
		assertSame(restored, restored.superseded(6));
		assertTrue(restored.accepts(7));
	}

	@Test
	public void aLaterExhaustedAnswerKeepsTheKindsStart()
	{
		AdviceMode first = AdviceMode.initial().exhausted(2, GUIDANCE, RESET);

		AdviceMode quote = first.exhausted(4, null, null);
		assertEquals(Kind.SELL_ONLY, quote.kind());
		assertEquals(4, quote.revision());
		assertEquals("still the same sell-only stretch", 2, quote.since());
		assertEquals("a Quote keeps the known guidance", GUIDANCE, quote.guidance());
		assertEquals(Long.valueOf(RESET), quote.resetAtMs());

		AdviceMode recommendation = quote.exhausted(6, List.of(), null);
		assertTrue("a Recommendation replaces it", recommendation.guidance().isEmpty());
		assertNull(recommendation.resetAtMs());
		assertEquals(2, recommendation.since());

		AdviceMode buy = AdviceMode.initial().restored(3).restored(5);
		assertEquals(0, buy.since());
	}

	@Test
	public void retiringASaleAlsoRetiresItsScoreWithoutChangingTheOtherPricesOrDeadline()
	{
		AdviceMode initial = AdviceMode.initial().exhausted(2, GUIDANCE, RESET, 1d);
		Gson gson = new Gson();
		PersonalQuote added = gson.fromJson("{\"item_id\":561,\"score_generated_at_ms\":2000000,"
			+ "\"access_decision\":{\"state\":\"free_exhausted\"},\"sell_guidance\":"
			+ "{\"item_id\":561,\"name\":\"Nature rune\",\"units\":40,\"sell\":212}}", PersonalQuote.class);
		AdviceMode both = initial.quoted(3, added);
		assertEquals(Double.valueOf(1d), both.oldestSaleScore());

		PersonalQuote finished = gson.fromJson("{\"item_id\":555,\"sell_guidance\":null,"
			+ "\"access_decision\":{\"state\":\"free_exhausted\"}}", PersonalQuote.class);
		AdviceMode remaining = both.quoted(4, finished);
		assertEquals(List.of(added.sellGuidance()), remaining.guidance());
		assertEquals(Double.valueOf(2_000d), remaining.oldestSaleScore());
		assertEquals(Long.valueOf(RESET), remaining.resetAtMs());
		assertSame("a late Quote cannot retire a current sale", both, both.quoted(2, finished));
	}

	@Test
	public void anOutOfOrderSaleCannotRollBackTheAccessWindow()
	{
		Gson gson = new Gson();
		PersonalQuote water = gson.fromJson("{\"item_id\":555,\"score_generated_at_ms\":1000,"
			+ "\"allowance\":{\"window_end_ms\":1234},\"access_decision\":{\"state\":\"free_exhausted\"},"
			+ "\"sell_guidance\":{\"item_id\":555,\"name\":\"Water rune\",\"units\":250,\"sell\":8}}",
			PersonalQuote.class);
		PersonalQuote nature = gson.fromJson("{\"item_id\":561,\"allowance\":{\"window_end_ms\":9876},"
			+ "\"access_decision\":{\"state\":\"free_exhausted\"}}", PersonalQuote.class);
		AdviceMode current = AdviceMode.initial().exhausted(1, GUIDANCE, RESET).quoted(5, nature).quoted(3, water);
		assertEquals(Long.valueOf(9876L), current.resetAtMs());
		assertEquals(5, current.revision());
		assertSame("a delayed buy response cannot reopen buys", current, current.restored(4));
	}

	@Test
	public void aRecheckAndASaleRemovalCanArriveInEitherOrder()
	{
		PersonalQuote sold = new Gson().fromJson("{\"item_id\":555,\"sell_guidance\":null,"
			+ "\"access_decision\":{\"state\":\"free_exhausted\"}}", PersonalQuote.class);
		AdviceMode sales = AdviceMode.initial().exhausted(1, GUIDANCE, RESET);
		AdviceMode rechecked = sales.exhausted(3, null, RESET + 1);
		AdviceMode settled = rechecked.quoted(2, sold);
		assertTrue("a completed sale is no longer offered", settled.guidance().isEmpty());
		assertEquals("detection remains authoritative", Long.valueOf(RESET + 1), settled.resetAtMs());
		assertTrue("the same result when the price arrives first",
			sales.quoted(2, sold).exhausted(3, null, RESET + 1).guidance().isEmpty());
	}

	@Test
	public void aLateSaleCannotUndoARemovalOrAFullReplacement()
	{
		Gson gson = new Gson();
		PersonalQuote water = gson.fromJson("{\"item_id\":555,\"score_generated_at_ms\":1000,"
			+ "\"access_decision\":{\"state\":\"free_exhausted\"},\"sell_guidance\":"
			+ "{\"item_id\":555,\"name\":\"Water rune\",\"units\":250,\"sell\":8}}", PersonalQuote.class);
		PersonalQuote sold = gson.fromJson("{\"item_id\":555,\"sell_guidance\":null,"
			+ "\"access_decision\":{\"state\":\"free_exhausted\"}}", PersonalQuote.class);
		AdviceMode initial = AdviceMode.initial().exhausted(1, GUIDANCE, RESET);
		AdviceMode removed = initial.quoted(4, sold);
		assertTrue(removed.quoted(3, water).guidance().isEmpty());
		AdviceMode replaced = initial.exhausted(4, List.of(), RESET);
		assertTrue(replaced.quoted(3, water).guidance().isEmpty());
		AdviceMode reopened = initial.restored(3).exhausted(5, null, RESET + 1);
		assertTrue("a Quote issued before the new sell-only period cannot add a sale",
			reopened.quoted(4, water).guidance().isEmpty());
	}

	@Test
	public void inactiveServesNothingUntilASlotReturns()
	{
		AdviceMode inactive = AdviceMode.initial().exhausted(2, GUIDANCE, RESET).superseded(4).deactivated();
		assertEquals(Kind.INACTIVE, inactive.kind());
		assertEquals(4, inactive.since());
		assertTrue(inactive.guidance().isEmpty());

		AdviceMode back = inactive.superseded(6).reactivated();
		assertEquals(Kind.BUY, back.kind());
		assertEquals(6, back.since());
		assertSame(back, back.reactivated());
		assertEquals(Kind.BUY, inactive.newSession().kind());
	}
}
