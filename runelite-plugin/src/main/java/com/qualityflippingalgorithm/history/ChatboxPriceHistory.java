package com.qualityflippingalgorithm.history;

import com.qualityflippingalgorithm.QfaConfig;
import java.awt.Rectangle;
import java.util.concurrent.Executor;
import java.util.function.Consumer;
import java.util.function.LongSupplier;
import java.util.function.Supplier;
import javax.annotation.Nullable;
import javax.inject.Inject;
import javax.inject.Singleton;
import net.runelite.api.ChatMessageType;
import net.runelite.api.Client;
import net.runelite.client.callback.ClientThread;
import net.runelite.client.config.ConfigManager;

/**
 * Owns the Price History graph's offer view on the client thread. Game
 * ticks open a view and request each selected range once when the graph
 * may show. Prompts and Item Search hide the graph but keep its snapshots.
 * Client ticks and rendered frames also discard the view on item or slot change
 * or exit, so a quick reopen cannot reuse an earlier reply. Game ticks
 * close the view on Off or when yielding to another graph.
 * Replies apply on the client thread only to the requesting view.
 */
@Singleton
public class ChatboxPriceHistory
{
	private final Client client;
	private final Supplier<PriceHistoryMode> mode;
	private final Supplier<OtherPriceGraphs.Conflict> conflict;
	private final PriceHistorySource source;
	private final Executor clientThread;
	private final LongSupplier nowSec;
	private final Supplier<PriceHistoryRange> selectedRange;
	private final Consumer<PriceHistoryRange> saveRange;
	private boolean warned;
	private PriceHistoryView view = PriceHistoryView.initial();

	@Inject
	public ChatboxPriceHistory(Client client, QfaConfig config, OtherPriceGraphs otherGraphs,
		WikiPriceHistory source, ClientThread clientThread, ConfigManager configManager)
	{
		this(client, config::priceHistoryMode, otherGraphs::conflict, source, clientThread::invokeLater,
			() -> System.currentTimeMillis() / 1000, config::priceHistoryRange,
			range -> configManager.setConfiguration(QfaConfig.GROUP, "priceHistoryRange", range));
	}

	ChatboxPriceHistory(Client client, Supplier<PriceHistoryMode> mode, Supplier<OtherPriceGraphs.Conflict> conflict,
		PriceHistorySource source, Executor clientThread, LongSupplier nowSec,
		Supplier<PriceHistoryRange> selectedRange, Consumer<PriceHistoryRange> saveRange)
	{
		this.client = client;
		this.mode = mode;
		this.conflict = conflict;
		this.source = source;
		this.clientThread = clientThread;
		this.nowSec = nowSec;
		this.selectedRange = selectedRange;
		this.saveRange = saveRange;
	}

	/** Client thread, once per game tick. */
	public void update()
	{
		OfferScreen screen = OfferScreen.read(client);
		if (screen == OfferScreen.NONE || mode.get() == PriceHistoryMode.OFF)
		{
			close();
			return;
		}
		discardIfChanged(screen);
		if (OfferScreen.chatArea(client) == null)
		{
			return;
		}
		if (yields(conflict.get()))
		{
			close();
			return;
		}
		view = view.open(screen);
		request(selectedRange.get());
	}

	private boolean yields(OtherPriceGraphs.Conflict other)
	{
		if (mode.get() == PriceHistoryMode.AUTO || other == OtherPriceGraphs.Conflict.NONE)
		{
			warned = false;
			return other != OtherPriceGraphs.Conflict.NONE;
		}
		if (other == OtherPriceGraphs.Conflict.UNSAFE)
		{
			if (!warned)
			{
				client.addChatMessage(ChatMessageType.GAMEMESSAGE, "",
					"Flip hid price history because another graph may cover it or receive its clicks.", null);
				warned = true;
			}
			return true;
		}
		warned = false;
		return false;
	}

	/** Observe exits between game ticks even when the overlay skips a frame. */
	public void checkSelection()
	{
		if (!view.isClosed())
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

	private void request(PriceHistoryRange range)
	{
		if (view.requested(range))
		{
			return;
		}
		view = view.request(range);
		long end = nowSec.getAsLong();
		long generation = view.generation;
		source.fetch(view.offer.itemId, range, end - range.durationSec, end,
			snapshot -> clientThread.execute(() -> view = view.receive(generation, range, snapshot)));
	}

	/** Mouse input is marshalled onto the client thread and scoped to the drawn offer. */
	void selectRange(Frame drawn, PriceHistoryRange range)
	{
		clientThread.execute(() -> {
			Frame current = frame();
			if (current != null && current.generation == drawn.generation)
			{
				saveRange.accept(range);
				request(range);
			}
		});
	}

	/**
	 * What to draw this frame, or null. Reads the screen again so a prompt
	 * opening between ticks hides the graph at once. Client thread.
	 */
	@Nullable
	Frame frame()
	{
		if (view.isClosed() || mode.get() == PriceHistoryMode.OFF)
		{
			return null;
		}
		OfferScreen screen = OfferScreen.read(client);
		discardIfChanged(screen);
		Rectangle area = OfferScreen.chatArea(client);
		if (view.isClosed() || area == null)
		{
			return null;
		}
		OtherPriceGraphs.Conflict other = conflict.get();
		if (yields(other))
		{
			return null;
		}
		if (other == OtherPriceGraphs.Conflict.FLIPPING_UTILITIES)
		{
			// The chart starts 5px down, draws up to 210px including padding,
			// then strokes the bottom edge. Cover its price targets too.
			int chartHeight = Math.min(area.height + OfferScreen.CHAT_BUTTONS_HEIGHT, 210);
			area.height = Math.max(area.height, chartHeight + 6);
		}
		PriceHistoryRange range = selectedRange.get();
		return new Frame(area, view.generation, range, view.snapshot(range));
	}

	/** The Chatbox area and the snapshot, null while loading. */
	static final class Frame
	{
		final Rectangle area;
		final long generation;
		final PriceHistoryRange range;
		@Nullable
		final PriceSnapshot snapshot;

		Frame(Rectangle area, long generation, PriceHistoryRange range, @Nullable PriceSnapshot snapshot)
		{
			this.area = area;
			this.generation = generation;
			this.range = range;
			this.snapshot = snapshot;
		}
	}
}
