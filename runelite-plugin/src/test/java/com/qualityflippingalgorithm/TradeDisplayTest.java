package com.qualityflippingalgorithm;

import com.google.gson.Gson;
import com.qualityflippingalgorithm.TradeDisplay.Card;
import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.SellGuidance;
import com.qualityflippingalgorithm.api.ShortlistItem;
import java.util.List;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;

public class TradeDisplayTest
{
	private final Gson gson = new Gson();
	private final ShortlistItem water = gson.fromJson("{\"item_id\":555}", ShortlistItem.class);
	private final ShortlistItem fire = gson.fromJson("{\"item_id\":554}", ShortlistItem.class);
	private final RecommendationSession session = new RecommendationSession();
	private final ShortlistDisplay list;

	public TradeDisplayTest()
	{
		session.applyResponse(List.of(water, fire), 42L);
		list = ShortlistDisplay.PENDING.answered(session.pin(), 2, 120.0);
	}

	private TradeDisplay show(Card blocked, AdviceMode mode, GeContext screen, ShortlistDisplay display)
	{
		return TradeDisplay.choose(blocked, mode, screen, display, session.pin(), true,
			List.of(water, fire), 120.0, null, null, quote -> false, 121000);
	}

	@Test
	public void offerOwnsTheLinkAndScoreWhileTheDecisionStaysPinned()
	{
		TradeDisplay viewing = show(null, AdviceMode.initial(), GeContext.status(554), list);
		assertEquals(Card.VIEW_ITEM, viewing.card);
		assertEquals(554, viewing.wikiItem);
		assertSame(water, viewing.skip);
		assertEquals(120.0, viewing.scoredAt, 0);
		TradeDisplay missing = show(null, AdviceMode.initial(), GeContext.status(561), list);
		assertEquals(Card.LOADING, missing.card);
		assertNull(missing.scoredAt);
		session.clearPin();
		TradeDisplay retained = show(null, AdviceMode.initial(), GeContext.OVERVIEW, list);
		assertEquals(Card.PREVIOUS, retained.card);
		assertNull(retained.skip);
	}

	@Test
	public void aReleasedBuyStaysForReferenceWhenTheLastSlotFills()
	{
		session.clearPin();
		ShortlistDisplay refreshed = list.releaseAllocations().releaseAllocations();
		ShortlistDisplay full = refreshed.retireBuy().withCapacity(0);
		GeContext setup = GeContext.setup(554, false, GeContext.Prompt.PRICE);
		assertEquals(Card.VIEW_PREVIOUS_ITEM, show(null, AdviceMode.initial(), setup, full).card);
		GeContext sale = GeContext.setup(554, true, GeContext.Prompt.PRICE);
		assertEquals(Card.SALE, show(null, AdviceMode.initial(), sale, full).card);
	}

	@Test
	public void capacityAndEmptyAnswersHaveDifferentCards()
	{
		TradeDisplay full = show(null, AdviceMode.initial(), GeContext.OVERVIEW, list.withCapacity(0));
		assertEquals(Card.FULL, full.card);
		assertNull(full.skip);
		assertEquals(Card.EMPTY, show(null, AdviceMode.initial(), GeContext.OVERVIEW,
			list.answered(null, 1, 126.0)).card);
	}

	@Test
	public void connectionAndAccessHideEvenAnOpenOffer()
	{
		CharacterDetection inactive = gson.fromJson("{\"outcome\":\"inactive\"}", CharacterDetection.class);
		assertEquals(Card.DISCONNECTED, TradeDisplay.blocked(true, false, inactive, null, true));
		assertEquals(Card.INACTIVE, TradeDisplay.blocked(false, false, inactive, null, true));
		TradeDisplay changing = show(TradeDisplay.blocked(false, false, null, null, true),
			AdviceMode.initial(), GeContext.status(554), list);
		assertEquals(Card.IDENTIFYING, changing.card);
		assertNull(changing.skip);
		assertEquals(QfaPlugin.NO_ITEM, changing.wikiItem);
	}

	@Test
	public void onlySalesSurviveExhaustion()
	{
		SellGuidance sale = gson.fromJson("{\"item_id\":555,\"units\":50}", SellGuidance.class);
		AdviceMode exhausted = AdviceMode.initial().exhausted(1, List.of(sale), null, 105.0);
		TradeDisplay guidance = show(null, exhausted, GeContext.status(554), list);
		assertEquals(Card.GUIDANCE, guidance.card);
		assertNull(guidance.skip);
		assertEquals(105.0, guidance.scoredAt, 0);
		assertSame(sale, show(null, exhausted, GeContext.setup(555, true, GeContext.Prompt.NONE), list).sale);
		assertEquals(Card.EXHAUSTED, show(null, exhausted, GeContext.setup(554, true, GeContext.Prompt.NONE), list).card);
	}
}
