package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterDetection;
import com.qualityflippingalgorithm.api.DecisionAck;
import com.qualityflippingalgorithm.api.DecisionSubmission;
import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.RecommendationPoll;
import com.qualityflippingalgorithm.api.RecommendationRequest;
import com.qualityflippingalgorithm.api.RecommendationSet;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
import com.qualityflippingalgorithm.auth.SessionView;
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
 * Each queued Decision owns its state (cooldown, backoff, awaiting bearer,
 * sending or terminal), original binding, session generation and tier. The
 * bearer is resolved and its binding checked when an attempt sends.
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
 * comes due during renewal or before the successor's Character check joins
 * that wait, and one that comes due afterward goes out under the successor.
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
 * client: Fill stays direct-action-only, and no reply opens or writes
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

	private enum DecisionState
	{
		QUEUED, COOLDOWN, BACKOFF, AWAITING_BEARER, SENDING, RECORDED, REFUSED, RETIRED
	}

	/** One logical Decision, with its original binding and question; never a bearer. */
	private static final class PendingDecision
	{
		final String binding;
		final DecisionSubmission decision;
		final long generation;
		final int horizonMinutes;
		int attempt = 1;
		DecisionState state = DecisionState.QUEUED;

		PendingDecision(String binding, DecisionSubmission decision, long generation,
			int horizonMinutes)
		{
			this.binding = binding;
			this.decision = decision;
			this.generation = generation;
			this.horizonMinutes = horizonMinutes;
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
		SessionView view = session.view();
		String binding = currentBinding(view);
		if (binding == null || (!view.renewing() && !personalAllowed.getAsBoolean()))
		{
			log.debug("decision not sent: no connected and checked session");
			return;
		}
		PendingDecision pending = new PendingDecision(binding, decision, context.generation(), context.horizonMinutes());
		pendingDecisions.add(pending);
		sendDecision(pending);
	}

	/**
	 * Rechecks Decisions waiting for the successor bearer or its Character
	 * check. The plugin calls it whenever personal requests become allowed.
	 */
	public void resumePending()
	{
		if (personalAllowed.getAsBoolean())
		{
			resumeDecisions(DecisionState.AWAITING_BEARER);
		}
	}

	private void resumeDecisions(DecisionState waiting)
	{
		for (PendingDecision pending : new ArrayList<>(pendingDecisions))
		{
			if (pending.state == waiting)
			{
				sendDecision(pending);
			}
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

	/** The binding from a single session snapshot: connected, or renewing in place. */
	private static String currentBinding(SessionView view)
	{
		return view.phase() == SessionView.Phase.CONNECTED || view.renewing() ? bindingOf(view) : null;
	}

	/** True while the Decision's binding, session generation and tier are all still the current ones. */
	private boolean wanted(PendingDecision pending, SessionView view)
	{
		return pending.generation == context.generation() && pending.horizonMinutes == context.horizonMinutes()
			&& pending.binding.equals(currentBinding(view));
	}

	/**
	 * Advances a queued Decision toward its next send, using one view to check
	 * the original binding and question. The separately obtained credential
	 * must still name that binding, since renewal or reconnect may intervene.
	 */
	private void sendDecision(PendingDecision pending)
	{
		SessionView view = session.view();
		if (!wanted(pending, view))
		{
			finishDecision(pending, DecisionState.RETIRED);
			return;
		}
		if (activeDecisionCooldowns > 0)
		{
			pending.state = DecisionState.COOLDOWN;
			return;
		}
		if (!personalAllowed.getAsBoolean())
		{
			pending.state = DecisionState.AWAITING_BEARER;
			return;
		}
		SessionAuthorization auth = session.authorization();
		if (auth == null)
		{
			pending.state = DecisionState.AWAITING_BEARER;
			return;
		}
		if (!pending.binding.equals(bindingOf(auth)))
		{
			finishDecision(pending, DecisionState.RETIRED);
			return;
		}
		pending.state = DecisionState.SENDING;
		api.postDecision(auth.credential(), pending.decision, new FlipApiClient.DecisionAckCallback()
		{
			@Override
			public void onSuccess(DecisionAck ack)
			{
				// recorded true (first use) and false (an identical retry) both mean durable.
				ui.execute(() -> finishDecision(pending, DecisionState.RECORDED));
			}

			@Override
			public void onFailure(IOException e)
			{
				ui.execute(() -> decisionFailed(auth, pending, e));
			}
		});
	}

	private void finishDecision(PendingDecision pending, DecisionState outcome)
	{
		pending.state = outcome;
		pendingDecisions.remove(pending);
	}

	private void decisionFailed(SessionAuthorization auth, PendingDecision pending, IOException failure)
	{
		if (!wanted(pending, session.view()))
		{
			finishDecision(pending, DecisionState.RETIRED);
			return;
		}
		TransportException transport = failure instanceof TransportException ? (TransportException) failure : null;
		if (transport != null && transport.kind() == TransportException.Kind.AUTHENTICATION)
		{
			// A current bearer starts a renewal; a stale one changes nothing. A
			// connected successor can already send this same Decision.
			session.reportUnauthorized(auth);
			if (pending.attempt >= MAX_ATTEMPTS)
			{
				abandonDecision(pending);
				return;
			}
			pending.attempt++;
			sendDecision(pending);
			return;
		}
		if (reportRefusal(auth, transport))
		{
			finishDecision(pending, DecisionState.REFUSED);
			return;
		}
		if (transport != null && !retryable(transport))
		{
			finishDecision(pending, DecisionState.REFUSED);
			listener.onDecisionRefused(pending.decision, transport);
			return;
		}
		Duration delay = delayFor(transport, pending.attempt);
		if (pending.attempt >= MAX_ATTEMPTS)
		{
			if (isRateLimited(transport)) coolDecisions(delay);
			abandonDecision(pending);
			return;
		}
		pending.attempt++;
		if (isRateLimited(transport))
		{
			pending.state = DecisionState.COOLDOWN;
			coolDecisions(delay);
			return;
		}
		backOff(pending, delay);
	}

	private void abandonDecision(PendingDecision pending)
	{
		log.warn("decision not recorded after {} attempts", pending.attempt);
		finishDecision(pending, DecisionState.RETIRED);
	}

	private void backOff(PendingDecision pending, Duration delay)
	{
		pending.state = DecisionState.BACKOFF;
		scheduler.schedule(() -> ui.execute(() -> {
			if (pending.state == DecisionState.BACKOFF)
			{
				sendDecision(pending);
			}
		}), delay);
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
			resumeDecisions(DecisionState.COOLDOWN);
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
