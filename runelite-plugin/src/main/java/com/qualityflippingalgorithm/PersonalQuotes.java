package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.PersonalQuote;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
import com.qualityflippingalgorithm.auth.SessionView;
import java.io.IOException;
import java.time.Clock;
import java.time.Duration;
import java.util.HashMap;
import java.util.Iterator;
import java.util.Map;
import java.util.Objects;
import java.util.function.LongSupplier;
import java.util.function.Supplier;
import java.util.concurrent.Executor;
import javax.annotation.Nullable;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * The Account's on-demand Quotes over the Plugin session: {@code GET
 * /api/quote/{item_id}} with the bearer {@link PluginSession} hands out. The
 * Viewing item's Quote, the pinned item's reason and every in-game
 * highlighter read through {@link #get}, which never blocks and never
 * touches the game.
 *
 * <b>Quota.</b> The server spends one allowance per Quote for an item its
 * Snapshot does not hold: 90 a minute with burst 30 per Account. The plugin
 * cannot tell which Quotes those are, so it keeps one Character window inside
 * its share of the Account allowance (one third of the server's burst and rate),
 * in four ways:
 * <ul>
 * <li>A Quote is cached for {@link #TTL_MS} per item, horizon and live
 * context (gold, free Slots, active Offers and accepted-history revision), so a cache hit makes no call.</li>
 * <li>Identical requests in flight are one call: a second {@link #get} for
 * the same key waits for the first.</li>
 * <li>Distinct items go out concurrently, but a local token bucket
 * ({@link #BURST} tokens, one more every {@link #REFILL_MS}) caps the rate for this window
 * even when the live context changes under every item.</li>
 * <li>A 429 suppresses every Quote call, for every item and every caller, for
 * the server's {@code Retry-After}.</li>
 * </ul>
 * A request the bucket, the back-off or an earlier failure holds back is not
 * queued: {@link #get} answers with the last good Quote in the same context and the next
 * {@link #get} asks again once it may. A recurring view therefore refreshes at
 * most once per {@link #TTL_MS}. A view that has nothing good to show must not
 * wait on a Quote that is not coming: a request the bucket, a transient failure or a 429 holds back
 * keeps one {@link Listener#onChanged} scheduled for when it may go out, and
 * every other hold has a {@link #failure} to show.
 *
 * <b>Last good.</b> While a Quote loads, is refused or has failed, {@link
 * #get} keeps answering with the last good Quote for that item and horizon
 * within the same effective personal context. A change in gold, free Slots,
 * active Offers or accepted history drops that fallback along with old flights.
 * A balance change retires the old context immediately, including replies
 * already waiting on the EDT. The next normal lookup supplies the new balance.
 * A null result means no good Quote is known for the current context.
 * The Sidebar checks {@link #isCurrent} before presenting a cached price as
 * updated, including while the Account is waiting for its next request.
 * A highlighter can be first to read an expired price. Notify the Sidebar
 * once per expired Quote, even if the Account quota defers its refresh.
 *
 * <b>Isolation.</b> {@link #reset} drops the cache and every reply in flight
 * (a tier change, or the Sidebar dropping its showing session), and calls
 * {@link Listener#onChanged} once when it dropped one, since that reply never
 * will. A change of
 * bound Account, Linked device, origin or effective personal context seen by
 * {@link #get} does the same.
 * The shared Retry-After and token bucket belong to the origin and Account,
 * so a Linked device change or a return to an earlier Account keeps its quota.
 * A reply applies only if no reset has dropped its flight ({@link FetchState})
 * and {@link PluginSession#isCurrent} still holds.
 *
 * <b>Advice mode.</b> The plugin's {@link AdviceMode} decides which Quotes
 * serve, so the Sidebar and every highlighter agree on it. Every reply
 * reports its access and whether the Free allowance is spent through
 * {@link Listener#onAnswer}. Only a newer answer can change access. A sale
 * can also update independently of other items in the same sell-only period.
 * A Quote serves only while the mode is the kind its
 * reply stated (buy plan under {@link AdviceMode.Kind#BUY}, sell-only under
 * {@link AdviceMode.Kind#SELL_ONLY}, nothing under
 * {@link AdviceMode.Kind#INACTIVE}). A Quote or reply in flight asked before
 * the current kind began ({@link AdviceMode#since}) is dropped, so a buy plan
 * asked before exhaustion, or a sell-only answer asked before recovery, never
 * reaches the Sidebar or a highlighter afterwards. A reply of the other kind
 * that the plugin has not decided on yet serves nothing and is not asked
 * again; one an accepted newer answer overruled is asked again.
 *
 * <b>Failures.</b> 401 goes to {@link PluginSession#reportUnauthorized}, which
 * renews the connection silently; until the successor is verified
 * {@link PluginSession#authorization} is null and no Quote goes out, then the
 * next {@link #get} asks again under it (the in-flight marker settles whatever
 * the bearer, and a renewal keeps the cache's binding). 403 goes to
 * {@link PluginSession#reportForbidden} (the session pauses, and no Quote goes
 * out until it resumes), except one saying the Character is inactive: that
 * drops every Quote held or in flight, like exhaustion, and goes to
 * {@link Listener#onInactive} while the session keeps running. 503, any
 * other 5xx and a network failure keep the last good Quote in the same context, ask again after
 * {@link #FAILURE_COOLDOWN_MS}, and call {@link Listener#onUnavailable} so the
 * Sidebar shows the Offline notice. Any other refusal (an unknown item) is not
 * asked again until the cache entry would have expired. A request outside what
 * {@link FlipApiClient#fetchQuote} accepts fails at once, before it takes a
 * token, so it cannot starve the Quotes that can go out.
 *
 * <b>Threads.</b> {@link #get}, {@link #failure} and {@link #reset} are safe from
 * any thread (the highlighters read on the client thread, the Sidebar on the
 * EDT); all state is under one lock, and no call out runs while a reply
 * waits for it. {@link Listener} calls run on the {@code ui} executor, after
 * the state they report is in place, while the game context, tier and session
 * binding that asked for the Quote are still current. Nothing here reads
 * the game client or touches a Grand Exchange prompt. A Quote changes what
 * the Sidebar and highlighters show. Fill stays direct-action-only (ADR-0004).
 */
public final class PersonalQuotes
{
	private static final Logger log = LoggerFactory.getLogger(PersonalQuotes.class);

	/** How long a Quote answers without a new call. */
	public static final long TTL_MS = 60_000;
	/** This process's burst: a third of the server's burst 30, so three concurrent Character windows fit the Account allowance. */
	public static final int BURST = 10;
	/** This process's rate, 30 a minute: a third of the server's 90 a minute, so three concurrent Character windows fit the Account allowance. One more token this often. */
	public static final long REFILL_MS = 2_000;
	/** After a 503, 5xx or network failure, the same Quote is not asked again for this long. */
	public static final long FAILURE_COOLDOWN_MS = 15_000;
	private static final long DEFAULT_RETRY_AFTER_SECONDS = 60;

	/** Why no Quote can be shown for an item and horizon. */
	public enum Failure
	{
		/** Never sent: the item, horizon, gold or free Slots are outside what the server accepts. */
		NOT_ASKABLE,
		/** The server refused it, such as an item it does not list. */
		REFUSED,
		/** A 503, other 5xx or network failure. */
		UNREACHABLE
	}

	/** Receives results on {@code ui}. */
	public interface Listener
	{
		/** A reply was applied, or a call ended without one: draw again from {@link #get}. */
		void onChanged();

		/** A caller is using the last good price while it waits for a new Quote. */
		default void onQuoteExpired(int itemId)
		{
		}

		/** The current answer includes any sell guidance for this item. Ignore older access revisions. */
		default void onAnswer(PersonalQuote quote, long revision)
		{
		}

		/** A failure belongs to the requested item even when a different Quote restores service. */
		default void onPriceFailed(int itemId, long revision)
		{
		}

		/** The server did not answer usefully (503, 5xx, network): keep the last good display, show the Offline notice. */
		void onUnavailable();

		/** A successful Quote response makes the Quote transport available again. */
		void onAvailable();

		/**
		 * A Quote was refused because the Character holds no Character slot,
		 * and every Quote held or in flight was dropped with it.
		 */
		default void onInactive(CharacterDetection.Character character)
		{
		}

		/** Return false when a newer access answer makes this refusal stale. */
		default boolean onInactive(CharacterDetection.Character character, long revision)
		{
			onInactive(character);
			return true;
		}
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor ui;
	private final Clock clock;
	private final Scheduler scheduler;
	private final Listener listener;
	private final LongSupplier accessRevision;
	private final LongSupplier contextGeneration;
	private final Supplier<AdviceMode> mode;

	private final Object lock = new Object();
	/** A cache reset, including a change of gold, retires even a reply already in the UI queue. */
	private volatile long resetGeneration;
	private String binding;
	private final Map<Key, Entry> entries = new HashMap<>();
	private final Map<Slot, Entry> lastGood = new HashMap<>();
	private final Map<Slot, Failure> failures = new HashMap<>();
	/** Each key in flight or held back; every reset clears it, so a reply sent before one settles nothing. */
	private final Map<Key, FetchState> fetches = new HashMap<>();
	/** The access revision each key in {@link #fetches} was last asked at. */
	private final Map<Key, Long> askedAt = new HashMap<>();
	/** Everything asked before this revision is already dropped. */
	private long retiredBefore;
	private final Map<String, Quota> quotas = new HashMap<>();
	private Quota quota;
	private LiveContext liveContext;
	private Scheduler.Cancellable wake;
	private long wakeAtMs;
	private long wakeSeq;

	public PersonalQuotes(FlipApiClient api, PluginSession session, Executor ui, Clock clock, Scheduler scheduler,
		Listener listener, LongSupplier accessRevision, Supplier<AdviceMode> mode, LongSupplier contextGeneration)
	{
		this.api = api;
		this.session = session;
		this.ui = ui;
		this.clock = clock;
		this.scheduler = scheduler;
		this.listener = listener;
		this.accessRevision = accessRevision;
		this.mode = mode;
		this.contextGeneration = contextGeneration;
	}

	/**
	 * The Quote for {@code itemId} under the live context, asking the server
	 * when none is fresh and nothing holds the call back. Returns the fresh
	 * Quote on a hit, else the last good one for this item and horizon, else
	 * null. Null with no call as well when no Account is connected.
	 */
	@Nullable
	public ItemQuote get(int itemId, int horizonMinutes, LiveContext context)
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			return null;
		}
		Key key = new Key(itemId, horizonMinutes, context);
		Slot slot = key.slot();
		synchronized (lock)
		{
			bind(auth);
			if (!context.equals(liveContext))
			{
				dropCache();
				liveContext = context;
			}
			long now = clock.millis();
			prune(now);
			AdviceMode advice = mode.get();
			if (advice.kind() == AdviceMode.Kind.INACTIVE)
			{
				return null;
			}
			retire(advice.since());
			Entry hit = entries.get(key);
			if (hit != null && !hit.servesUnder(advice))
			{
				if (advice.accepts(hit.revision))
				{
					// The plugin has not decided on this reply yet; onChanged follows its decision.
					return null;
				}
				// A newer accepted answer overruled it: ask again.
				entries.remove(key);
				hit = null;
			}
			if (hit != null)
			{
				return hit.quote;
			}
			Entry good = lastGood.get(slot);
			ItemQuote fallback = good != null && good.servesUnder(advice) ? good.quote : null;
			if (fallback != null && !good.expiryReported)
			{
				// Redrawing the open offer reads the same fallback. Only the first read notifies.
				good.expiryReported = true;
				deliver(auth, deliveryGeneration(), () -> listener.onQuoteExpired(itemId));
			}
			FlipApiClient.QuoteProblem problem = FlipApiClient.quoteProblem(itemId, horizonMinutes,
				context.gold(), context.freeSlots());
			if (problem != null)
			{
				// Checked before the bucket: a call that never goes out spends no allowance.
				if (failures.put(slot, Failure.NOT_ASKABLE) != Failure.NOT_ASKABLE)
				{
					log.warn("personal quote not sent: {}", problem);
				}
				return fallback;
			}
			FetchState fetch = fetches.get(key);
			if (fetch != null && !fetch.ready(now))
			{
				// A different key may wake first. Re-arm this deadline while
				// the open Offer or a dropped pin still needs a retry.
				if (!fetch.inFlight() && failures.get(slot) == Failure.UNREACHABLE)
				{
					wakeAt(fetch.retryAtMs(), now);
				}
				return fallback;
			}
			if (now < quota.suppressedUntilMs)
			{
				wakeAt(quota.suppressedUntilMs, now);
				return fallback;
			}
			if (!takeToken(now))
			{
				wakeAt(saturatingAdd(now, (long) Math.ceil((1 - quota.tokens) * REFILL_MS)), now);
				return fallback;
			}
			send(auth, key, now);
			return fallback;
		}
	}

	/**
	 * Why the last ask for this item and horizon failed, or null when it has
	 * not failed or a good Quote is known to show instead.
	 */
	@Nullable
	public Failure failure(int itemId, int horizonMinutes)
	{
		Slot slot = new Slot(itemId, horizonMinutes);
		synchronized (lock)
		{
			Entry good = lastGood.get(slot);
			return good != null && good.servesUnder(mode.get()) ? null : failures.get(slot);
		}
	}

	/** Test the exact displayed answer, since another reply can land between lookup and display. */
	boolean isCurrent(ItemQuote quote, int horizonMinutes)
	{
		synchronized (lock)
		{
			Entry last = lastGood.get(new Slot(quote.getItemId(), horizonMinutes));
			return last != null && last.quote == quote && last.fresh(clock.millis()) && last.servesUnder(mode.get());
		}
	}

	/** A previous Quote can still be shown after a failed refresh. Only its own success verifies it. */
	@Nullable
	Failure lastFailure(int itemId, int horizonMinutes)
	{
		synchronized (lock)
		{
			return failures.get(new Slot(itemId, horizonMinutes));
		}
	}

	/** The owner already schedules any needed refresh. Never request one from the retired context. */
	void retireContext()
	{
		synchronized (lock)
		{
			dropCache();
		}
	}

	/** Drops every cached Quote and every reply in flight: a tier change, or the Sidebar's showing session ending. */
	public void reset()
	{
		boolean dropped;
		synchronized (lock)
		{
			dropped = anyInFlight();
			dropCache();
		}
		if (dropped)
		{
			// A dropped reply never calls back, and the view that was waiting
			// for it may have nothing else coming to redraw it.
			ui.execute(listener::onChanged);
		}
	}

	// -- calls ----------------------------------------------------------------

	private void send(SessionAuthorization auth, Key key, long now)
	{
		FetchState.Ticket flight = fetches.computeIfAbsent(key, ignored -> new FetchState()).begin(now);
		if (flight == null)
		{
			return;
		}
		long revision = accessRevision.getAsLong();
		long generation = deliveryGeneration();
		askedAt.put(key, revision);
		LiveContext live = key.context;
		api.fetchQuote(auth.credential(), key.itemId, key.horizonMinutes, live.gold(), live.freeSlots(), live.activeOffers(),
			live.membership(), live.f2pWorld(),
			new FlipApiClient.PersonalQuoteCallback()
			{
				@Override
				public void onSuccess(PersonalQuote quote)
				{
					received(auth, key, flight, quote, revision, generation);
				}

				@Override
				public void onFailure(IOException e)
				{
					refused(auth, key, flight, e, revision, generation);
				}
			});
	}

	private void received(SessionAuthorization auth, Key key, FetchState.Ticket flight, PersonalQuote quote, long revision, long generation)
	{
		synchronized (lock)
		{
			if (!settle(key, flight, auth, generation))
			{
				return;
			}
			fetches.remove(key);
			askedAt.remove(key);
			retire(mode.get().since());
			if (revision >= retiredBefore)
			{
				Entry entry = new Entry(ItemQuote.of(quote), clock.millis(), revision, quote.isExhausted());
				prune(entry.fetchedAtMs);
				entries.put(key, entry);
				lastGood.put(key.slot(), entry);
				failures.remove(key.slot());
			}
		}
		deliver(auth, generation, () -> {
			listener.onAnswer(quote, revision);
			listener.onChanged();
			listener.onAvailable();
		});
	}

	private void refused(SessionAuthorization auth, Key key, FetchState.Ticket flight, IOException failure, long revision, long generation)
	{
		TransportException transport = failure instanceof TransportException ? (TransportException) failure : null;
		if (transport != null && transport.kind() == TransportException.Kind.AUTHENTICATION)
		{
			session.reportUnauthorized(auth);
		}
		else if (transport != null && transport.kind() == TransportException.Kind.SCOPE)
		{
			session.reportForbidden(auth);
		}
		Failure failed = null;
		boolean limited = transport != null && transport.kind() == TransportException.Kind.RATE_LIMITED;
		synchronized (lock)
		{
			if (limited)
			{
				// The limit belongs to the issuing Account, even if renewal has
				// retired this reply. Install it before a redraw can ask again.
				Quota account = quotaFor(auth);
				account.suppressedUntilMs = Math.max(account.suppressedUntilMs,
					saturatingAdd(clock.millis(), retryAfterMs(transport)));
			}
			if (!settle(key, flight, auth, generation))
			{
				return;
			}
			if (transport == null || transport.kind() != TransportException.Kind.CHARACTER_INACTIVE)
			{
				long now = clock.millis();
				if (transport == null)
				{
					failed = Failure.UNREACHABLE;
					holdBack(key, saturatingAdd(now, FAILURE_COOLDOWN_MS), failed);
				}
				else
				{
					switch (transport.kind())
					{
						case UNAVAILABLE:
						case SERVER:
							failed = Failure.UNREACHABLE;
							holdBack(key, saturatingAdd(now, FAILURE_COOLDOWN_MS), failed);
							break;
						case RATE_LIMITED:
						case AUTHENTICATION:
						case SCOPE:
							// The Account deadline or session already controls the next request.
							break;
						default:
							log.warn("personal quote refused: {}", transport.kind());
							failed = Failure.REFUSED;
							holdBack(key, saturatingAdd(now, TTL_MS), failed);
							break;
					}
				}
			}
		}
		if (transport != null && transport.kind() == TransportException.Kind.CHARACTER_INACTIVE)
		{
			CharacterDetection.Character character = transport.character();
			deliver(auth, generation, () -> {
				if (listener.onInactive(character, revision))
				{
					synchronized (lock)
					{
						// No Quote asked before an accepted inactive answer may reach a highlighter.
						LiveContext context = liveContext;
						dropCache();
						liveContext = context;
					}
				}
				listener.onChanged();
			});
			return;
		}
		// A rate-limited sale also lacks a verified price, without a transport outage.
		if (failed != null || limited)
		{
			deliver(auth, generation, () -> listener.onPriceFailed(key.itemId, revision));
		}
		deliver(auth, generation, listener::onChanged);
		if (failed == Failure.UNREACHABLE)
		{
			deliver(auth, generation, listener::onUnavailable);
		}
	}

	/** Both counters only advance. A reset in either scope invalidates earlier replies. */
	private long deliveryGeneration()
	{
		return contextGeneration.getAsLong() + resetGeneration;
	}

	/** A logout can happen between receipt and EDT delivery. An in-place renewal keeps the binding. */
	private void deliver(SessionAuthorization auth, long generation, Runnable callback)
	{
		ui.execute(() -> {
			if (deliveryGeneration() == generation && session.isCurrentBinding(auth))
			{
				callback.run();
			}
		});
	}

	/** Ends a call's flight; false when its reply must be dropped (a reset, or the session moved on). */
	private boolean settle(Key key, FetchState.Ticket flight, SessionAuthorization auth, long generation)
	{
		FetchState fetch = fetches.get(key);
		if (fetch == null || !fetch.settle(flight))
		{
			return false;
		}
		if (!session.isCurrent(auth))
		{
			// A redraw during renewal may have found this flight still out.
			// Let the same view ask again now that the item is free.
			deliver(auth, generation, listener::onChanged);
			return false;
		}
		return deliveryGeneration() == generation;
	}

	private boolean anyInFlight()
	{
		for (FetchState fetch : fetches.values())
		{
			if (fetch.inFlight())
			{
				return true;
			}
		}
		return false;
	}

	/**
	 * A view held back by the quota is neither failed nor waiting on a reply,
	 * so nothing else would tell it to ask again: one redraw is kept pending
	 * for the earliest moment any held request may go out.
	 */
	private void wakeAt(long atMs, long now)
	{
		if (wake != null && wakeAtMs <= atMs)
		{
			return;
		}
		if (wake != null)
		{
			wake.cancel();
		}
		long seq = ++wakeSeq;
		wakeAtMs = atMs;
		long generation = deliveryGeneration();
		wake = scheduler.schedule(() -> woke(seq, generation), Duration.ofMillis(atMs - now));
	}

	private void woke(long seq, long generation)
	{
		synchronized (lock)
		{
			if (seq != wakeSeq)
			{
				return;
			}
			wake = null;
		}
		ui.execute(() -> {
			if (generation == deliveryGeneration())
			{
				listener.onChanged();
			}
		});
	}

	private void holdBack(Key key, long untilMs, Failure why)
	{
		fetches.get(key).fail(untilMs);
		failures.put(key.slot(), why);
	}

	private static long retryAfterMs(TransportException failure)
	{
		long seconds = failure.retryAfterSeconds() >= 0 ? failure.retryAfterSeconds() : DEFAULT_RETRY_AFTER_SECONDS;
		return seconds > Long.MAX_VALUE / 1000 ? Long.MAX_VALUE : seconds * 1000;
	}

	private static long saturatingAdd(long start, long duration)
	{
		return duration > Long.MAX_VALUE - start ? Long.MAX_VALUE : start + duration;
	}

	// -- state ------------------------------------------------------------------

	/** A new binding drops Quotes; the origin and Account retain their shared quota. */
	private void bind(SessionAuthorization auth)
	{
		String now = SessionView.displayBinding(auth);
		if (Objects.equals(now, binding))
		{
			return;
		}
		boolean first = binding == null;
		binding = now;
		dropCache();
		quota = quotaFor(auth);
		if (!first)
		{
			log.debug("personal quotes restarted for a new binding");
		}
	}

	private Quota quotaFor(SessionAuthorization auth)
	{
		String account = auth.origin().url() + "|" + auth.identity().userId();
		return quotas.computeIfAbsent(account, ignored -> new Quota(clock.millis()));
	}

	private void dropCache()
	{
		resetGeneration++;
		if (wake != null)
		{
			wakeSeq++;
			wake.cancel();
			wake = null;
		}
		liveContext = null;
		entries.clear();
		lastGood.clear();
		failures.clear();
		fetches.clear();
		askedAt.clear();
	}

	/**
	 * Drops every Quote and every reply in flight asked before the current
	 * advice mode began at {@code since}: each was asked under another kind.
	 */
	private void retire(long since)
	{
		if (since <= retiredBefore)
		{
			return;
		}
		retiredBefore = since;
		entries.values().removeIf(entry -> entry.revision < since);
		lastGood.values().removeIf(entry -> entry.revision < since);
		Iterator<Map.Entry<Key, Long>> asked = askedAt.entrySet().iterator();
		while (asked.hasNext())
		{
			Map.Entry<Key, Long> flight = asked.next();
			if (flight.getValue() < since)
			{
				fetches.remove(flight.getKey());
				asked.remove();
			}
		}
	}

	private boolean takeToken(long now)
	{
		quota.tokens = Math.min(BURST, quota.tokens + (now - quota.tokensAtMs) / (double) REFILL_MS);
		quota.tokensAtMs = now;
		if (quota.tokens < 1)
		{
			return false;
		}
		quota.tokens -= 1;
		return true;
	}

	/** Drops expired entries (the last good Quote of each item is kept apart), so a changing live context cannot grow the cache. */
	private void prune(long now)
	{
		Iterator<Entry> it = entries.values().iterator();
		while (it.hasNext())
		{
			if (!it.next().fresh(now))
			{
				it.remove();
			}
		}
		fetches.values().removeIf(fetch -> fetch.ready(now));
		askedAt.keySet().retainAll(fetches.keySet());
	}

	private static final class Quota
	{
		long suppressedUntilMs;
		double tokens = BURST;
		long tokensAtMs;

		Quota(long now)
		{
			tokensAtMs = now;
		}
	}

	// -- values -------------------------------------------------------------------

	private static final class Slot
	{
		final int itemId;
		final int horizonMinutes;

		Slot(int itemId, int horizonMinutes)
		{
			this.itemId = itemId;
			this.horizonMinutes = horizonMinutes;
		}

		@Override
		public boolean equals(Object other)
		{
			return other instanceof Slot && ((Slot) other).itemId == itemId
				&& ((Slot) other).horizonMinutes == horizonMinutes;
		}

		@Override
		public int hashCode()
		{
			return Objects.hash(itemId, horizonMinutes);
		}
	}

	/** One question: an item at a horizon under one live context. The Account is the cache's binding. */
	private static final class Key
	{
		final int itemId;
		final int horizonMinutes;
		final LiveContext context;

		Key(int itemId, int horizonMinutes, LiveContext context)
		{
			this.itemId = itemId;
			this.horizonMinutes = horizonMinutes;
			this.context = context;
		}

		Slot slot()
		{
			return new Slot(itemId, horizonMinutes);
		}

		@Override
		public boolean equals(Object other)
		{
			if (!(other instanceof Key))
			{
				return false;
			}
			Key key = (Key) other;
			return itemId == key.itemId && horizonMinutes == key.horizonMinutes && context.equals(key.context);
		}

		@Override
		public int hashCode()
		{
			return Objects.hash(itemId, horizonMinutes, context);
		}
	}

	private static final class Entry
	{
		final ItemQuote quote;
		final long fetchedAtMs;
		/** The access revision the Quote was asked at. */
		final long revision;
		/** Its reply said the Free allowance is spent: no buy plan. */
		final boolean exhausted;
		boolean expiryReported;

		Entry(ItemQuote quote, long fetchedAtMs, long revision, boolean exhausted)
		{
			this.quote = quote;
			this.fetchedAtMs = fetchedAtMs;
			this.revision = revision;
			this.exhausted = exhausted;
		}

		boolean fresh(long now)
		{
			return now - fetchedAtMs < TTL_MS;
		}

		boolean servesUnder(AdviceMode advice)
		{
			return exhausted ? advice.kind() == AdviceMode.Kind.SELL_ONLY : advice.kind() == AdviceMode.Kind.BUY;
		}
	}
}
