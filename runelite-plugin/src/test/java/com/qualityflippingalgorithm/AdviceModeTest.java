package com.qualityflippingalgorithm;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.AdviceMode.Kind;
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
