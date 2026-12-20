package com.flipcopilot;

import com.flipcopilot.api.CharacterDetection;
import com.flipcopilot.api.DecisionAck;
import com.flipcopilot.api.DecisionSubmission;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.RecommendationPoll;
import com.flipcopilot.api.RecommendationRequest;
import com.flipcopilot.api.RecommendationSet;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.SessionAuthorization;
import com.flipcopilot.auth.SessionView;
import java.io.IOException;
import java.time.Duration;
import java.util.ArrayList;
import java.util.Collection;
import java.util.List;
import java.util.concurrent.Executor;
import java.util.function.BooleanSupplier;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * The Sidebar's Recommendations and the operator's Decisions over the Plugin
 * session: {@code POST /api/recommendations} and {@code POST /api/decisions}
 * with the bearer {@link PluginSession} hands out, and nothing else.
 *
 * <b>Idempotency.</b> {@link #poll} makes a new {@link RecommendationPoll} for
 * every logical poll, so each carries a fresh {@code Idempotency-Key}. Only a
 * transport retry of that same poll (a network failure, 429 or 503, 5xx) sends
 * the same object again, under the same key and body. A newer poll cancels the
 * older one's pending retry and its reply is dropped. A Decision is the same
 * shape: {@link #decide} retries the same {@link DecisionSubmission}, so its
 * {@code decision_id} survives every retry; a 409 or 404 is handed to
 * {@link Listener#onDecisionRefused} and never sent again as a new Decision.
 * Every queued attempt (a back-off, a 429 cooldown or a wait for renewal)
 * holds the Decision with the binding, session generation and tier it was
 * made under, not a bearer: the bearer is resolved when the attempt sends.
 *
 * <b>Replies.</b> A Recommendation applies only while the session that sent it
 * is still the current one ({@link PluginSession#isCurrent}: same Account,
 * Linked device and origin), the plugin's session generation and tier are
 * unchanged, the live-state/history revision matches, and no newer poll exists. A Decision retry
 * is dropped once the binding (origin, Account, Linked device), session
 * generation or tier changes, so a Decision made under Account A can never be
 * re-sent with Account B's bearer, while a renewal of the same binding keeps it.
 *
 * <b>Renewal.</b> 401 goes to {@link PluginSession#reportUnauthorized}
 * (silent renewal). A Decision refused with 401, whether its bearer is still
 * current or a renewal for another request already replaced it, and a Decision
 * made while a renewal withholds the bearer ({@link SessionView#renewing()}),
 * is held with the binding it was made under: origin, Account and Linked
 * device. {@link #resumePending} sends it, as the same
 * {@link DecisionSubmission} and within {@link #MAX_ATTEMPTS}, under the
 * verified successor only while that binding, the session generation and the
 * tier still match; otherwise it is dropped. A back-off or 429 retry that
 * comes due during a renewal joins that wait, and one that comes due after it
 * goes out under the successor.
 *
 * <b>Failures.</b> A 403 that says the Character is inactive goes to
 * {@link Listener#onInactive} with the Character's current access: the
 * session keeps running, since reads and evidence are still open to it, and
 * the poll is not retried. Any other 403 goes to
 * {@link PluginSession#reportForbidden}
 * (the session pauses, so nothing personal goes out until it resumes), 429
 * waits for {@code Retry-After}, and 503 or a network failure calls
 * {@link Listener#onUnavailable} so the Sidebar keeps its last good display
 * behind the Offline notice. Retries are bounded by {@link #MAX_ATTEMPTS}.
 *
 * <b>Threads.</b> Every method and every {@link Context} and {@link Listener}
 * call runs on the {@code ui} executor (the EDT in the plugin). HTTP runs on
 * OkHttp's dispatcher and hops back to {@code ui}. Nothing here reads the game
 * client: Fill and Focus stay direct-action-only, and no reply opens or writes
 * a Grand Exchange prompt.
 */
public final class PersonalRecommendations
{
	private static final Logger log = LoggerFactory.getLogger(PersonalRecommendations.class);

	/** One logical request is sent at most this many times in all, the first try included. */
	public static final int MAX_ATTEMPTS = 4;
	private static final long[] BACKOFF_SECONDS = {2, 5, 15};
	private static final long MAX_RETRY_AFTER_SECONDS = 300;

	/** What the plugin currently wants answered, read on {@code ui} when a reply lands. */
	public interface Context
	{
		/** The plugin's showing-session generation ({@code RecommendationSession.generation()}). */
		long generation();

		/** The selected Trade horizon in minutes. */
		int horizonMinutes();

		/** Changes with the active Offer snapshot, free Slots or accepted shared history. */
		long liveRevision();
	}

	/** Receives results on {@code ui}. */
	public interface Listener
	{
		/** A reply for the current question; apply it. */
		void onRecommendations(RecommendationSet set);

		default void onRecommendations(RecommendationSet set, long revision) { onRecommendations(set); }

		/** The server did not answer usefully (503, 5xx, network): keep the last good display, show the Offline notice. */
		void onUnavailable();

		/** The server refused a Decision for good (409, 404, or a refused body); it was not and will not be retried. */
		void onDecisionRefused(DecisionSubmission decision, TransportException why);

		/** The current poll was refused because its Character holds no Character slot; {@code character} says why. */
		default void onInactive(CharacterDetection.Character character)
		{
		}

		default void onInactive(CharacterDetection.Character character, long revision)
		{
			onInactive(character);
		}
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Executor ui;
	private final Scheduler scheduler;
	private final Context context;
	private final Listener listener;
	private final java.util.function.LongSupplier accessRevision;
	private final BooleanSupplier personalAllowed;

	/** Identifies the newest logical poll; ui-confined. */
	private long pollSeq;
	private Scheduler.Cancellable pollRetry;
	private boolean pollCoolingDown;
	private int activeDecisionCooldowns;
	private Scheduler.Cancellable pollCooldownTimer;
	private long pollCooldownVersion;
	private Runnable pendingPoll;
	private final List<PendingDecision> pendingDecisions = new ArrayList<>();
	private final List<PendingDecision> pendingRenewalDecisions = new ArrayList<>();

	/** One attempt at a Decision, with the binding and question it was made under; never a bearer. */
	private static final class PendingDecision
	{
		final String binding;
		final DecisionSubmission decision;
		final long generation;
		final int horizonMinutes;
		final int attempt;

		PendingDecision(String binding, DecisionSubmission decision, long generation,
			int horizonMinutes, int attempt)
		{
			this.binding = binding;
			this.decision = decision;
			this.generation = generation;
			this.horizonMinutes = horizonMinutes;
			this.attempt = attempt;
		}

		PendingDecision next()
		{
			return new PendingDecision(binding, decision, generation, horizonMinutes, attempt + 1);
		}
	}

	public PersonalRecommendations(FlipApiClient api, PluginSession session, Executor ui, Scheduler scheduler,
		Context context, Listener listener)
	{
		this(api, session, ui, scheduler, context, listener, () -> true);
	}

	public PersonalRecommendations(FlipApiClient api, PluginSession session, Executor ui, Scheduler scheduler,
		Context context, Listener listener, BooleanSupplier personalAllowed)
	{
		this(api, session, ui, scheduler, context, listener, personalAllowed,
			new java.util.concurrent.atomic.AtomicLong()::incrementAndGet);
	}

	public PersonalRecommendations(FlipApiClient api, PluginSession session, Executor ui, Scheduler scheduler,
		Context context, Listener listener, BooleanSupplier personalAllowed, java.util.function.LongSupplier accessRevision)
	{
		this.api = api;
		this.session = session;
		this.ui = ui;
		this.scheduler = scheduler;
		this.context = context;
		this.listener = listener;
		this.accessRevision = accessRevision;
		this.personalAllowed = personalAllowed;
	}

	/**
	 * Starts a new logical poll under a fresh key: the live game state as the
	 * strict request body. A no-op unless the session is connected. Zero gold
	 * and zero free slots are valid.
	 */
	public void poll(LiveContext live, Collection<Integer> skip)
	{
		reset();
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			return;
		}
		final Poll poll;
		try
		{
			poll = new Poll(++pollSeq, auth, new RecommendationPoll(
				new RecommendationRequest(live.gold(), live.freeSlots(), skip, live.activeOffers(), context.horizonMinutes(),
					live.membership(), live.f2pWorld())),
				context.generation(), context.horizonMinutes(), live.revision());
		}
		catch (IllegalArgumentException e)
		{
			log.warn("personal poll not sent: invalid input");
			listener.onUnavailable();
			return;
		}
		sendPoll(poll, 1);
	}

	/** Drops the pending retry and every reply still in flight (a restarted session, or a change of Account or tier). */
	public void reset()
	{
		pollSeq++;
		if (pollRetry != null)
		{
			pollRetry.cancel();
			pollRetry = null;
		}
		pendingPoll = null;
	}

	/**
	 * Records one accept or skip under the session that is connected now. The
	 * same {@code decision} is the retry unit; the caller makes a new
	 * {@link DecisionSubmission} for the next choice.
	 */
	public void decide(DecisionSubmission decision)
	{
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			SessionView view = session.view();
			if (view.renewing())
			{
				// The bearer is withheld only while it renews; the Decision waits for the successor.
				pendingRenewalDecisions.add(new PendingDecision(bindingOf(view), decision, context.generation(),
					context.horizonMinutes(), 1));
				return;
			}
			log.debug("decision not sent: no connected session");
			return;
		}
		sendDecision(new PendingDecision(bindingOf(auth), decision, context.generation(), context.horizonMinutes(), 1));
	}

	/**
	 * Sends every Decision held for a renewal under the bearer connected now,
	 * if its origin, Account, Linked device, session generation and tier still
	 * match, and drops the others. Does nothing while no bearer is handed out.
	 * The plugin calls it whenever the session is connected.
	 */
	public void resumePending()
	{
		if (!personalAllowed.getAsBoolean())
		{
			return;
		}
		if (session.authorization() == null || pendingRenewalDecisions.isEmpty())
		{
			return;
		}
		List<PendingDecision> ready = new ArrayList<>(pendingRenewalDecisions);
		pendingRenewalDecisions.clear();
		for (PendingDecision pending : ready)
		{
			sendDecision(pending);
		}
	}

	private static String bindingOf(SessionAuthorization auth)
	{
		return auth.origin() + "|" + auth.identity().userId() + "|" + auth.identity().deviceId();
	}

	private static String bindingOf(SessionView view)
	{
		return view.origin() + "|" + view.accountId() + "|" + view.deviceId();
	}

	// -- recommendations ------------------------------------------------------

	private void sendPoll(Poll poll, int attempt)
	{
		if (!personalAllowed.getAsBoolean())
		{
			return;
		}
		if (pollCoolingDown)
		{
			pendingPoll = () -> {
				if (current(poll)) sendPoll(poll, attempt);
			};
			return;
		}
		long revision = accessRevision.getAsLong();
		api.fetchRecommendations(poll.auth.credential(), poll.poll, new FlipApiClient.RecommendationSetCallback()
		{
			@Override
			public void onSuccess(RecommendationSet recommendations)
			{
				ui.execute(() -> received(poll, recommendations, revision));
			}

			@Override
			public void onFailure(IOException e)
			{
				ui.execute(() -> pollFailed(poll, attempt, e, revision));
			}
		});
	}

	private boolean current(Poll poll)
	{
		return poll.seq == pollSeq && session.isCurrent(poll.auth) && poll.generation == context.generation()
			&& poll.horizonMinutes == context.horizonMinutes() && poll.liveRevision == context.liveRevision();
	}

	private void received(Poll poll, RecommendationSet set, long revision)
	{
		if (!current(poll))
		{
			return;
		}
		listener.onRecommendations(set, revision);
	}

	private void pollFailed(Poll poll, int attempt, IOException failure, long revision)
	{
		TransportException transport = failure instanceof TransportException ? (TransportException) failure : null;
		if (!current(poll) || reportRefusal(poll.auth, transport))
		{
			return;
		}
		if (transport != null && transport.kind() == TransportException.Kind.CHARACTER_INACTIVE)
		{
			listener.onInactive(transport.character(), revision);
			return;
		}
		if (transport != null && !retryable(transport))
		{
			log.warn("personal poll refused: {}", transport.kind());
			listener.onUnavailable();
			return;
		}
		if (!isRateLimited(transport))
		{
			listener.onUnavailable();
		}
		if (attempt >= MAX_ATTEMPTS)
		{
			if (isRateLimited(transport)) coolPoll(delayFor(transport, attempt));
			return;
		}
		if (isRateLimited(transport))
		{
			pendingPoll = () -> {
				if (current(poll)) sendPoll(poll, attempt + 1);
			};
			coolPoll(delayFor(transport, attempt));
			return;
		}
		pollRetry = scheduler.schedule(() -> ui.execute(() -> {
			if (current(poll))
			{
				pollRetry = null;
				sendPoll(poll, attempt + 1);
			}
		}), delayFor(transport, attempt));
	}

	// -- decisions --------------------------------------------------------------

	/** The binding the session holds now: connected, or renewing in place; null otherwise. */
	private String currentBinding()
	{
		SessionAuthorization auth = session.authorization();
		if (auth != null)
		{
			return bindingOf(auth);
		}
		SessionView view = session.view();
		return view.renewing() ? bindingOf(view) : null;
	}

	/** True while the Decision's binding, session generation and tier are all still the current ones. */
	private boolean wanted(PendingDecision pending)
	{
		return pending.generation == context.generation() && pending.horizonMinutes == context.horizonMinutes()
			&& pending.binding.equals(currentBinding());
	}

	/**
	 * Sends one attempt under the bearer connected now. It waits for a renewal
	 * of its own binding or for a 429 cooldown, and is dropped once its binding
	 * or question changed.
	 */
	private void sendDecision(PendingDecision pending)
	{
		if (!personalAllowed.getAsBoolean())
		{
			return;
		}
		if (!wanted(pending))
		{
			log.debug("decision dropped: the binding or the question changed");
			return;
		}
		if (activeDecisionCooldowns > 0)
		{
			pendingDecisions.add(pending);
			return;
		}
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			// The bearer is withheld only while it renews; the Decision waits for the successor.
			pendingRenewalDecisions.add(pending);
			return;
		}
		api.postDecision(auth.credential(), pending.decision, new FlipApiClient.DecisionAckCallback()
		{
			@Override
			public void onSuccess(DecisionAck ack)
			{
				// recorded true (first use) and false (an identical retry) both mean durable.
			}

			@Override
			public void onFailure(IOException e)
			{
				ui.execute(() -> decisionFailed(auth, pending, e));
			}
		});
	}

	private void decisionFailed(SessionAuthorization auth, PendingDecision pending, IOException failure)
	{
		TransportException transport = failure instanceof TransportException ? (TransportException) failure : null;
		int attempt = pending.attempt;
		if (transport != null && transport.kind() == TransportException.Kind.AUTHENTICATION)
		{
			// A current bearer starts the renewal; a stale one changes nothing, as a renewal
			// for another request already replaced it. Either way the Decision is held for
			// the successor and is sent at once if that is already connected.
			session.reportUnauthorized(auth);
			if (attempt >= MAX_ATTEMPTS)
			{
				log.warn("decision not recorded after {} attempts", attempt);
				return;
			}
			pendingRenewalDecisions.add(pending.next());
			resumePending();
			return;
		}
		if (!wanted(pending) || reportRefusal(auth, transport))
		{
			return;
		}
		if (transport != null && !retryable(transport))
		{
			listener.onDecisionRefused(pending.decision, transport);
			return;
		}
		if (attempt >= MAX_ATTEMPTS)
		{
			if (isRateLimited(transport)) coolDecisions(delayFor(transport, attempt));
			log.warn("decision not recorded after {} attempts", attempt);
			return;
		}
		if (isRateLimited(transport))
		{
			pendingDecisions.add(pending.next());
			coolDecisions(delayFor(transport, attempt));
			return;
		}
		scheduler.schedule(() -> ui.execute(() -> sendDecision(pending.next())), delayFor(transport, attempt));
	}

	private void coolPoll(Duration delay)
	{
		pollCoolingDown = true;
		long version = ++pollCooldownVersion;
		if (pollCooldownTimer != null)
		{
			pollCooldownTimer.cancel();
		}
		pollCooldownTimer = scheduler.schedule(() -> ui.execute(() -> {
			if (version != pollCooldownVersion)
			{
				return;
			}
			pollCoolingDown = false;
			pollCooldownTimer = null;
			Runnable next = pendingPoll;
			pendingPoll = null;
			if (next != null)
			{
				next.run();
			}
		}), delay);
	}

	private void coolDecisions(Duration delay)
	{
		activeDecisionCooldowns++;
		scheduler.schedule(() -> ui.execute(() -> {
			activeDecisionCooldowns--;
			if (activeDecisionCooldowns > 0)
			{
				return;
			}
			List<PendingDecision> ready = new ArrayList<>(pendingDecisions);
			pendingDecisions.clear();
			for (PendingDecision next : ready)
			{
				sendDecision(next);
			}
		}), delay);
	}

	// -- shared -------------------------------------------------------------------

	/** 401 and 403 go to the session, which decides whether they still count; true when the failure was one of them. */
	private boolean reportRefusal(SessionAuthorization auth, TransportException failure)
	{
		if (failure == null)
		{
			return false;
		}
		switch (failure.kind())
		{
			case AUTHENTICATION:
				session.reportUnauthorized(auth);
				return true;
			case SCOPE:
				session.reportForbidden(auth);
				return true;
			default:
				return false;
		}
	}

	/** A network failure, 429, 503 and any other 5xx can succeed later; everything else the server meant. */
	private static boolean retryable(TransportException failure)
	{
		switch (failure.kind())
		{
			case RATE_LIMITED:
			case UNAVAILABLE:
			case SERVER:
				return true;
			default:
				return false;
		}
	}

	private static boolean isRateLimited(TransportException failure)
	{
		return failure != null && failure.kind() == TransportException.Kind.RATE_LIMITED;
	}

	/** Retry-After for a 429 (at least a second, at most {@link #MAX_RETRY_AFTER_SECONDS}), else a short growing back-off. */
	private static Duration delayFor(TransportException failure, int attempt)
	{
		if (isRateLimited(failure) && failure.retryAfterSeconds() >= 0)
		{
			return Duration.ofSeconds(Math.max(1, Math.min(failure.retryAfterSeconds(), MAX_RETRY_AFTER_SECONDS)));
		}
		return Duration.ofSeconds(BACKOFF_SECONDS[Math.min(attempt, BACKOFF_SECONDS.length) - 1]);
	}

	/** One logical poll: its identity, the session it was sent under, and what the plugin wanted when it was sent. */
	private static final class Poll
	{
		final long seq;
		final SessionAuthorization auth;
		final RecommendationPoll poll;
		final long generation;
		final int horizonMinutes;
		final long liveRevision;

		Poll(long seq, SessionAuthorization auth, RecommendationPoll poll, long generation, int horizonMinutes, long liveRevision)
		{
			this.liveRevision = liveRevision;
			this.seq = seq;
			this.auth = auth;
			this.poll = poll;
			this.generation = generation;
			this.horizonMinutes = horizonMinutes;
		}
	}
}
