package com.qualityflippingalgorithm.highlight;

import static org.junit.Assert.assertEquals;

import com.qualityflippingalgorithm.api.TaxConfigCache;
import com.qualityflippingalgorithm.highlight.GeClientFixture.FakeWidget;
import java.awt.Color;
import net.runelite.client.callback.ClientThread;
import org.junit.Test;

/**
 * A taxable item bought at 300,000,000 gp: 2% tax capped at 5,000,000 gp
 * makes 305,000,000 gp the break-even sale on both GE screens.
 */
public class CappedBreakEvenHighlightTest
{
	private static final int TWISTED_BOW = 20997;
	private static final long COST = 300_000_000L;

	private static final long[] PRICES = {304_999_999L, 305_000_000L, 305_000_001L};
	private static final Color[] EXPECTED = {
		SellOfferHighlighter.HIGHLIGHT_RED, SellOfferHighlighter.HIGHLIGHT_BREAK_EVEN, SellOfferHighlighter.HIGHLIGHT_BLUE,
	};

	@Test
	public void geOverviewShowsLossBreakEvenAndProfitAroundTheCappedPrice()
	{
		for (int i = 0; i < PRICES.length; i++)
		{
			FakeWidget price = new FakeWidget();
			price.text = PRICES[i] + " coins";
			GeClientFixture fixture = new GeClientFixture()
				.widget(465, 0, new FakeWidget())
				.widget(465, 7, new FakeWidget().child(25, price))
				.offers(GeClientFixture.sellOffer(TWISTED_BOW, PRICES[i]));

			new GeOverviewHighlighter(fixture.client, GeClientFixture.lastBuy(TWISTED_BOW, COST), taxConfig())
				.onGameTick(null);

			assertEquals("sale at " + PRICES[i], EXPECTED[i].getRGB(), price.textColor);
		}
	}

	@Test
	public void sellOfferSetupShowsLossBreakEvenAndProfitAroundTheCappedPrice()
	{
		for (int i = 0; i < PRICES.length; i++)
		{
			FakeWidget offerType = new FakeWidget();
			offerType.text = "Sell offer";
			FakeWidget price = new FakeWidget();
			price.text = String.format("%,d coins", PRICES[i]);
			GeClientFixture fixture = new GeClientFixture()
				.widget(465, 26, new FakeWidget().child(20, offerType).child(41, price))
				.varp(1151, TWISTED_BOW);

			new SellOfferHighlighter(fixture.client, new ClientThread(), GeClientFixture.lastBuy(TWISTED_BOW, COST),
				taxConfig(), new OfferWidgetColors())
				.onGameTick(null);

			assertEquals("sale at " + PRICES[i], EXPECTED[i].getRGB(), price.textColor);
		}
	}

	private static TaxConfigCache taxConfig()
	{
		TaxConfigCache cache = new TaxConfigCache();
		cache.set(BreakEvenTest.serverTaxConfig());
		return cache;
	}
}
