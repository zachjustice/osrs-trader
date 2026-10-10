package com.flipcopilot;

import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.FlipStats;
import com.flipcopilot.api.LastBuyPrice;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.SessionAuthorization;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.ui.StatsLedger;
import java.io.IOException;
import java.time.Clock;
import java.time.Duration;
import java.util.HashMap;
import java.util.HashSet;
import java.util.Map;
import java.util.Objects;
import java.util.Set;
import java.util.concurrent.Executor;
import java.util.function.BooleanSupplier;
import javax.annotation.Nullable;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * The Account's Portfolio reads over the Plugin session: {@code GET
 * /api/last-buy/{item_id}} for the Trade card's "Last buy" row and the
 * sell-side break-even highlighting, and {@code GET /api/flips} for the Stats
 * card. Both carry the session bearer and nothing that names an owner. Tax
 * configuration is public and never goes through here.
 *
 * <b>Last buys.</b> {@link #lastBuy} answers from the cache and never blocks;
 * an item not yet known is asked for once (identical requests in flight are
 * one call) and answers on a later call. A price is a fixed fact until the
 * Account buys again, so an entry stays until {@link #reset}, {@link
 * #setLastBuy} (the client saw a buy complete) or a change of binding. A
 * local buy also settles that item's failure, before or after its read fails.
 *
 * <b>Flips.</b> {@link #refreshFlips} reads the whole log into a {@link
 * StatsLedger}; a range is then a search over it, so a change of range makes
 * no request. A refresh asked for while one is in flight runs again when it
 * settles, because the answer in flight may predate the offer that caused it.
 *
 * <b>Isolation.</b> {@link #reset} drops the cache, the ledger and every reply
 * in flight; so does a change of bound origin, Account or Linked device seen
 * by any call. A reply applies only if the epoch it was sent under and
 * {@link PluginSession#isCurrent} still hold. Its in-flight marker clears
 * under the epoch alone, whatever its bearer: a renewal keeps the binding,
 * and so the epoch, so a reply that lands after its bearer was replaced must
 * still let the same read go out again under the successor (a Flips refresh
 * asked for meanwhile goes out at once).
 *
 * <b>Failures.</b> 401 goes to {@link PluginSession#reportUnauthorized}
 * (silent renewal; {@link PluginSession#authorization} is null until the
 * successor is verified, then the next call asks again), 403 to
 * {@link PluginSession#reportForbidden} (the session pauses, so nothing goes
 * out). 503, any other 5xx, a 429 and a network failure keep the last good
 * display, ask again no sooner than {@link #FAILURE_COOLDOWN_MS} (or the
 * Retry-After) later, and call {@link Listener#onUnavailable}. Flips schedules
 * its own retry at that deadline; any other
 * refusal is not asked again for the same item until a reset.
 *
 * <b>Threads.</b> Every method is safe from any thread (the highlighters read
 * on the client thread, the Sidebar on the EDT); state is under one lock and
 * no call out runs while a reply waits for it. {@link Listener} calls run on
 * the {@code ui} executor after the state they report is in place.
 */
public final class PersonalPortfolio
{
	private static final Logger log = LoggerFactory.getLogger(PersonalPortfolio.class);

	/** After a transient failure the same read is not asked again for this long. */
	public static final long FAILURE_COOLDOWN_MS = 15_000;
	private static final long DEFAULT_RETRY_AFTER_SECONDS = 60;

	/** Receives results on {@code ui}. */
	public interface Listener
	{
		/** A Flips reply was applied: draw the Stats card from {@link #ledger()}. */
		void onLedger();

		/** The server did not answer usefully: keep the last good display, show the Offline notice. */
		void onUnavailable();

		/** No failed read remains, so the Offline notice this class raised can go. */
		void onAvailable();
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor ui;
	private final Clock clock;
	private final Scheduler scheduler;
	private final Listener listener;
	private final BooleanSupplier personalAllowed;

	private final Object lock = new Object();
	private String binding;
	/** Bumped by every reset; a reply sent under an older one is dropped. */
	private long epoch;

	/** Absent: never asked. Present with null: asked, and the Account has no buy on record. */
	private final Map<Integer, Long> lastBuys = new HashMap<>();
	private final Set<Integer> lastBuysInFlight = new HashSet<>();
	private final Map<Integer, Long> lastBuyNotBefore = new HashMap<>();
	private final Set<Integer> failedLastBuys = new HashSet<>();

	private StatsLedger ledger = StatsLedger.empty();
	private boolean flipsInFlight;
	private boolean flipsAgain;
	private long flipsNotBefore;
	private boolean flipsFailed;
	private Scheduler.Cancellable flipsRetry;

	public PersonalPortfolio(FlipApiClient api, PluginSession session, Executor ui, Clock clock,
		Scheduler scheduler, Listener listener)
	{
		this(api, session, ui, clock, scheduler, listener, () -> true);
	}

	public PersonalPortfolio(FlipApiClient api, PluginSession session, Executor ui, Clock clock,
		Scheduler scheduler, Listener listener, BooleanSupplier personalAllowed)
	{
		this.api = api;
		this.session = session;
		this.ui = ui;
		this.clock = clock;
		this.scheduler = scheduler;
		this.listener = listener;
		this.personalAllowed = personalAllowed;
	}

	/**
	 * The Account's last buy price for {@code itemId}: null when it has none
	 * or it is not known yet (asking the server in the latter case), and null
	 * with no call when no Account is connected.
	 */
	@Nullable
	public Long lastBuy(int itemId)
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			return null;
		}
		synchronized (lock)
		{
			bind(auth);
			if (lastBuys.containsKey(itemId))
			{
				return lastBuys.get(itemId);
			}
			long now = clock.millis();
			if (lastBuysInFlight.contains(itemId) || now < lastBuyNotBefore.getOrDefault(itemId, 0L))
			{
				return null;
			}
			sendLastBuy(auth, itemId);
			return null;
		}
	}

	/** The client saw a buy complete at {@code price}: it is the Account's newest, whatever the server has yet. */
	public void setLastBuy(int itemId, long price)
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			return;
		}
		boolean recovered;
		long current;
		synchronized (lock)
		{
			bind(auth);
			lastBuys.put(itemId, price);
			// The price is known now, so nothing will ask again to clear a failure.
			lastBuyNotBefore.remove(itemId);
			recovered = failedLastBuys.remove(itemId);
			current = epoch;
		}
		if (recovered)
		{
			notifyAvailability(auth, current);
		}
	}

	/** The ledger from the last applied Flips reply; empty until one arrives and after a reset. */
	public StatsLedger ledger()
	{
		synchronized (lock)
		{
			return ledger;
		}
	}

	/** Reads the Account's Flips, or does nothing when no Account is connected. */
	public void refreshFlips()
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			return;
		}
		synchronized (lock)
		{
			bind(auth);
			if (flipsInFlight)
			{
				flipsAgain = true;
				return;
			}
			if (clock.millis() < flipsNotBefore)
			{
				return;
			}
			sendFlips(auth);
		}
	}

	/** Drops every cached price, the ledger and every reply in flight. */
	public void reset()
	{
		synchronized (lock)
		{
			dropAll();
		}
	}

	// -- last buys ---------------------------------------------------------------

	private void sendLastBuy(SessionAuthorization auth, int itemId)
	{
		if (!personalAllowed.getAsBoolean())
		{
			return;
		}
		long sent = epoch;
		lastBuysInFlight.add(itemId);
		try
		{
			api.fetchLastBuyPrice(auth.credential(), itemId, new FlipApiClient.LastBuyPriceCallback()
			{
				@Override
				public void onSuccess(LastBuyPrice price)
				{
					lastBuyReceived(auth, sent, itemId, price);
				}

				@Override
				public void onFailure(IOException e)
				{
					lastBuyRefused(auth, sent, itemId, e);
				}
			});
		}
		catch (IllegalArgumentException e)
		{
			lastBuysInFlight.remove(itemId);
			lastBuyNotBefore.put(itemId, Long.MAX_VALUE);
			log.warn("last buy not sent: {}", e.getMessage());
		}
	}

	private void lastBuyReceived(SessionAuthorization auth, long sent, int itemId, LastBuyPrice price)
	{
		synchronized (lock)
		{
			if (!settleLastBuy(auth, sent, itemId))
			{
				return;
			}
			// A buy the client saw complete while this was in flight is newer.
			lastBuys.putIfAbsent(itemId, price.getLastBuyPrice());
			lastBuyNotBefore.remove(itemId);
			failedLastBuys.remove(itemId);
		}
		notifyAvailability(auth, sent);
	}

	private void lastBuyRefused(SessionAuthorization auth, long sent, int itemId, IOException failure)
	{
		report(auth, failure);
		boolean unreachable;
		synchronized (lock)
		{
			if (!settleLastBuy(auth, sent, itemId))
			{
				return;
			}
			if (lastBuys.containsKey(itemId))
			{
				// A buy the client saw complete while this was in flight answers it.
				return;
			}
			long now = clock.millis();
			long until = holdUntil(now, failure);
			unreachable = until != Long.MAX_VALUE;
			if (unreachable)
			{
				lastBuyNotBefore.put(itemId, until);
				failedLastBuys.add(itemId);
			}
			else if (isSessionStop(failure))
			{
				// The session has stopped personal traffic; a later reconnect binds anew.
				return;
			}
			else
			{
				lastBuyNotBefore.put(itemId, Long.MAX_VALUE);
			}
		}
		if (unreachable)
		{
			notifyAvailability(auth, sent);
		}
	}

	// -- flips -------------------------------------------------------------------

	private void sendFlips(SessionAuthorization auth)
	{
		if (!personalAllowed.getAsBoolean())
		{
			return;
		}
		long sent = epoch;
		flipsInFlight = true;
		flipsAgain = false;
		api.fetchFlips(auth.credential(), new FlipApiClient.FlipStatsCallback()
		{
			@Override
			public void onSuccess(FlipStats flips)
			{
				flipsReceived(auth, sent, flips);
			}

			@Override
			public void onFailure(IOException e)
			{
				flipsRefused(auth, sent, e);
			}
		});
	}

	private void flipsReceived(SessionAuthorization auth, long sent, FlipStats flips)
	{
		StatsLedger next = StatsLedger.of(flips);
		boolean again;
		synchronized (lock)
		{
			if (!settleFlips(auth, sent))
			{
				return;
			}
			ledger = next;
			flipsNotBefore = 0;
			flipsFailed = false;
			if (flipsRetry != null)
			{
				flipsRetry.cancel();
				flipsRetry = null;
			}
			again = flipsAgain;
			if (again)
			{
				sendFlips(auth);
			}
		}
		ui.execute(listener::onLedger);
		notifyAvailability(auth, sent);
	}

	private void flipsRefused(SessionAuthorization auth, long sent, IOException failure)
	{
		report(auth, failure);
		boolean unreachable;
		synchronized (lock)
		{
			if (!settleFlips(auth, sent))
			{
				return;
			}
			long until = holdUntil(clock.millis(), failure);
			unreachable = until != Long.MAX_VALUE;
			flipsNotBefore = unreachable ? until : 0;
			if (unreachable)
			{
				flipsFailed = true;
				if (flipsRetry != null)
				{
					flipsRetry.cancel();
				}
				flipsRetry = scheduler.schedule(() -> {
					synchronized (lock)
					{
						// The epoch alone: after a renewal the retry asks under the successor.
						if (sent != epoch)
						{
							return;
						}
						flipsRetry = null;
					}
					refreshFlips();
				}, Duration.ofMillis(Math.max(0, until - clock.millis())));
			}
			if (!unreachable && !isSessionStop(failure))
			{
				log.warn("flips refused: {}", failure.getClass().getSimpleName());
			}
		}
		if (unreachable)
		{
			notifyAvailability(auth, sent);
		}
	}

	private void notifyAvailability(SessionAuthorization auth, long sent)
	{
		ui.execute(() -> {
			boolean unavailable;
			synchronized (lock)
			{
				if (!settle(auth, sent))
				{
					return;
				}
				unavailable = flipsFailed || !failedLastBuys.isEmpty();
			}
			if (unavailable)
			{
				listener.onUnavailable();
			}
			else
			{
				listener.onAvailable();
			}
		});
	}

	/**
	 * Settles the one last-buy read in flight for {@code itemId}: its marker
	 * clears under the epoch alone, whatever its bearer. True when its answer
	 * may also apply.
	 */
	private boolean settleLastBuy(SessionAuthorization auth, long sent, int itemId)
	{
		if (sent != epoch)
		{
			return false;
		}
		lastBuysInFlight.remove(itemId);
		return session.isCurrent(auth);
	}

	/**
	 * Settles the one Flips read in flight: its marker clears under the epoch
	 * alone, whatever its bearer. True when its answer may also apply. A stale
	 * answer runs a refresh asked for meanwhile under the bearer current now.
	 */
	private boolean settleFlips(SessionAuthorization auth, long sent)
	{
		if (!flipsInFlight || sent != epoch)
		{
			return false;
		}
		flipsInFlight = false;
		if (session.isCurrent(auth))
		{
			return true;
		}
		if (flipsAgain)
		{
			flipsAgain = false;
			ui.execute(this::refreshFlips);
		}
		return false;
	}

	// -- shared ------------------------------------------------------------------

	private void report(SessionAuthorization auth, IOException failure)
	{
		TransportException transport = failure instanceof TransportException ? (TransportException) failure : null;
		if (transport == null)
		{
			return;
		}
		if (transport.kind() == TransportException.Kind.AUTHENTICATION)
		{
			session.reportUnauthorized(auth);
		}
		else if (transport.kind() == TransportException.Kind.SCOPE)
		{
			session.reportForbidden(auth);
		}
	}

	private static boolean isSessionStop(IOException failure)
	{
		if (!(failure instanceof TransportException))
		{
			return false;
		}
		TransportException.Kind kind = ((TransportException) failure).kind();
		return kind == TransportException.Kind.AUTHENTICATION || kind == TransportException.Kind.SCOPE;
	}

	/** When a transient failure may be retried; {@link Long#MAX_VALUE} for a failure that is not transient. */
	private static long holdUntil(long now, IOException failure)
	{
		if (!(failure instanceof TransportException))
		{
			return saturatingAdd(now, FAILURE_COOLDOWN_MS);
		}
		TransportException transport = (TransportException) failure;
		switch (transport.kind())
		{
			case RATE_LIMITED:
				long seconds = transport.retryAfterSeconds() >= 0 ? transport.retryAfterSeconds()
					: DEFAULT_RETRY_AFTER_SECONDS;
				return saturatingAdd(now, seconds > Long.MAX_VALUE / 1000 ? Long.MAX_VALUE : seconds * 1000);
			case UNAVAILABLE:
			case SERVER:
				return saturatingAdd(now, FAILURE_COOLDOWN_MS);
			default:
				return Long.MAX_VALUE;
		}
	}

	/** False when a reply must be dropped: a reset, or the session moved on. */
	private boolean settle(SessionAuthorization auth, long sent)
	{
		return sent == epoch && session.isCurrent(auth);
	}

	private static long saturatingAdd(long start, long duration)
	{
		return duration > Long.MAX_VALUE - start ? Long.MAX_VALUE : start + duration;
	}

	/** A new origin, Account or Linked device drops everything held for the old one. */
	private void bind(SessionAuthorization auth)
	{
		String now = auth.origin().url() + "|" + auth.identity().userId() + "|" + auth.identity().deviceId();
		if (Objects.equals(now, binding))
		{
			return;
		}
		binding = now;
		dropAll();
	}

	private void dropAll()
	{
		epoch++;
		lastBuys.clear();
		lastBuysInFlight.clear();
		lastBuyNotBefore.clear();
		failedLastBuys.clear();
		ledger = StatsLedger.empty();
		flipsInFlight = false;
		flipsAgain = false;
		flipsNotBefore = 0;
		flipsFailed = false;
		if (flipsRetry != null)
		{
			flipsRetry.cancel();
			flipsRetry = null;
		}
	}
}
