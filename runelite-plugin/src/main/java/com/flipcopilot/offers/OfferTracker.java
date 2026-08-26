package com.flipcopilot.offers;

import com.flipcopilot.highlight.LastBuyPriceCache;
import java.io.IOException;
import java.nio.file.Path;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.CountDownLatch;
import java.util.concurrent.Executor;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;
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
 * Two rules keep that adoption honest, because "did I watch this offer get
 * placed" cannot be answered by which callback happened to see it first:
 *
 * 1. A slot earns a real posted time only once this tracker has SEEN it
 *    empty ({@code slotsSeenEmpty}). Login delivers
 *    GrandExchangeOfferChanged for offers that were already on the book,
 *    and that callback is the "I watched this" path -- so without this rule
 *    an hour-old offer gets stamped with the login time whenever its event
 *    beats {@link #adoptActiveOffers()} to the slot. Which one wins is a
 *    race, so roughly 9% of recorded offers historically carried a
 *    fabricated posted time.
 *
 * 2. An offer already on the book keeps the uuid a previous session gave
 *    it, recovered from the loaded history by {@link #reattach}. The uuid
 *    otherwise lives only in {@code tracked}, which a client restart wipes
 *    -- so one real order became two rows, and the pre-restart row froze at
 *    whatever partial state it last held, forever claiming to be an open
 *    offer with 0 filled.
 *
 * Thread-confinement: like every other RuneLite event-driven collaborator in
 * this plugin, `startUp()`/`shutDown()` and all {@code @Subscribe} callbacks
 * run on the single client thread, so `tracked`, `model`, and
 * `appendsSinceCompaction` are only ever touched there and need no
 * synchronization. Disk writes are the one thing moved off that thread (see
 * {@link #persist}) -- anything serialized to a string happens synchronously,
 * on the client thread, before being handed to {@link #writeExecutor}, so the
 * background write can never race a later client-thread mutation of the live
 * `model` object.
 *
 * Two-tier write model (avoids rewriting the entire account history on every
 * single offer event): every event, including the one that crosses a
 * compaction threshold, first appends one line to {@link OfferHistoryWal}
 * (`trades.wal.jsonl`) -- O(1), fsynced. Only every
 * {@link #COMPACT_EVERY_N_EVENTS}th event serializes the full `model` and
 * rewrites the `trades.json` snapshot via {@link OfferHistoryFile}.
 * `register()` replays any WAL entries left over from a session that ended
 * without compacting (a crash -- {@link #unregister} forces one last
 * compaction on a normal plugin disable, but that's the only guaranteed
 * checkpoint, so recovery on the next `register()` is what bounds
 * `trades.json`'s staleness in the crash case). Replay is safe to repeat
 * since `PluginJson.upsert` is idempotent, keyed by uuid.
 *
 * {@link OfferPusher} turns finished offers into a push queue: every append
 * also hands the same entry to the pusher, which attempts to POST it (and
 * anything else still queued) to `flip web`'s `/api/offers` right away.
 * That queue is independent of the WAL file's own lifecycle -- compaction
 * clears the WAL on its usual schedule regardless of push status, and a
 * push that hasn't landed yet simply stays in the pusher's in-memory queue
 * until it does. Since the server upserts by uuid, re-pushing an
 * already-accepted entry (e.g. after a crash, which drops the in-memory
 * queue) is a harmless no-op -- `register()`'s WAL replay re-enqueues
 * whatever a crash left uncompacted, same as it re-folds it into `model`.
 */
@Slf4j
@Singleton
public class OfferTracker
{
	// Every event appends to the WAL; only every Nth one triggers a full
	// trades.json rewrite. Persisted events are already only post+terminal
	// per offer (~2 per completed flip), so this bounds trades.json
	// staleness to roughly 10 completed flips between compactions.
	private static final int COMPACT_EVERY_N_EVENTS = 20;

	// How often a background retry drains any WAL entries the server hasn't
	// acknowledged yet (e.g. it was unreachable when they were first
	// appended) -- see OfferPusher.
	private static final int PUSH_POLL_SECONDS = 60;

	private final Client client;
	private final ItemManager itemManager;
	private final OfferHistoryFile historyFile;
	private final OfferHistoryWal wal;
	private final OfferPusher pusher;
	private final LastBuyPriceCache lastBuyPriceCache;

	// Package-private (not final) so tests can point this at a temp file
	// instead of the real ~/.runelite/flipcopilot/trades.json.
	Path livePath = OfferHistoryFile.defaultLivePath();

	// Package-private, same reason as livePath.
	Path walPath = OfferHistoryWal.defaultPath();

	// Package-private so tests can seed/inspect it without going through a
	// real Client via register()/adoptActiveOffers().
	OfferHistoryFile.PluginJson model = new OfferHistoryFile.PluginJson();

	// Package-private so tests can substitute a synchronous executor (e.g.
	// Runnable::run) instead of RuneLite's real background executor.
	Executor writeExecutor;

	// Same underlying executor as writeExecutor, kept under its real type so
	// the periodic push-retry task can be scheduled -- writeExecutor's
	// declared type is deliberately narrowed to plain Executor for the test
	// seam above.
	private final ScheduledExecutorService scheduledExecutor;
	private ScheduledFuture<?> pushPollTask;

	private final Map<Integer, TrackedOffer> tracked = new HashMap<>();
	// Slots this tracker has observed EMPTY during THIS session. Only a slot
	// in here can produce a live posted time -- see the class doc, rule 1.
	private final Set<Integer> slotsSeenEmpty = new HashSet<>();
	private int appendsSinceCompaction;

	@Inject
	public OfferTracker(Client client, ItemManager itemManager, OfferHistoryFile historyFile, OfferHistoryWal wal, ScheduledExecutorService executor, OfferPusher pusher, LastBuyPriceCache lastBuyPriceCache)
	{
		this.client = client;
		this.itemManager = itemManager;
		this.historyFile = historyFile;
		this.wal = wal;
		this.writeExecutor = executor;
		this.scheduledExecutor = executor;
		this.pusher = pusher;
		this.lastBuyPriceCache = lastBuyPriceCache;
	}

	/**
	 * Registers a listener for "the server has accepted some offers", so a
	 * consumer of `flip web`'s derived views (the Sidebar's Stats card) can
	 * refetch exactly when there is something new to see, instead of polling
	 * or guessing how long a push takes. Set it before {@link #register}.
	 */
	public void setOnOffersPushed(Runnable listener)
	{
		if (pusher != null)
		{
			pusher.setOnBatchPushed(listener);
		}
	}

	public void register(EventBus eventBus)
	{
		loadModel();
		tracked.clear();
		slotsSeenEmpty.clear();
		eventBus.register(this);
		adoptActiveOffers();
		if (pushPollTask != null)
		{
			// Guards against a second register() (without an intervening
			// unregister()) leaking the previous poll task.
			pushPollTask.cancel(false);
		}
		if (pusher != null && scheduledExecutor != null)
		{
			// In production writeExecutor and scheduledExecutor are the same
			// object, so this inner execute() is a same-thread re-post -- kept
			// anyway so confinement always follows the (mutable, test-facing)
			// writeExecutor field rather than assuming the two never diverge.
			pushPollTask = scheduledExecutor.scheduleWithFixedDelay(
				() -> writeExecutor.execute(() -> pusher.drainPending(writeExecutor)),
				PUSH_POLL_SECONDS, PUSH_POLL_SECONDS, TimeUnit.SECONDS);
		}
	}

	// Package-private so tests can exercise the snapshot-load + WAL-replay
	// recovery without a real Client (adoptActiveOffers, called by
	// register(), requires one) -- same seam philosophy as adoptOffers().
	void loadModel()
	{
		model = historyFile.load(livePath);
		List<OfferHistoryWal.Entry> pending = readWalTolerantly();
		for (OfferHistoryWal.Entry entry : pending)
		{
			model.upsert(entry.id, entry.name, entry.offer);
		}
		if (!pending.isEmpty())
		{
			// Entries a previous session appended but never compacted (a
			// crash before the next threshold/shutdown) -- fold them into a
			// fresh snapshot now so a recovered start is never left
			// straddling an un-compacted WAL.
			compactAsync();
			if (pusher != null)
			{
				// The same entries may also never have reached the server
				// (e.g. the crash coincided with, or followed, a stretch
				// where it was unreachable) -- catch it up now instead of
				// waiting for the next periodic tick.
				writeExecutor.execute(() -> {
					pusher.enqueueAll(pending);
					pusher.drainPending(writeExecutor);
				});
			}
		}
	}

	public void unregister(EventBus eventBus)
	{
		eventBus.unregister(this);
		if (pushPollTask != null)
		{
			// false: this task only ever runs on scheduledExecutor, RuneLite's
			// own shared thread -- interrupting it is not this plugin's call,
			// and could abort an in-progress write on that same thread (see
			// compactAndAwait below, which runs on it next).
			pushPollTask.cancel(false);
			pushPollTask = null;
		}
		// The only guaranteed checkpoint (register()'s crash-recovery
		// replay is what covers the case where this never ran, e.g. an
		// unclean shutdown) -- so a normal plugin disable always leaves
		// trades.json fully fresh. Must block: the client process can exit
		// shortly after shutDown() returns, and a fire-and-forget write
		// handed to the shared executor is not actually guaranteed to reach
		// disk before that happens.
		compactAndAwait();
	}

	private List<OfferHistoryWal.Entry> readWalTolerantly()
	{
		try
		{
			return wal.readAll(walPath);
		}
		catch (IOException e)
		{
			log.warn("Failed to read offer history WAL {}: {}", walPath, e.toString());
			return List.of();
		}
	}

	/** Fire-and-forget compaction -- {@link #register}'s crash-recovery fold-in, where nothing is waiting on the result. */
	private void compactAsync()
	{
		writeExecutor.execute(buildCompactionTask());
	}

	/**
	 * Blocks (bounded, so a stuck disk can't hang client shutdown forever)
	 * until the compaction actually reaches disk -- {@link #unregister}'s
	 * shutdown checkpoint, the one caller for which "guaranteed" needs to be
	 * true rather than best-effort.
	 */
	private void compactAndAwait()
	{
		CountDownLatch done = new CountDownLatch(1);
		Runnable task = buildCompactionTask();
		writeExecutor.execute(() -> {
			try
			{
				task.run();
			}
			finally
			{
				done.countDown();
			}
		});
		try
		{
			done.await(5, TimeUnit.SECONDS);
		}
		catch (InterruptedException e)
		{
			Thread.currentThread().interrupt();
		}
	}

	/**
	 * Builds the "write the current model as a fresh snapshot, then clear the
	 * WAL entries it just superseded" task shared by every compaction caller
	 * ({@link #compactAsync}, {@link #compactAndAwait}, and {@link #persist}'s
	 * threshold branch). Serializes synchronously -- on the client thread,
	 * before this returns -- so the returned Runnable's slow disk I/O can be
	 * handed to the executor without racing a later mutation of the live
	 * `model` object.
	 *
	 * The WAL is cleared unconditionally, regardless of push status --
	 * {@link OfferPusher}'s queue is independent of this file (see its class
	 * doc), so clearing the WAL here can never drop an entry the pusher
	 * still needs. Every event is appended to the WAL, and handed to the
	 * pusher, before this ever runs (see {@link #persist}/{@link
	 * #appendWal}), so there's nothing left to fall back to on a failed
	 * snapshot write, only a warning.
	 */
	private Runnable buildCompactionTask()
	{
		String json = historyFile.toJson(model);
		appendsSinceCompaction = 0;
		Path liveTarget = livePath;
		Path walTarget = walPath;
		return () -> {
			try
			{
				historyFile.writeJson(liveTarget, json);
				wal.clear(walTarget);
			}
			catch (IOException e)
			{
				log.warn("Failed to write offer history snapshot {}: {}", liveTarget, e.toString());
			}
		};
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
			if (offer != null && offer.getState() == GrandExchangeOfferState.EMPTY)
			{
				// A slot that is empty right now is a slot whose next offer
				// this tracker will genuinely watch being placed. A null
				// offer is NOT the same thing -- it means the client has no
				// answer for that slot yet, so claim nothing.
				slotsSeenEmpty.add(slot);
				continue;
			}
			if (offer == null || tracked.containsKey(slot))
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
			slotsSeenEmpty.add(slot);
			return;
		}

		if (isBuy(state) && offer.getQuantitySold() > 0 && lastBuyPriceCache != null)
		{
			// Updated on every tick a buy offer has bought at least one unit,
			// not just on the terminal (BOUGHT/CANCELLED_BUY) event -- the
			// operator can sell units from a still-partially-filled buy offer
			// (e.g. bought 2 of 5), and the break-even highlight
			// (SellOfferHighlighter) must reflect the price actually paid for
			// those units immediately, not whichever price this cache last
			// held from an unrelated, already-completed flip.
			lastBuyPriceCache.set(offer.getItemId(), offer.getPrice());
		}

		boolean terminal = isTerminal(state);
		TrackedOffer t = tracked.get(slot);
		if (t == null)
		{
			// `adopted` alone is not enough: the live-event path also
			// reaches offers that were on the book before this session
			// (class doc, rule 1). Only a slot this tracker watched go
			// empty can produce a posted time.
			//
			// Deliberately NOT also requiring getQuantitySold() == 0 here.
			// An offer the operator really did just place can arrive with
			// units already filled -- the GE can fill it inside the same
			// tick -- and that placement was genuinely observed. Nulling it
			// would throw away a true timestamp to catch a case rule 1
			// already covers.
			boolean watchedPlacement = !adopted && slotsSeenEmpty.contains(slot);
			t = reattach(slot, offer, state);
			if (t == null)
			{
				t = new TrackedOffer(UUID.randomUUID().toString(),
					watchedPlacement ? System.currentTimeMillis() : null);
			}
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

	/**
	 * Recovers the uuid (and original posted time) a previous session gave an
	 * offer that is still on the book -- see the class doc, rule 2. Returns
	 * null when the loaded history holds no such offer, which is the normal
	 * case for a genuinely new one.
	 *
	 * The match is deliberately strict: same slot, same item, same side, same
	 * price, same total quantity, and a record still in a non-terminal state.
	 * A completed offer must never lend its uuid to a later one that happens
	 * to look identical, and re-attaching the WRONG uuid would overwrite a
	 * real historical row via {@link OfferHistoryFile.PluginJson#upsert}.
	 * When in doubt this returns null: a duplicate row costs an analysis a
	 * ghost, an overwrite costs the operator a record they cannot rebuild.
	 *
	 * Quantity FILLED is deliberately not part of the match -- it is exactly
	 * what changed while the tracker was not watching.
	 */
	private TrackedOffer reattach(int slot, GrandExchangeOffer offer, GrandExchangeOfferState state)
	{
		boolean buy = isBuy(state);
		for (OfferHistoryFile.TradeEntry entry : model.trades)
		{
			if (entry.id != offer.getItemId())
			{
				continue;
			}
			for (OfferHistoryFile.OfferRecord record : entry.h.offers)
			{
				if (record.slot == slot
					&& record.buy == buy
					&& record.price == offer.getPrice()
					&& record.qtyTotal == offer.getTotalQuantity()
					&& !isTerminalState(record.state)
					&& record.uuid != null
					&& !record.uuid.isEmpty())
				{
					return new TrackedOffer(record.uuid, record.tradeStartedAt);
				}
			}
		}
		return null;
	}

	// The persisted `state` string is GrandExchangeOfferState.name(); an
	// unknown or absent value counts as non-terminal, so a record this code
	// cannot interpret is never treated as a finished offer.
	private static boolean isTerminalState(String state)
	{
		if (state == null)
		{
			return false;
		}
		switch (state)
		{
			case "BOUGHT":
			case "SOLD":
			case "CANCELLED_BUY":
			case "CANCELLED_SELL":
				return true;
			default:
				return false;
		}
	}

	private void persist(int slot, GrandExchangeOffer offer, GrandExchangeOfferState state, TrackedOffer t, boolean terminal)
	{
		OfferHistoryFile.OfferRecord record = new OfferHistoryFile.OfferRecord();
		record.uuid = t.uuid;
		record.id = offer.getItemId();
		record.buy = isBuy(state);
		record.price = offer.getPrice();
		// The gold actually moved so far, as opposed to `price` (what the
		// operator typed) -- the GE can fill a buy below the typed price and
		// refund the difference. See OfferRecord.spent's doc comment.
		record.spent = offer.getSpent();
		record.qtyFilled = offer.getQuantitySold();
		record.qtyTotal = offer.getTotalQuantity();
		record.slot = slot;
		record.state = state.name();
		record.tradeStartedAt = t.postedAtMs;
		if (terminal)
		{
			record.completedAtMs = System.currentTimeMillis();
		}

		String itemName = resolveItemName(offer.getItemId());
		model.upsert(offer.getItemId(), itemName, record);

		OfferHistoryWal.Entry walEntry = new OfferHistoryWal.Entry(offer.getItemId(), itemName, record);
		Path walTarget = walPath;

		// The counter and the compact-or-append decision are made here, on
		// the client thread (see class doc) -- only the slow disk I/O below
		// is offloaded, never a `model`/`appendsSinceCompaction` mutation.
		if (++appendsSinceCompaction >= COMPACT_EVERY_N_EVENTS)
		{
			// Every event -- including this, the triggering one -- is
			// appended to the WAL before compaction runs, so a push
			// triggered off that append (see appendWal) always sees it, and
			// compaction's own catch-up check always includes it.
			Runnable compaction = buildCompactionTask();
			writeExecutor.execute(() -> {
				appendWal(walTarget, walEntry);
				compaction.run();
			});
		}
		else
		{
			writeExecutor.execute(() -> appendWal(walTarget, walEntry));
		}
	}

	private void appendWal(Path walTarget, OfferHistoryWal.Entry entry)
	{
		try
		{
			wal.append(walTarget, entry);
			if (pusher != null)
			{
				pusher.enqueue(entry);
				pusher.drainPending(writeExecutor);
			}
		}
		catch (IOException e)
		{
			log.warn("Failed to append offer history WAL {}: {}", walTarget, e.toString());
		}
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
