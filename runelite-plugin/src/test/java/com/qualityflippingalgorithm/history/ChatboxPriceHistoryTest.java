package com.qualityflippingalgorithm.history;

import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.Arrays;
import java.util.Deque;
import java.util.List;
import java.util.function.Consumer;
import net.runelite.api.GrandExchangeOfferState;
import org.junit.Test;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;

public class ChatboxPriceHistoryTest
{
	private static final long NOW = 1_700_006_400L;

	private final OfferScreenFixture screen = new OfferScreenFixture();
	private final List<Request> requests = new ArrayList<>();
	private final Deque<Runnable> clientThread = new ArrayDeque<>();
	private PriceHistoryMode mode = PriceHistoryMode.AUTO;
	private OtherPriceGraphs.Conflict conflict = OtherPriceGraphs.Conflict.NONE;
	private PriceHistoryRange savedRange = PriceHistoryRange.DAY;
	private long now = NOW;
	private final ChatboxPriceHistory history = new ChatboxPriceHistory(screen.client, () -> mode, () -> conflict,
		(itemId, range, start, end, done) -> requests.add(new Request(itemId, start, end, done)), clientThread::add, () -> now,
		() -> savedRange, range -> savedRange = range);

	private static final class Request
	{
		final int itemId;
		final long start;
		final long end;
		final Consumer<PriceSnapshot> done;

		Request(int itemId, long start, long end, Consumer<PriceSnapshot> done)
		{
			this.itemId = itemId;
			this.start = start;
			this.end = end;
			this.done = done;
		}

		/** Replies off-thread; it applies once the client thread runs it. */
		PriceSnapshot reply(int high, int low)
		{
			PriceSnapshot snapshot = PriceSnapshot.of(start, end, 300, Arrays.asList(new PricePoint(end - 300, high, low)));
			done.accept(snapshot);
			return snapshot;
		}
	}

	private void runClientThread()
	{
		while (!clientThread.isEmpty())
		{
			clientThread.poll().run();
		}
	}

	private PriceSnapshot shown()
	{
		ChatboxPriceHistory.Frame frame = history.frame();
		return frame != null ? frame.snapshot : null;
	}

	@Test
	public void rangeSelectionSurvivesNewControllerAndAllWindowsUseTrailingTime()
	{
		history.update();
		history.selectRange(history.frame(), PriceHistoryRange.MONTH);
		runClientThread();
		assertEquals(NOW - 2592000, requests.get(1).start);
		history.selectRange(history.frame(), PriceHistoryRange.YEAR);
		runClientThread();
		assertEquals(NOW - 31536000, requests.get(2).start);

		ChatboxPriceHistory restarted = new ChatboxPriceHistory(screen.client, () -> mode, () -> conflict,
			(itemId, range, start, end, done) -> requests.add(new Request(itemId, start, end, done)),
			clientThread::add, () -> now, () -> savedRange, range -> savedRange = range);
		restarted.update();
		assertEquals(PriceHistoryRange.YEAR, restarted.frame().range);
		assertEquals(NOW - 31536000, requests.get(3).start);
	}

	@Test
	public void emptyAndFailedRangesAreCachedUntilTheOfferIsReopened()
	{
		history.update();
		Request day = requests.get(0);
		day.done.accept(PriceSnapshot.of(day.start, day.end, 300, java.util.Collections.emptyList()));
		runClientThread();
		assertEquals(PriceSnapshot.Outcome.NO_TRADES, shown().outcome);
		history.selectRange(history.frame(), PriceHistoryRange.WEEK);
		runClientThread();
		Request week = requests.get(1);
		week.done.accept(PriceSnapshot.unavailable(week.start, week.end, 3600));
		runClientThread();
		assertEquals(PriceSnapshot.Outcome.UNAVAILABLE, shown().outcome);
		history.selectRange(history.frame(), PriceHistoryRange.DAY);
		runClientThread();
		assertEquals(PriceSnapshot.Outcome.NO_TRADES, shown().outcome);
		history.selectRange(history.frame(), PriceHistoryRange.WEEK);
		runClientThread();
		assertEquals(PriceSnapshot.Outcome.UNAVAILABLE, shown().outcome);
		assertEquals(2, requests.size());

		screen.showOverview();
		history.update();
		screen.showSetup(4151);
		history.update();
		assertEquals(3, requests.size());
		assertNull(shown());
	}

	@Test
	public void switchingRangesKeepsPendingAndCompletedSnapshotsForTheOffer()
	{
		history.update();
		history.selectRange(history.frame(), PriceHistoryRange.WEEK);
		runClientThread();
		assertEquals(NOW - 604800, requests.get(1).start);
		history.selectRange(history.frame(), PriceHistoryRange.DAY);
		runClientThread();
		assertEquals(2, requests.size());

		PriceSnapshot week = requests.get(1).reply(500, 490);
		runClientThread();
		assertNull("a reply for an unselected range never replaces a pending selection", shown());
		PriceSnapshot day = requests.get(0).reply(110, 100);
		runClientThread();
		assertSame(day, shown());

		now += 3600;
		screen.openPricePrompt();
		history.update();
		assertNull(history.frame());
		screen.closePrompt();
		history.update();
		assertSame(day, shown());
		history.selectRange(history.frame(), PriceHistoryRange.WEEK);
		runClientThread();
		assertSame(week, shown());
		assertEquals(2, requests.size());
		assertEquals(PriceHistoryRange.WEEK, savedRange);

		screen.showSetup(11802);
		history.update();
		assertEquals(3, requests.size());
		assertEquals(now - 604800, requests.get(2).start);
		assertNull(shown());
	}

	@Test
	public void eligibleSetupRequestsTheTrailingDayOnceAndDrawsTheReplyInTheChatArea()
	{
		history.update();
		history.update();

		assertEquals("one request per offer view, not per tick", 1, requests.size());
		Request request = requests.get(0);
		assertEquals(4151, request.itemId);
		assertEquals(NOW, request.end);
		assertEquals(NOW - 24 * 60 * 60, request.start);

		ChatboxPriceHistory.Frame loading = history.frame();
		assertNotNull("the area is claimed while loading", loading);
		assertNull(loading.snapshot);

		PriceSnapshot snapshot = request.reply(110, 100);
		assertNull("a reply applies on the client thread only", shown());
		runClientThread();
		ChatboxPriceHistory.Frame frame = history.frame();
		assertSame(snapshot, frame.snapshot);
		assertEquals("chat tab buttons stay uncovered", OfferScreenFixture.CHATBOX.height - OfferScreen.CHAT_BUTTONS_HEIGHT,
			frame.area.height);
		assertEquals(OfferScreenFixture.CHATBOX.y, frame.area.y);
	}

	@Test
	public void inspectingBuyAndSellOffersUsesTheSelectedSlotEvenWithAStaleSetupItem()
	{
		screen.inspect(1, GrandExchangeOfferState.BUYING, 1603);
		history.update();
		assertEquals(1, requests.size());
		assertEquals(1603, requests.get(0).itemId);
		PriceSnapshot buy = requests.get(0).reply(110, 100);
		runClientThread();
		assertSame(buy, shown());

		screen.inspect(8, GrandExchangeOfferState.SELLING, 11802);
		assertNull(history.frame());
		history.update();
		assertEquals(11802, requests.get(1).itemId);
		PriceSnapshot sell = requests.get(1).reply(500, 490);
		runClientThread();
		assertSame(sell, shown());
	}

	@Test
	public void switchingSlotsForTheSameItemDiscardsEvenAnInFlightReply()
	{
		screen.inspect(1, GrandExchangeOfferState.BUYING, 4151);
		history.update();
		screen.inspect(2, GrandExchangeOfferState.BUYING, 4151);
		assertNull(history.frame());
		history.update();
		assertEquals(2, requests.size());

		requests.get(0).reply(110, 100);
		runClientThread();
		assertNull(shown());
		PriceSnapshot current = requests.get(1).reply(120, 115);
		runClientThread();
		assertSame(current, shown());

		screen.showSetup(4151);
		history.checkSelection();
		assertNull(history.frame());
	}

	@Test
	public void emptyOrUnselectedSlotsCannotUseAStaleItem()
	{
		screen.inspect(3, GrandExchangeOfferState.EMPTY, 4151);
		history.update();
		assertNull(history.frame());

		screen.inspect(3, GrandExchangeOfferState.SELLING, 0);
		history.update();
		screen.selectedSlot = 0;
		history.update();
		screen.selectedSlot = 9;
		history.update();
		assertEquals(0, requests.size());
	}

	@Test
	public void inspectionWaitsForAutoAndRestoresTheSnapshotAfterAPrompt()
	{
		screen.inspect(4, GrandExchangeOfferState.SELLING, 1603);
		mode = PriceHistoryMode.OFF;
		history.update();
		assertNull(history.frame());
		mode = PriceHistoryMode.AUTO;
		conflict = OtherPriceGraphs.Conflict.FLIPPING_UTILITIES;
		history.update();
		assertNull(history.frame());
		assertEquals(0, requests.size());

		conflict = OtherPriceGraphs.Conflict.NONE;
		history.update();
		Request request = requests.get(0);
		assertEquals(NOW - 86400, request.start);
		PriceSnapshot snapshot = request.reply(120, 110);
		runClientThread();
		assertSame(snapshot, shown());
		screen.openQuantityPrompt();
		assertNull(history.frame());
		history.update();
		screen.closePrompt();
		history.update();
		assertSame(snapshot, shown());
		assertEquals(1, requests.size());
	}

	@Test
	public void inspectingTheSameSlotAfterOverviewOrGeExitStartsFresh()
	{
		screen.inspect(3, GrandExchangeOfferState.BUYING, 1603);
		history.update();
		screen.showOverview();
		history.checkSelection();
		screen.inspect(3, GrandExchangeOfferState.BUYING, 1603);
		history.update();
		assertEquals(2, requests.size());
		requests.get(0).reply(100, 90);
		runClientThread();
		assertNull("the reopened slot is still loading", history.frame().snapshot);

		PriceSnapshot current = requests.get(1).reply(120, 110);
		runClientThread();
		assertSame(current, shown());

		screen.leaveGe();
		assertNull(history.frame());
		screen.inspect(3, GrandExchangeOfferState.BUYING, 1603);
		history.update();
		assertEquals(3, requests.size());
		assertNull(shown());
	}

	@Test
	public void sellSetupIsEligibleButAnUnresolvedOfferTypeIsNot()
	{
		screen.offerType = "";
		history.update();
		assertEquals("an opening screen whose type is unknown is not setup yet", 0, requests.size());

		screen.offerType = "Sell offer";
		history.update();
		assertEquals(1, requests.size());
	}

	@Test
	public void noItemChosenYetSendsNothing()
	{
		screen.itemId = -1;
		history.update();
		assertEquals(0, requests.size());
		assertNull(history.frame());
	}

	@Test
	public void itemSearchHidesTheGraphAndDefersTheRequestUntilSetupIsVisible()
	{
		screen.openItemSearch();
		history.update();
		assertEquals("no request while the graph could not show", 0, requests.size());
		assertNull(history.frame());

		screen.closePrompt();
		history.update();
		assertEquals(1, requests.size());
	}

	@Test
	public void promptsHideTheGraphAndKeepItsSnapshotWithoutRefetching()
	{
		history.update();
		PriceSnapshot snapshot = requests.get(0).reply(110, 100);
		runClientThread();

		screen.openPricePrompt();
		assertNull("hidden on the same frame the prompt opens", history.frame());
		history.update();
		screen.openQuantityPrompt();
		history.update();
		assertNull(history.frame());

		now += 600;
		screen.closePrompt();
		history.update();
		assertEquals("the fixed snapshot returns with no new request", 1, requests.size());
		assertSame(snapshot, shown());
	}

	@Test
	public void unusableChatboxBoundsHideTheGraphAndSendNothing()
	{
		screen.chatboxBounds.height = OfferScreen.CHAT_BUTTONS_HEIGHT + OfferScreen.MIN_HEIGHT - 1;
		history.update();
		assertEquals(0, requests.size());

		screen.chatboxBounds.height = OfferScreen.CHAT_BUTTONS_HEIGHT + OfferScreen.MIN_HEIGHT;
		screen.chatboxBounds.width = OfferScreen.MIN_WIDTH - 1;
		history.update();
		assertEquals(0, requests.size());

		screen.chatboxBounds.width = OfferScreen.MIN_WIDTH;
		screen.chatboxVisible = false;
		history.update();
		assertEquals(0, requests.size());

		screen.chatboxVisible = true;
		history.update();
		assertEquals("the smallest usable area is enough", 1, requests.size());
	}

	@Test
	public void overviewAndLeavingTheGeDiscardTheSnapshot()
	{
		history.update();
		requests.get(0).reply(110, 100);
		runClientThread();

		screen.showOverview();
		history.update();
		assertNull(history.frame());
		screen.showSetup(4151);
		history.update();
		assertEquals("reopening is a new view", 2, requests.size());
		assertNull("the old snapshot is gone", shown());

		screen.leaveGe();
		history.update();
		assertNull(history.frame());
		screen.showSetup(4151);
		history.update();
		assertEquals(3, requests.size());
	}

	@Test
	public void itemChangeDiscardsEvenWhileHiddenAndIgnoresTheOldReply()
	{
		history.update();
		Request first = requests.get(0);

		screen.openItemSearch();
		history.update();
		screen.itemId = 11802;
		history.update();
		first.reply(110, 100);
		runClientThread();
		screen.closePrompt();
		history.update();

		assertEquals(2, requests.size());
		assertEquals(11802, requests.get(1).itemId);
		assertNull("the first item's late reply must not show for the second", shown());

		PriceSnapshot second = requests.get(1).reply(500, 490);
		runClientThread();
		assertSame(second, shown());
	}

	@Test
	public void exitBetweenRenderedFramesInvalidatesTheRequestEvenForTheSameItem()
	{
		history.update();
		Request first = requests.get(0);
		screen.showOverview();
		history.checkSelection();
		screen.showSetup(4151);
		history.update();

		assertEquals(2, requests.size());
		PriceSnapshot current = requests.get(1).reply(120, 115);
		first.reply(110, 100);
		runClientThread();
		assertSame(current, shown());
	}

	@Test
	public void lateReplyFromAnEarlierViewOfTheSameItemIsIgnored()
	{
		history.update();
		Request first = requests.get(0);
		screen.showOverview();
		assertNull(history.frame());
		screen.showSetup(4151);
		history.update();
		Request second = requests.get(1);

		first.reply(110, 100);
		runClientThread();
		assertNull(shown());

		PriceSnapshot current = second.reply(120, 115);
		runClientThread();
		assertSame(current, shown());
		first.reply(999, 998);
		runClientThread();
		assertSame("a stale reply cannot replace the current snapshot either", current, shown());
	}

	@Test
	public void offSendsNothingAndSwitchingModesStartsAFreshView()
	{
		mode = PriceHistoryMode.OFF;
		history.update();
		assertEquals(0, requests.size());
		assertNull(history.frame());

		mode = PriceHistoryMode.AUTO;
		history.update();
		Request first = requests.get(0);

		mode = PriceHistoryMode.OFF;
		assertNull("Off hides the graph at once", history.frame());
		history.update();
		first.reply(110, 100);
		runClientThread();
		mode = PriceHistoryMode.AUTO;
		history.update();
		assertEquals(2, requests.size());
		assertNull("the reply sent before Off is discarded", shown());
	}

	@Test
	public void autoYieldsToAnotherGraphWithoutRequestingAndDrawsWhenItIsGone()
	{
		conflict = OtherPriceGraphs.Conflict.FLIPPING_UTILITIES;
		history.update();
		assertEquals(0, requests.size());
		assertNull(history.frame());

		conflict = OtherPriceGraphs.Conflict.NONE;
		history.update();
		assertEquals(1, requests.size());

		conflict = OtherPriceGraphs.Conflict.FLIPPING_UTILITIES;
		history.update();
		assertNull(history.frame());
		assertEquals(1, requests.size());
	}

	@Test
	public void overrideKeepsRangeControlsUntilAutoYieldsBetweenTicks()
	{
		conflict = OtherPriceGraphs.Conflict.FLIPPING_UTILITIES;
		mode = PriceHistoryMode.OVERRIDE;
		history.update();
		ChatboxPriceHistory.Frame drawn = history.frame();
		assertNotNull(drawn);
		history.selectRange(drawn, PriceHistoryRange.WEEK);
		runClientThread();
		assertEquals(PriceHistoryRange.WEEK, savedRange);
		history.selectRange(drawn, PriceHistoryRange.YEAR);
		mode = PriceHistoryMode.AUTO;
		assertNull(history.frame());
		runClientThread();
		assertEquals(PriceHistoryRange.WEEK, savedRange);
	}
}
