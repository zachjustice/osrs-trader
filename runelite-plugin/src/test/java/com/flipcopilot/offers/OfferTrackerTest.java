package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.highlight.LastBuyPriceCache;
import java.io.IOException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.List;
import java.util.concurrent.Executor;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.client.eventbus.EventBus;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * Verifies OfferTracker's per-slot state machine: uuid assignment, which
 * transitions get persisted, and how posted/completed times are recorded.
 * Constructed with null Client/ItemManager -- neither is touched by
 * handleOfferChange (only adoptActiveOffers touches Client, exercised here
 * via the testable adoptOffers(GrandExchangeOffer[]) seam instead, and
 * loadModel() for register()'s WAL-replay logic), and resolveItemName
 * degrades to "" when itemManager is null.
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
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		// Synchronous by default so assertions can run immediately after a
		// handleOfferChange call without waiting on a real background thread.
		tracker.writeExecutor = Runnable::run;
	}

	private static FakeOffer offer(GrandExchangeOfferState state, int itemId, int price, int qtySold, int qtyTotal)
	{
		return new FakeOffer(state, itemId, price, qtySold, qtyTotal);
	}

	// Builds an offer whose getSpent() diverges from price * qtySold, so a
	// test can prove OfferTracker.persist() reads getSpent() directly
	// rather than deriving it from price and quantity itself.
	private static FakeOffer offerWithSpent(GrandExchangeOfferState state, int itemId, int price, int qtySold, int qtyTotal, int spent)
	{
		return new FakeOffer(state, itemId, price, qtySold, qtyTotal, spent);
	}

	// This test used to assert a non-null tradeStartedAt here, on the
	// assumption that a live GrandExchangeOfferChanged for an untracked slot
	// means "the operator just placed this". That assumption was the bug
	// (OfferTracker class doc, rule 1): login replays the same event for
	// offers that were already on the book, so the tracker was stamping
	// hour-old orders with the login time. The offer is still recorded in
	// full -- only the claim about WHEN it was placed is withdrawn.
	@Test
	public void firstSeenBuyingOffer_onSlotNeverSeenEmpty_recordsUnknownPostedTime()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertTrue(record.uuid != null && !record.uuid.isEmpty());
		assertEquals(true, record.buy);
		assertEquals("BUYING", record.state);
		assertNull(record.completedAtMs);
		assertNull(record.tradeStartedAt);
	}

	// The other half of rule 1: once the tracker has watched a slot go
	// empty, an offer appearing there IS one it saw placed, and the posted
	// time is real. Without this case the fix above would look like "never
	// record a posted time", which would be its own bug.
	@Test
	public void buyingOfferOnSlotSeenEmpty_recordsPostedTime()
	{
		long before = System.currentTimeMillis();
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertTrue(record.tradeStartedAt != null);
		assertTrue(record.tradeStartedAt >= before);
	}

	// A slot reported EMPTY by adoptOffers at login counts as observed too,
	// which is the common real path: the operator logs in with some slots
	// free and places an offer into one of them a minute later.
	@Test
	public void slotSeenEmptyDuringAdoption_laterOfferRecordsPostedTime()
	{
		tracker.adoptOffers(new GrandExchangeOffer[]{offer(GrandExchangeOfferState.EMPTY, 0, 0, 0, 0)});
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		assertTrue(onlyRecord().tradeStartedAt != null);
	}

	// Rule 1 must not fire on a genuinely observed placement that fills
	// inside the same tick. The tracker saw the slot empty, so the posted
	// time is real even though units are already sold -- see the comment in
	// handleOfferChange for why quantity is deliberately not a signal here.
	@Test
	public void offerFilledOnTheTickItAppears_stillRecordsPostedTime()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertTrue(onlyRecord().tradeStartedAt != null);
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
	public void persistedRecord_readsSpentFromOfferNotDerivedFromPriceTimesQty()
	{
		// Regression test for Change 6: the GE can fill a buy below the
		// operator's typed price and refund the difference, so getSpent()
		// (900) can legitimately differ from price * quantitySold (5 * 1000
		// = 5000). persist() must read getSpent() directly rather than
		// deriving it.
		tracker.handleOfferChange(0, offerWithSpent(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000, 900), false);

		OfferHistoryFile.OfferRecord record = onlyRecord();
		assertEquals(5, record.price);
		assertEquals(900, record.spent);
	}

	@Test
	public void terminalBuy_updatesLastBuyPriceCacheImmediately()
	{
		// Regression test: SellOfferHighlighter's break-even coloring reads
		// LastBuyPriceCache, which never re-fetches an item once it's been
		// looked up once. Without OfferTracker pushing the fresh price the
		// moment a buy completes, the highlight would keep using whatever
		// price (or lack of one) happened to be cached before this trade,
		// for the rest of the session.
		LastBuyPriceCache cache = new LastBuyPriceCache(null, null);
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, cache);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		// A posted (not yet filled) offer must not touch the cache -- only
		// checked implicitly, since a premature get(554) here would trigger
		// a real fetch attempt against the null FlipApiClient above.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 2074162, 0, 1000), false);

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 2074162, 1000, 1000), false);
		assertEquals(Integer.valueOf(2074162), cache.get(554));
	}

	@Test
	public void partiallyFilledBuy_updatesLastBuyPriceCacheBeforeTheOfferCompletes()
	{
		// Regression test: an operator can sell units bought by an offer
		// that has not yet fully filled (e.g. bought 2 of a 5-item buy
		// order). Before this fix, LastBuyPriceCache was only pushed to on
		// the terminal BOUGHT/CANCELLED_BUY event, so the break-even
		// highlight kept coloring against whatever price was cached from an
		// earlier, unrelated completed flip until this offer finished too.
		LastBuyPriceCache cache = new LastBuyPriceCache(null, null);
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, null, cache);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		// An earlier, already-completed flip for the same item at a
		// different price -- must not linger once the new buy starts filling.
		cache.set(554, 200);

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 100, 0, 5), false);
		assertEquals(Integer.valueOf(200), cache.get(554));

		// Still BUYING (not terminal), but 2 of 5 have filled.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 100, 2, 5), false);
		assertEquals(Integer.valueOf(100), cache.get(554));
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
		// Below COMPACT_EVERY_N_EVENTS, every persist() call appends to the
		// WAL (never a full trades.json rewrite) -- count WAL appends as the
		// proxy for "was persist() called".
		CountingWal counting = new CountingWal();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), counting, null, null, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);
		assertEquals(2, counting.appendCount);
		OfferHistoryFile.OfferRecord firstCompletion = onlyRecord();

		// Same terminal state, same slot, offer not yet cleared to EMPTY.
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BOUGHT, 554, 5, 1000, 1000), false);

		assertEquals(2, counting.appendCount);
		assertEquals(1, tracker.model.trades.get(0).h.offers.size());
		assertEquals(firstCompletion.completedAtMs, onlyRecord().completedAtMs);
	}

	@Test
	public void eventsBelowThreshold_onlyAppendToWal_snapshotUntouched() throws IOException
	{
		for (int i = 0; i < 19; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}
		// 19 posts persisted (the paired EMPTY events aren't persisted
		// events at all), well under COMPACT_EVERY_N_EVENTS (20).

		assertFalse("trades.json must not be written until the compaction threshold",
			Files.exists(tracker.livePath));
		assertTrue("the WAL is where events land below the threshold",
			Files.exists(tracker.walPath));
	}

	@Test
	public void reachingThreshold_writesFullSnapshotAndClearsWal() throws IOException
	{
		for (int i = 0; i < 20; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}

		assertTrue("the 20th persisted event compacts into a full snapshot",
			Files.exists(tracker.livePath));
		assertFalse("compaction clears the WAL it just folded in",
			Files.exists(tracker.walPath));
	}

	@Test
	public void everyAppend_enqueuesTheEntryAndTriggersADrainAttempt()
	{
		StubPusher pusher = new StubPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		assertEquals(1, pusher.enqueued.size());
		assertEquals(1, pusher.drainCount);
	}

	@Test
	public void reachingThreshold_enqueuesTheTriggeringEventEvenThoughCompactionClearsTheWal() throws IOException
	{
		// Regression test: previously the compaction-triggering (20th)
		// event only reached the WAL (and, by extension, the pusher) if the
		// snapshot write itself failed -- on a successful write it landed
		// in trades.json but was never handed to the pusher, so it would
		// silently never be pushed. The pusher's queue is fed directly (not
		// by re-reading the WAL), so it must still see all 20 events even
		// though compaction clears the WAL file in the very same step.
		StubPusher pusher = new StubPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		for (int i = 0; i < 20; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}

		assertEquals("all 20 events, including the triggering one, must reach the pusher",
			20, pusher.enqueued.size());
		assertTrue("trades.json is rewritten on compaction as before",
			Files.exists(tracker.livePath));
		assertFalse("the WAL is still cleared on compaction, independent of push status",
			Files.exists(tracker.walPath));
	}

	@Test
	public void loadModel_enqueuesReplayedPendingWalEntries() throws IOException
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = "recovered-uuid";
		record.id = 554;
		record.buy = true;
		record.price = 5;
		record.state = "BOUGHT";
		record.completedAtMs = 1000L;

		StubPusher pusher = new StubPusher();
		tracker = new OfferTracker(null, null, new OfferHistoryFile(), new OfferHistoryWal(), null, pusher, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;
		new OfferHistoryWal().append(tracker.walPath, new OfferHistoryWal.Entry(554, "Fire rune", record));

		tracker.loadModel();

		assertEquals(1, pusher.enqueued.size());
		assertEquals("recovered-uuid", pusher.enqueued.get(0).offer.uuid);
		assertTrue("a pending WAL replay should also trigger a push attempt", pusher.drainCount > 0);
	}

	@Test
	public void compactionWriteFailure_fallsBackToAppendingTheTriggeringEventToWal() throws IOException
	{
		// Regression test for buildCompactionTask's onWriteFailure callback:
		// if the threshold-triggered trades.json rewrite itself fails (disk
		// full, permission error, ...), the event that triggered it must not
		// be silently dropped -- it has to land in the WAL instead, same as
		// every event below the threshold. Nothing else in this test file
		// exercises that fallback.
		OfferHistoryFile failingHistoryFile = new OfferHistoryFile()
		{
			@Override
			public void writeJson(Path path, String json) throws IOException
			{
				throw new IOException("simulated disk failure");
			}
		};
		tracker = new OfferTracker(null, null, failingHistoryFile, new OfferHistoryWal(), null, null, null);
		tracker.livePath = tmp.getRoot().toPath().resolve("trades.json");
		tracker.walPath = tmp.getRoot().toPath().resolve("trades.wal.jsonl");
		tracker.writeExecutor = Runnable::run;

		for (int i = 0; i < 20; i++)
		{
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.EMPTY, 554, 0, 0, 0), false);
		}

		assertFalse("a failed snapshot write must not leave a partial/corrupt trades.json",
			Files.exists(tracker.livePath));
		assertTrue("the 20th event must survive in the WAL when the compaction that would"
			+ " have folded it in fails", Files.exists(tracker.walPath));
		assertEquals("all 20 persisted events (19 pre-threshold appends plus the 20th"
			+ " triggering event) must be recoverable from the WAL after a failed compaction",
			20, new OfferHistoryWal().readAll(tracker.walPath).size());
	}

	@Test
	public void unregister_forcesCompactionBelowThreshold()
	{
		tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);

		tracker.unregister(new EventBus());

		assertTrue("unregister() must flush a fresh snapshot even below the threshold",
			Files.exists(tracker.livePath));
		assertFalse(Files.exists(tracker.walPath));
	}

	@Test
	public void unregister_blocksUntilTheSnapshotActuallyReachesDiskOnARealExecutor() throws Exception
	{
		// Regression test: unregister()'s compaction used to be pure
		// fire-and-forget (writeExecutor.execute(...) without waiting), so a
		// client process exiting right after unregister() returned could
		// beat the background write to disk -- defeating the "guaranteed
		// checkpoint" the WAL crash-recovery design relies on. A synchronous
		// stand-in executor (Runnable::run, used by every other test in this
		// file) can't catch that race since it always finishes "in time" by
		// construction, so this test uses a real background thread with an
		// artificial delay instead.
		java.util.concurrent.ExecutorService realExecutor = java.util.concurrent.Executors.newSingleThreadExecutor();
		try
		{
			tracker.writeExecutor = command -> realExecutor.execute(() -> {
				try
				{
					Thread.sleep(50);
				}
				catch (InterruptedException e)
				{
					Thread.currentThread().interrupt();
				}
				command.run();
			});

			tracker.handleOfferChange(0, offer(GrandExchangeOfferState.BUYING, 554, 5, 0, 1000), false);
			tracker.unregister(new EventBus());

			assertTrue("unregister() must not return before the snapshot write it triggered lands on disk",
				Files.exists(tracker.livePath));
		}
		finally
		{
			realExecutor.shutdownNow();
		}
	}

	@Test
	public void register_replaysPendingWalEntriesFromPriorCrash() throws IOException
	{
		// Simulate a crash: an event was appended to the WAL but the
		// tracker never reached the compaction threshold or a clean
		// unregister(), so trades.json (missing here) predates it.
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = "recovered-uuid";
		record.id = 554;
		record.buy = true;
		record.price = 5;
		record.state = "BOUGHT";
		record.completedAtMs = 1000L;
		new OfferHistoryWal().append(tracker.walPath, new OfferHistoryWal.Entry(554, "Fire rune", record));

		tracker.loadModel();

		assertEquals(1, tracker.model.trades.size());
		assertEquals("recovered-uuid", onlyRecord().uuid);
		// Recovery folds the replayed entry into a fresh snapshot immediately.
		assertTrue(Files.exists(tracker.livePath));
		assertFalse(Files.exists(tracker.walPath));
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

	// Builds the history a previous session left behind for an offer still
	// on the book: one non-terminal record in the given slot.
	private void seedOpenRecord(String uuid, int slot, int itemId, boolean buy, int price, int qtyFilled, int qtyTotal, Long postedAtMs, String state)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = uuid;
		record.id = itemId;
		record.buy = buy;
		record.price = price;
		record.qtyFilled = qtyFilled;
		record.qtyTotal = qtyTotal;
		record.slot = slot;
		record.state = state;
		record.tradeStartedAt = postedAtMs;
		tracker.model.upsert(itemId, "Seeded", record);
	}

	private List<OfferHistoryFile.OfferRecord> recordsFor(int itemId)
	{
		for (OfferHistoryFile.TradeEntry entry : tracker.model.trades)
		{
			if (entry.id == itemId)
			{
				return entry.h.offers;
			}
		}
		return java.util.Collections.emptyList();
	}

	// The ghost-row case, end to end (OfferTracker class doc, rule 2). A
	// previous session recorded a buy at 16:55 and then the client
	// restarted mid-fill. The offer coming back must reuse that row, not
	// start a second one -- otherwise the first row is orphaned in a
	// non-terminal state forever, and every consumer reading "open offers"
	// sees a phantom order stuck at its pre-restart fill count.
	@Test
	public void offerStillOnTheBookAfterRestart_reusesItsPreviousRowAndPostedTime()
	{
		seedOpenRecord("ghost-uuid", 3, 565, true, 335, 0, 22544, 1000L, "BUYING");

		// Same offer, seen fresh (no tracked state), now 18,117 filled.
		tracker.adoptOffers(new GrandExchangeOffer[]{null, null, null,
			offer(GrandExchangeOfferState.BUYING, 565, 335, 18117, 22544)});
		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.CANCELLED_BUY, 565, 335, 18117, 22544), false);

		List<OfferHistoryFile.OfferRecord> records = recordsFor(565);
		assertEquals("one real order must stay one row", 1, records.size());
		OfferHistoryFile.OfferRecord record = records.get(0);
		assertEquals("ghost-uuid", record.uuid);
		assertEquals(Long.valueOf(1000L), record.tradeStartedAt);
		assertEquals("CANCELLED_BUY", record.state);
		assertEquals(18117, record.qtyFilled);
	}

	// A FINISHED offer must never lend its uuid to a later one that happens
	// to match on item, price and quantity -- re-attaching there would
	// overwrite a real historical row via PluginJson.upsert. A duplicate row
	// costs an analysis a ghost; an overwrite costs the operator a record
	// they cannot rebuild.
	@Test
	public void completedOfferDoesNotLendItsUuidToAnIdenticalLaterOffer()
	{
		seedOpenRecord("finished-uuid", 3, 565, true, 335, 22544, 22544, 1000L, "BOUGHT");

		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.BUYING, 565, 335, 0, 22544), false);

		List<OfferHistoryFile.OfferRecord> records = recordsFor(565);
		assertEquals(2, records.size());
		assertFalse("finished-uuid".equals(records.get(1).uuid));
	}

	// Re-attach is keyed on the offer's identity, not on how far it has
	// filled -- the fill count is exactly what moved while nobody watched.
	// But a DIFFERENT offer in the same slot (here, a different price) must
	// not match.
	@Test
	public void offerWithADifferentPriceDoesNotReuseTheOpenRow()
	{
		seedOpenRecord("ghost-uuid", 3, 565, true, 335, 0, 22544, 1000L, "BUYING");

		tracker.handleOfferChange(3, offer(GrandExchangeOfferState.BUYING, 565, 340, 0, 22544), false);

		assertEquals(2, recordsFor(565).size());
	}

	private OfferHistoryFile.OfferRecord onlyRecord()
	{
		return tracker.model.trades.get(tracker.model.trades.size() - 1).h.offers.get(0);
	}

	private static class CountingWal extends OfferHistoryWal
	{
		int appendCount;

		@Override
		public void append(Path path, Entry entry) throws IOException
		{
			appendCount++;
			super.append(path, entry);
		}
	}

	/** A pusher stub with no real FlipApiClient -- drainPending is overridden
	 * so it never touches it, only records that it was called. */
	/** A pusher stub with no real FlipApiClient -- enqueue/drainPending are
	 * overridden so it never touches it, only records what it was given. */
	private static class StubPusher extends OfferPusher
	{
		List<OfferHistoryWal.Entry> enqueued = new java.util.ArrayList<>();
		int drainCount;

		StubPusher()
		{
			super(null);
		}

		@Override
		void enqueue(OfferHistoryWal.Entry entry)
		{
			enqueued.add(entry);
		}

		@Override
		void enqueueAll(List<OfferHistoryWal.Entry> entries)
		{
			enqueued.addAll(entries);
		}

		@Override
		void drainPending(Executor callbackExecutor)
		{
			drainCount++;
		}
	}

	private static class FakeOffer implements GrandExchangeOffer
	{
		private final GrandExchangeOfferState state;
		private final int itemId;
		private final int price;
		private final int qtySold;
		private final int qtyTotal;
		private final int spent;

		FakeOffer(GrandExchangeOfferState state, int itemId, int price, int qtySold, int qtyTotal)
		{
			this(state, itemId, price, qtySold, qtyTotal, price * qtySold);
		}

		FakeOffer(GrandExchangeOfferState state, int itemId, int price, int qtySold, int qtyTotal, int spent)
		{
			this.state = state;
			this.itemId = itemId;
			this.price = price;
			this.qtySold = qtySold;
			this.qtyTotal = qtyTotal;
			this.spent = spent;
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
			return spent;
		}

		@Override
		public GrandExchangeOfferState getState()
		{
			return state;
		}
	}
}
