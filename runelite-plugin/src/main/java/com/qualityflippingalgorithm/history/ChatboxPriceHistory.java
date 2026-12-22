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
 * Owns the Price History graph's offer view on the client thread. Game
 * ticks open a view and request the trailing day once when the graph
 * may show. Prompts and Item Search hide the graph but keep its snapshot.
 * Client ticks and rendered frames also discard the view on item or slot change
 * or exit, so a quick reopen cannot reuse an earlier reply. Game ticks
 * close the view on Off or when yielding to another graph.
 * Replies apply on the client thread only to the requesting view.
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
		OfferScreen screen = OfferScreen.read(client);
		if (screen == OfferScreen.NONE || mode.get() != PriceHistoryMode.AUTO)
		{
			close();
			return;
		}
		discardIfChanged(screen);
		if (OfferScreen.chatArea(client) == null)
		{
			return;
		}
		if (otherGraphShowing.getAsBoolean())
		{
			close();
			return;
		}
		PriceHistoryView opened = view.open(screen);
		if (opened != view)
		{
			view = opened;
			request(opened);
		}
	}

	/** Observe exits between game ticks even when the overlay skips a frame. */
	public void checkSelection()
	{
		if (view.stage != PriceHistoryView.Stage.CLOSED)
		{
			discardIfChanged(OfferScreen.read(client));
		}
	}

	private void discardIfChanged(OfferScreen screen)
	{
		if (!view.offer.sameOffer(screen))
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
		source.fetch(requested.offer.itemId, end - DAY_SEC, end,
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
		OfferScreen screen = OfferScreen.read(client);
		discardIfChanged(screen);
		Rectangle area = OfferScreen.chatArea(client);
		if (view.stage == PriceHistoryView.Stage.CLOSED || area == null)
		{
			return null;
		}
		return new Frame(area, view.snapshot);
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
