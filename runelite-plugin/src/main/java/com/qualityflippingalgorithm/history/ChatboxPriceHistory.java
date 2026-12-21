package com.qualityflippingalgorithm.history;

import com.qualityflippingalgorithm.QfaConfig;
import java.awt.Rectangle;
import java.util.concurrent.Executor;
import java.util.function.BooleanSupplier;
import java.util.function.LongSupplier;
import java.util.function.Supplier;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.Client;
import net.runelite.client.callback.ClientThread;

/**
 * Owns the Price History graph's offer view on the client thread. Each
 * tick it opens a view and sends one request for the trailing day when
 * the graph may show, keeps the snapshot while a prompt or Item Search
 * hides it, and discards it on item change, exit, Off or yielding to
 * another graph. There is no timer or refresh: a view loads once, and only
 * a new view sends another request. Replies hop to the client thread and
 * apply only to the view that sent them.
 */
@Singleton
public class ChatboxPriceHistory
{
	static final long DAY_SEC = 24 * 60 * 60;

	private final Client client;
	private final Supplier<PriceHistoryMode> mode;
	private final BooleanSupplier otherGraphShowing;
	private final PriceHistorySource source;
	private final Executor clientThread;
	private final LongSupplier nowSec;
	private PriceHistoryView view = PriceHistoryView.initial();

	@Inject
	public ChatboxPriceHistory(Client client, QfaConfig config, OtherPriceGraphs otherGraphs,
		WikiPriceHistory source, ClientThread clientThread)
	{
		this(client, config::priceHistoryMode, otherGraphs::showing, source, clientThread::invokeLater,
			() -> System.currentTimeMillis() / 1000);
	}

	ChatboxPriceHistory(Client client, Supplier<PriceHistoryMode> mode, BooleanSupplier otherGraphShowing,
		PriceHistorySource source, Executor clientThread, LongSupplier nowSec)
	{
		this.client = client;
		this.mode = mode;
		this.otherGraphShowing = otherGraphShowing;
		this.source = source;
		this.clientThread = clientThread;
		this.nowSec = nowSec;
	}

	/** Client thread, once per game tick. */
	public void update()
	{
		OfferSetupScreen screen = OfferSetupScreen.read(client);
		if (screen.itemId == OfferSetupScreen.NO_ITEM || mode.get() != PriceHistoryMode.AUTO)
		{
			close();
			return;
		}
		if (view.stage != PriceHistoryView.Stage.CLOSED && view.itemId != screen.itemId)
		{
			close();
		}
		if (screen.area == null)
		{
			return;
		}
		if (otherGraphShowing.getAsBoolean())
		{
			close();
			return;
		}
		PriceHistoryView opened = view.open(screen.itemId);
		if (opened != view)
		{
			view = opened;
			request(opened);
		}
	}

	/** Observe exits between game ticks even when the overlay skips a frame. */
	public void checkSelection()
	{
		if (view.stage != PriceHistoryView.Stage.CLOSED && OfferSetupScreen.selectedItem(client) != view.itemId)
		{
			close();
		}
	}

	/** Client thread. Discards the view, so any reply still in flight is ignored. */
	public void close()
	{
		view = view.close();
	}

	private void request(PriceHistoryView requested)
	{
		long end = nowSec.getAsLong();
		long generation = requested.generation;
		source.fetch(requested.itemId, end - DAY_SEC, end,
			snapshot -> clientThread.execute(() -> view = view.receive(generation, snapshot)));
	}

	/**
	 * What to draw this frame, or null. Reads the screen again so a prompt
	 * opening between ticks hides the graph at once. Client thread.
	 */
	@Nullable
	Frame frame()
	{
		if (view.stage == PriceHistoryView.Stage.CLOSED || mode.get() != PriceHistoryMode.AUTO)
		{
			return null;
		}
		OfferSetupScreen screen = OfferSetupScreen.read(client);
		if (screen.itemId != view.itemId)
		{
			close();
			return null;
		}
		if (screen.area == null)
		{
			return null;
		}
		return new Frame(screen.area, view.snapshot);
	}

	/** The Chatbox area and the snapshot, null while loading. */
	static final class Frame
	{
		final Rectangle area;
		@Nullable
		final PriceSnapshot snapshot;

		Frame(Rectangle area, @Nullable PriceSnapshot snapshot)
		{
			this.area = area;
			this.snapshot = snapshot;
		}
	}
}
