package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.FlipStats;
import com.qualityflippingalgorithm.api.HeldBuy;
import com.qualityflippingalgorithm.api.LastBuyPrice;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
import com.qualityflippingalgorithm.auth.SessionView;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.ui.StatsLedger;
import java.io.IOException;
import java.time.Clock;
import java.time.Duration;
import java.util.HashMap;
import java.util.List;
import java.util.Map;
import java.util.Objects;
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
 * #setLastBuy} (the client saw a buy complete), {@link #evidenceAccepted} or
 * a change of binding. A local buy also settles that item's failure, before
 * or after its read fails.
 *
 * <b>Evidence revisions.</b> {@link #evidenceAccepted} (the server accepted
 * Offer evidence for the bound Character) bumps the revision without
 * dropping anything: every cached price, a known absence included, and the
 * ledger stay as the last good display. A price older than the revision is
 * asked again on its next {@link #lastBuy}, and the Flips are read again at
 * once. A reply carries the revision it was sent under and never replaces an
 * entry of that revision or a later one (a local buy is of the revision it
 * was seen in); an older reply still fills an unknown or older entry but
 * leaves it stale, so it is asked again. A failed refresh keeps the stale
 * price behind the Offline notice and the usual cooldown.
 *
 * <b>Flips.</b> {@link #refreshFlips} reads the whole log into a {@link
 * StatsLedger}; a range is then a search over it, so a change of range makes
 * no request. A refresh asked for while one is in flight runs again when it
 * settles, because the answer in flight may predate the offer that caused it.
 * The Sidebar takes the ledger and the state of both reads in one
 * {@link #snapshot}. A failed last buy affects the Offline notice only.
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
 * its own retry at that deadline. Other Flips refusals show the same notice
 * until the next successful read without scheduling a retry. Other last-buy
 * refusals wait for a reset.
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
	/** Bumped by accepted Offer evidence under the same binding; older entries are stale, not dropped. */
	private long revision;

	private final Map<Integer, LastBuy> lastBuys = new HashMap<>();

	@Nullable
	private StatsLedger ledger;
	private long ledgerRevision;
	private final FetchState flips = new FetchState();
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
			LastBuy entry = lastBuys.computeIfAbsent(itemId, ignored -> new LastBuy());
			if (entry.needsRead(revision, clock.millis()))
			{
				sendLastBuy(auth, itemId);
			}
			return entry.price;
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
			LastBuy entry = lastBuys.computeIfAbsent(itemId, ignored -> new LastBuy());
			recovered = entry.failed();
			entry.record(price, revision);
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
			return ledger == null ? StatsLedger.empty() : ledger;
		}
	}

	/** History can retain the last snapshot during a refresh. A sale cannot
	 * use a quantity that predates newly accepted Offer evidence. */
	@Nullable
	public List<HeldBuy> currentHeldBuys()
	{
		synchronized (lock)
		{
			return ledger == null || ledgerRevision != revision || flips.failed() ? null : ledger.heldBuys();
		}
	}

	/** One consistent read for the Stats figures and the Portfolio warning. */
	static final class Snapshot
	{
		enum State { PENDING, UNAVAILABLE, CURRENT, STALE }

		final State state;
		@Nullable final StatsLedger ledger;
		private final boolean lastBuyFailed;

		private Snapshot(@Nullable StatsLedger ledger, boolean flipsFailed, boolean lastBuyFailed)
		{
			this.ledger = ledger;
			this.lastBuyFailed = lastBuyFailed;
			if (ledger == null)
			{
				state = flipsFailed ? State.UNAVAILABLE : State.PENDING;
			}
			else
			{
				state = flipsFailed ? State.STALE : State.CURRENT;
			}
		}

		boolean offline()
		{
			return lastBuyFailed || state == State.UNAVAILABLE || state == State.STALE;
		}
	}

	Snapshot snapshot()
	{
		synchronized (lock)
		{
			return new Snapshot(ledger, flips.failed(), lastBuys.values().stream().anyMatch(LastBuy::failed));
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
			if (flips.request(clock.millis()))
			{
				sendFlips(auth);
			}
		}
	}

	/**
	 * The server accepted Offer evidence for the bound Character: keeps every
	 * cached price and the ledger as the last good display, asks for each
	 * price again on its next read and reads the Flips again now.
	 */
	public void evidenceAccepted(SessionAuthorization source)
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null || !SessionView.displayBinding(auth).equals(SessionView.displayBinding(source)))
		{
			return;
		}
		synchronized (lock)
		{
			if (!session.isCurrent(auth))
			{
				return;
			}
			bind(auth);
			revision++;
		}
		refreshFlips();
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
		long asOf = revision;
		lastBuys.get(itemId).begin();
		try
		{
			api.fetchLastBuyPrice(auth.credential(), itemId, new FlipApiClient.LastBuyPriceCallback()
			{
				@Override
				public void onSuccess(LastBuyPrice price)
				{
					lastBuyReceived(auth, sent, asOf, itemId, price);
				}

				@Override
				public void onFailure(IOException e)
				{
					lastBuyRefused(auth, sent, asOf, itemId, e);
				}
			});
		}
		catch (IllegalArgumentException e)
		{
			lastBuys.get(itemId).refuse(Long.MAX_VALUE);
			log.warn("last buy not sent: invalid input");
		}
	}

	private void lastBuyReceived(SessionAuthorization auth, long sent, long asOf, int itemId, LastBuyPrice price)
	{
		synchronized (lock)
		{
			if (!settleLastBuy(auth, sent, itemId))
			{
				return;
			}
			if (answered(itemId, asOf))
			{
				// A buy the client saw complete while this was in flight is newer.
				return;
			}
			lastBuys.get(itemId).record(price.getLastBuyPrice(), asOf);
		}
		notifyAvailability(auth, sent);
	}

	private void lastBuyRefused(SessionAuthorization auth, long sent, long asOf, int itemId, IOException failure)
	{
		report(auth, failure);
		boolean unreachable;
		synchronized (lock)
		{
			if (!settleLastBuy(auth, sent, itemId))
			{
				return;
			}
			if (answered(itemId, asOf))
			{
				// A buy the client saw complete while this was in flight answers it.
				return;
			}
			long now = clock.millis();
			long until = holdUntil(now, failure);
			unreachable = until != Long.MAX_VALUE;
			if (unreachable || !isSessionStop(failure))
			{
				lastBuys.get(itemId).refuse(until);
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
		FetchState.Ticket ticket = flips.begin(clock.millis());
		if (ticket == null)
		{
			return;
		}
		long sent = epoch;
		long asOf = revision;
		api.fetchFlips(auth.credential(), new FlipApiClient.FlipStatsCallback()
		{
			@Override
			public void onSuccess(FlipStats stats)
			{
				flipsReceived(auth, sent, ticket, stats, asOf);
			}

			@Override
			public void onFailure(IOException e)
			{
				flipsRefused(auth, sent, ticket, e);
			}
		});
	}

	private void flipsReceived(SessionAuthorization auth, long sent, FetchState.Ticket ticket, FlipStats stats, long asOf)
	{
		StatsLedger next = StatsLedger.of(stats);
		synchronized (lock)
		{
			if (!settleFlips(auth, ticket))
			{
				return;
			}
			ledger = next;
			ledgerRevision = asOf;
			flips.succeed();
			if (flipsRetry != null)
			{
				flipsRetry.cancel();
				flipsRetry = null;
			}
			if (flips.takeRerun())
			{
				sendFlips(auth);
			}
		}
		ui.execute(listener::onLedger);
		notifyAvailability(auth, sent);
	}

	private void flipsRefused(SessionAuthorization auth, long sent, FetchState.Ticket ticket, IOException failure)
	{
		report(auth, failure);
		synchronized (lock)
		{
			if (!settleFlips(auth, ticket) || isSessionStop(failure))
			{
				return;
			}
			long until = holdUntil(clock.millis(), failure);
			if (until != Long.MAX_VALUE)
			{
				flips.fail(until);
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
			else
			{
				// Mark the display stale without delaying the next event-driven refresh.
				flips.fail(0);
				log.warn("flips refused: {}", failure.getClass().getSimpleName());
			}
		}
		notifyAvailability(auth, sent);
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
				unavailable = snapshot().offline();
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

	/** True when the entry for {@code itemId} is of revision {@code asOf} or later, so a reply sent then changes nothing. */
	private boolean answered(int itemId, long asOf)
	{
		LastBuy known = lastBuys.get(itemId);
		return known != null && known.revision >= asOf;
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
		lastBuys.get(itemId).finish();
		return session.isCurrent(auth);
	}

	/**
	 * Settles the one Flips read in flight: its marker clears under the epoch
	 * alone, whatever its bearer. True when its answer may also apply. A stale
	 * answer runs a refresh asked for meanwhile under the bearer current now.
	 */
	private boolean settleFlips(SessionAuthorization auth, FetchState.Ticket ticket)
	{
		if (!flips.settle(ticket))
		{
			return false;
		}
		if (session.isCurrent(auth))
		{
			return true;
		}
		if (flips.takeRerun())
		{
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
		String now = SessionView.displayBinding(auth);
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
		ledger = null;
		flips.reset();
		if (flipsRetry != null)
		{
			flipsRetry.cancel();
			flipsRetry = null;
		}
	}

	/** A negative revision is unknown. A null price at a known revision means no buy. */
	private static final class LastBuy
	{
		private enum State { IDLE, FETCHING, BACKOFF, RETRYING, REFUSED }

		@Nullable
		private Long price;
		private long revision = -1;
		private State state = State.IDLE;
		private long notBefore;

		boolean needsRead(long current, long now)
		{
			return revision < current && (state == State.IDLE || state == State.BACKOFF && now >= notBefore);
		}

		boolean failed()
		{
			return state == State.BACKOFF || state == State.RETRYING;
		}

		void begin()
		{
			state = failed() ? State.RETRYING : State.FETCHING;
		}

		void finish()
		{
			state = failed() ? State.BACKOFF : State.IDLE;
		}

		void refuse(long until)
		{
			state = until == Long.MAX_VALUE ? State.REFUSED : State.BACKOFF;
			notBefore = until;
		}

		void record(@Nullable Long price, long revision)
		{
			this.price = price;
			this.revision = revision;
			// A local buy can settle a failure while a request is still outstanding.
			state = state == State.FETCHING || state == State.RETRYING ? State.FETCHING : State.IDLE;
		}
	}
}
