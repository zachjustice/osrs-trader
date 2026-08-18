package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Verifies OfferTracker's per-slot state machine: uuid assignment, which
 * transitions get persisted, and how posted/completed times are recorded.
 * Constructed with null Client/ItemManager -- neither is touched by
 * handleOfferChange (only adoptActiveOffers touches Client, exercised here
 * via the testable adoptOffers(GrandExchangeOffer[]) seam instead), and
 * resolveItemName degrades to "" when itemManager is null.
 *
 * livePath is always redirected into a JUnit TemporaryFolder -- the field
 * defaults to the real ~/.runelite/flipcopilot/trades.json, and leaving that
 * default in place here would make every test run write a fake trade record
 * into the same file the production plugin and `flip web` treat as real
 * account history.
 */
public class OfferTrackerTest
{
	@Rule
	public TemporaryFolder tmp = new TemporaryFolder();

	private OfferTracker tracker;

	@Before
	public void setUp()
	{
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		// Synchronous by default so assertions can run immediately after a
		// handleOfferChange call without waiting on a real background thread.
		tracker.writeExecutor = Runnable::run;
	}

	private static FakeOffer offer(GrandExchangeOfferState state, int itemId, int price, int qtySold, int qtyTotal)
	{
		return new FakeOffer(state, itemId, price, qtySold, qtyTotal);
	}

	@Test
	public void firstSeenBuyingOffer_getsAssignedUuidAndPersistedAsPosted()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertTrue(record.uuid != null && !record.uuid.isEmpty());
		assertEquals(true, record.buy);
		assertEquals("BUYING", record.state);
		assertNull(record.completedAtMs);
		assertTrue(record.tradeStartedAt != null);
	}

	@Test
	public void intermediatePartialFillTick_isNotPersistedAsANewRecord()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		String uuidAfterFirst = onlyRecord().uuid;

		// Same slot, still BUYING, quantity progressed -- an intermediate
		// tick, not a new post or a terminal state.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 400, 1000), false);

		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		assertEquals(uuidAfterFirst, onlyRecord().uuid);
		// Confirms the intermediate tick's quantity was NOT written --
		// only post and terminal events persist.
		assertEquals(0, onlyRecord().qtyFilled);
	}

	@Test
	public void terminalStateReusesSameUuidAndRecordsCompletion()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		String postedUuid = onlyRecord().uuid;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals(postedUuid, record.uuid);
		assertEquals("BOUGHT", record.state);
		assertEquals(1000, record.qtyFilled);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void repeatedTerminalEvent_isNotPersistedASecondTime()
	{
		// Regression test: a slot can, in principle, report the same
		// terminal state more than once before it next reports EMPTY (e.g.
		// RuneLite refiring while a filled offer sits uncollected). The
		// second such event must be dropped -- otherwise completedAtMs
		// would be overwritten with a later, wrong timestamp on every
		// refire.
		CountingHistoryFile counting = new CountingHistoryFile();
		tracker = new OfferTracker(null, null, counting, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);
		assertEquals(2, counting.serializeCount);
		OfferHistoryFile.OfferRecord firstCompletion = onlyRecord();

		// Same terminal state, same slot, offer not yet cleared to EMPTY.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertEquals(2, counting.serializeCount);
		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		assertEquals(firstCompletion.completedAtMs, onlyRecord().completedAtMs);
	}

	@Test
	public void slotReturningToEmptyThenReused_getsANewUuid()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);
		String firstUuid = onlyRecord().uuid;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 555, 10, 0, 500), false);

		assertEquals(2, tracker.model.trades.size());
		String secondUuid = tracker.model.trades.get(1).h.offers.get(0).uuid;
		assertTrue(!firstUuid.equals(secondUuid));
	}

	@Test
	public void adoptedOffer_hasNullPostedTime()
	{
		// adopted=true simulates a slot already active before the tracker
		// started watching it (plugin startup / login snapshot).
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 1000), true);

		assertNull(onlyRecord().tradeStartedAt);
	}

	@Test
	public void cancelledBuyIsTerminalAndClassifiedAsBuy()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_BUY, 554, 5, 300, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals("CANCELLED_BUY", record.state);
		assertEquals(true, record.buy);
		assertEquals(300, record.qtyFilled);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void cancelledSellIsTerminalAndClassifiedAsSell()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.SELLING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.CANCELLED_SELL, 554, 5, 700, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals("CANCELLED_SELL", record.state);
		assertEquals(false, record.buy);
		assertEquals(700, record.qtyFilled);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void itemNameResolution_degradesToEmptyStringWithoutItemManager()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		assertEquals("", tracker.model.trades.get(0).name);
	}

	@Test
	public void adoptOffers_nullArray_doesNothing()
	{
		tracker.adoptOffers(null);

		assertTrue(tracker.model.trades.isEmpty());
	}

	@Test
	public void adoptOffers_slotAlreadyTerminalAtStartup_isRecordedOnceWithUnknownPostedTime()
	{
		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		offers[3] = offer(GrandExchangeOfferState.SOLD, 555, 20, 500, 500);

		tracker.adoptOffers(offers);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals("SOLD", record.state);
		assertEquals(3, record.slot);
		assertNull(record.tradeStartedAt);
		assertTrue(record.completedAtMs != null);
	}

	@Test
	public void adoptOffers_skipsSlotsAlreadyTracked()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		String uuidBeforeAdopt = onlyRecord().uuid;

		GrandExchangeOffer[] offers = new GrandExchangeOffer[8];
		offers[0] = offer(GrandExchangeOfferState.BUYING, 999, 1, 0, 1);
		tracker.adoptOffers(offers);

		// Slot 0 is already tracked -- adoptOffers must not touch it.
		assertEquals(1, tracker.model.trades.size());
		assertEquals(uuidBeforeAdopt, onlyRecord().uuid);
	}

	private OfferHistoryFile.OfferRecord onlyRecord()
	{
		return tracker.model.trades.get(tracker.model.trades.size() - 1).h.offers.get(0);
	}

	private static class CountingHistoryFile extends OfferHistoryFile
	{
		int serializeCount;

		@Override
		public String toJson(PluginJson model)
		{
			serializeCount++;
			return super.toJson(model);
		}
	}

	private static class FakeOffer implements GrandExchangeOffer
	{
		private final GrandExchangeOfferState state;
		private final int itemId;
		private final int price;
		private final int qtySold;
		private final int qtyTotal;

		FakeOffer(GrandExchangeOfferState state, int itemId, int price, int qtySold, int qtyTotal)
		{
			this.state = state;
			this.itemId = itemId;
			this.price = price;
			this.qtySold = qtySold;
			this.qtyTotal = qtyTotal;
		}

		@Override
		public int getQuantitySold()
		{
			return qtySold;
		}

		@Override
		public int getItemId()
		{
			return itemId;
		}

		@Override
		public int getTotalQuantity()
		{
			return qtyTotal;
		}

		@Override
		public int getPrice()
		{
			return price;
		}

		@Override
		public int getSpent()
		{
			return price * qtySold;
		}

		@Override
		public GrandExchangeOfferState getState()
		{
			return state;
		}
	}
}
