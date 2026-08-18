package com.flipcopilot.offers;

import java.io.IOException;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.Map;
import java.util.UUID;
import java.util.concurrent.Executor;
import java.util.concurrent.ScheduledExecutorService;
import javax.inject.Inject;
import javax.inject.Singleton;
import lombok.extern.slf4j.Slf4j;
import net.runelite.api.Client;
import net.runelite.api.GameState;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;
import net.runelite.api.ItemComposition;
import net.runelite.api.events.GameStateChanged;
import net.runelite.api.events.GrandExchangeOfferChanged;
import net.runelite.client.eventbus.EventBus;
import net.runelite.client.eventbus.Subscribe;
import net.runelite.client.game.ItemManager;

/**
 * Builds Flip Copilot's own GE offer history, replacing the plugin's prior
 * dependency on the separate "Flipping Utilities" plugin's JSON dump. Tracks
 * every offer across all 8 slots (not just Flip Copilot's own suggestions),
 * matching what the Python side's FIFO matching (flip/tradelog/matching.py)
 * assumes: full account history.
 *
 * Per slot, a new {@link TrackedOffer} (with a fresh uuid) is created the
 * first time that slot is seen in a non-EMPTY state; the same uuid is reused
 * for every later update to that slot until it next reports EMPTY. Only two
 * moments are written to disk: when an offer is first posted (BUYING/
 * SELLING) and when it reaches a terminal state (BOUGHT/SOLD/CANCELLED_BUY/
 * CANCELLED_SELL) -- intermediate partial-fill ticks in between are dropped,
 * since the terminal event already carries the final quantity. Once a slot's
 * terminal write has happened, later events for that same slot (e.g. RuneLite
 * refiring the same terminal state before the slot is collected/cleared) are
 * dropped too, so a refire can never overwrite the recorded completedAtMs.
 *
 * On startup/login, {@link #adoptActiveOffers()} snapshots any offer already
 * active in a slot before this tracker started watching it, with an unknown
 * (null) posted time -- the same tolerance flip/tradelog/matching.py already
 * documents for Flipping Utilities' own ~15% missing tradeStartedAt case.
 *
 * Thread-confinement: like every other RuneLite event-driven collaborator in
 * this plugin, `startUp()`/`shutDown()` and all {@code @Subscribe} callbacks
 * run on the single client thread, so `tracked` and `model` are only ever
 * touched there and need no synchronization. Disk writes are the one thing
 * moved off that thread (see {@link #persist}) -- the model is serialized to
 * a JSON string synchronously, on the client thread, before being handed to
 * {@link #writeExecutor}, so the background write can never race a later
 * client-thread mutation of the live `model` object.
 */
@Slf4j
@Singleton
public class OfferTracker
{
	private final Client client;
	private final ItemManager itemManager;
	private final OfferHistoryFile historyFile;

	// Package-private (not final) so tests can point this at a temp file
	// instead of the real ~/.runelite/flipcopilot/trades.json.
	Path livePath = OfferHistoryFile.defaultLivePath();

	// Package-private so tests can seed/inspect it without going through a
	// real Client via register()/adoptActiveOffers().
	OfferHistoryFile.PluginJson model = new OfferHistoryFile.PluginJson();

	// Package-private so tests can substitute a synchronous executor (e.g.
	// Runnable::run) instead of RuneLite's real background executor.
	Executor writeExecutor;

	private final Map<Integer, TrackedOffer> tracked = new HashMap<>();

	@Inject
	public OfferTracker(Client client, ItemManager itemManager, OfferHistoryFile historyFile, ScheduledExecutorService executor)
	{
		this.client = client;
		this.itemManager = itemManager;
		this.historyFile = historyFile;
		this.writeExecutor = executor;
	}

	public void register(EventBus eventBus)
	{
		model = historyFile.load(livePath);
		tracked.clear();
		eventBus.register(this);
		adoptActiveOffers();
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
	}

	@Subscribe
	public void onGrandExchangeOfferChanged(GrandExchangeOfferChanged event)
	{
		handleOfferChange(event.getSlot(), event.getOffer(), false);
	}

	@Subscribe
	public void onGameStateChanged(GameStateChanged event)
	{
		if (event.getGameState() == GameState.LOGGED_IN)
		{
			adoptActiveOffers();
		}
	}

	private void adoptActiveOffers()
	{
		adoptOffers(client.getGrandExchangeOffers());
	}

	// Package-private so tests can drive this without a real Client.
	void adoptOffers(GrandExchangeOffer[] offers)
	{
		if (offers == null)
		{
			return;
		}
		for (int slot = 0; slot < offers.length; slot++)
		{
			GrandExchangeOffer offer = offers[slot];
			if (offer == null || offer.getState() == GrandExchangeOfferState.EMPTY || tracked.containsKey(slot))
			{
				continue;
			}
			handleOfferChange(slot, offer, true);
		}
	}

	// `adopted` distinguishes an offer we're seeing for the first time
	// because it was already active before we started watching (posted
	// time unknown) from one whose posting we actually observed live.
	void handleOfferChange(int slot, GrandExchangeOffer offer, boolean adopted)
	{
		GrandExchangeOfferState state = offer.getState();
		if (state == GrandExchangeOfferState.EMPTY)
		{
			tracked.remove(slot);
			return;
		}

		boolean terminal = isTerminal(state);
		TrackedOffer t = tracked.get(slot);
		boolean isNew = t == null;
		if (isNew)
		{
			Long postedAtMs = adopted ? null : System.currentTimeMillis();
			t = new TrackedOffer(UUID.randomUUID().toString(), postedAtMs);
			tracked.put(slot, t);
		}
		else if (terminal && t.terminalPersisted)
		{
			// A later event for an offer whose completion we already
			// recorded (e.g. RuneLite refiring the same terminal state
			// while the filled offer still sits uncollected) -- must not
			// overwrite the original completedAtMs with a fresh timestamp.
			return;
		}
		else if (!terminal)
		{
			// Intermediate partial-fill tick, same state as last time --
			// nothing new to persist; the terminal event will carry the
			// final quantity.
			return;
		}

		persist(slot, offer, state, t, terminal);
		if (terminal)
		{
			t.terminalPersisted = true;
		}
	}

	private void persist(int slot, GrandExchangeOffer offer, GrandExchangeOfferState state, TrackedOffer t, boolean terminal)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = t.uuid;
		record.id = offer.getItemId();
		record.buy = isBuy(state);
		record.price = offer.getPrice();
		record.qtyFilled = offer.getQuantitySold();
		record.qtyTotal = offer.getTotalQuantity();
		record.slot = slot;
		record.state = state.name();
		record.tradeStartedAt = t.postedAtMs;
		if (terminal)
		{
			record.completedAtMs = System.currentTimeMillis();
		}

		model.upsert(offer.getItemId(), resolveItemName(offer.getItemId()), record);

		// Serialize now, on the client thread, so the background write
		// below can never race a later mutation of the live `model` object
		// -- only the slow disk I/O is offloaded, not the model update.
		String json = historyFile.toJson(model);
		Path target = livePath;
		writeExecutor.execute(() -> {
			try
			{
				historyFile.writeJson(target, json);
			}
			catch (IOException e)
			{
				log.warn("Failed to write offer history to {}: {}", target, e.toString());
			}
		});
	}

	private String resolveItemName(int itemId)
	{
		try
		{
			ItemComposition comp = itemManager.getItemComposition(itemId);
			return comp != null ? comp.getName() : "";
		}
		catch (RuntimeException e)
		{
			return "";
		}
	}

	private static boolean isTerminal(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.SOLD
			|| state == GrandExchangeOfferState.CANCELLED_BUY
			|| state == GrandExchangeOfferState.CANCELLED_SELL;
	}

	private static boolean isBuy(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BUYING
			|| state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.CANCELLED_BUY;
	}

	private static class TrackedOffer
	{
		final String uuid;
		final Long postedAtMs;
		boolean terminalPersisted;

		TrackedOffer(String uuid, Long postedAtMs)
		{
			this.uuid = uuid;
			this.postedAtMs = postedAtMs;
		}
	}
}
