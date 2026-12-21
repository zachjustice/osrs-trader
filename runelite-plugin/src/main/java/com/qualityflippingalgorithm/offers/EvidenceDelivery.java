package com.qualityflippingalgorithm.offers;

import com.qualityflippingalgorithm.api.FlipApiClient;
import com.qualityflippingalgorithm.api.TransportException;
import com.qualityflippingalgorithm.auth.PluginSession;
import com.qualityflippingalgorithm.auth.Scheduler;
import com.qualityflippingalgorithm.auth.SessionAuthorization;
import com.google.gson.Gson;
import java.io.IOException;
import java.time.Clock;
import java.time.Duration;
import java.util.ArrayDeque;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Random;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.Executor;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.ThreadLocalRandom;
import java.util.concurrent.TimeUnit;
import net.runelite.client.util.Filepath;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * Drains every Character partition recorded under the live credential's
 * Account to {@code POST
 * /api/characters/{character_id}/offer-observations}, each to the Character
 * it was recorded for ({@link PartitionedOfferEvidence}): whichever Character
 * is being played, if any, never chooses the target, so queues drain while
 * another Character is in the game or the game is logged out, and a
 * Character whose assignment ended still receives its history. A partition
 * recorded under another Account is never read, sent, removed or
 * dead-lettered: it stays paused and intact until its own Account is
 * connected again, and with no connected session nothing is read at all.
 *
 * <b>Passes.</b> {@link #deliver()} starts one pass, or one more after the
 * pass that is running (which may belong to an Account no longer connected):
 * at most {@link #MAX_BATCHES_PER_PASS} batches within {@link
 * #PASS_BUDGET_MS}, each bounded by {@link Limits} and by {@link
 * #REQUEST_TIMEOUT_MS}. {@link #start()} checks queued evidence immediately,
 * then ordinary checks wait five minutes plus fresh random jitter of 0–30
 * seconds after each entire pass finishes, including an empty check. This
 * lets observations accumulate after delivery and spreads clients' load.
 * The Offer Tracker also starts a pass after a durable
 * completion, cancellation, collection or replacement, when an identity
 * connects, on game login and logout, and after reconciliation discovers
 * history. Posting and continuing partial fills do not start a pass, reset
 * retries or request another pass; they can join an allowed pass's normal
 * queued batch. Failures retry at most three times after 2, 5 and 15 seconds
 * (429 honors Retry-After). Every completed retry or immediate pass restarts
 * the ordinary wait; the ordinary timer yields to a pending retry and never
 * shortens Retry-After. Only the latest scheduled retry may run: a superseded
 * or canceled retry whose timer still fires changes nothing, so the newest
 * Retry-After governs. After retry exhaustion, evidence waits for the next
 * ordinary check or an immediate trigger.
 *
 * <b>Fairness.</b> The batch budget is per device, shared by its Characters:
 * a pass takes one batch from each partition with work in turn, and the next
 * pass starts after the partition it served last, so one Character's backlog
 * never starves another's. A partition stops for the pass at its first batch
 * that is not completely resolved, or at a refusal of that partition alone
 * (404, 409, 413/422, a malformed answer, a local file it cannot read or
 * write); the others go on, and the pass ends with that outcome so it is
 * retried.
 *
 * <b>At least once.</b> Delivery never edits a queued event: a batch is a
 * projection of the queue ({@link EvidenceBatch}), and a retry or a new cut
 * sends the same event IDs, Parents, sequences and timestamps. Only the IDs
 * a committed acknowledgement names leave the queue, and only the queue of
 * the partition the batch was read from. An unresolved event is
 * acknowledged: a local record is kept for display first, labelled retained
 * but not counted, and is never read back into Offer state. A permanent
 * rejection is written in full to the partition's dead letter first; when
 * either write fails, the event stays queued. A head event too large to send
 * alone is dead-lettered with an audit reason and the rest keep moving.
 *
 * <b>Failures.</b> 401 goes to {@link PluginSession#reportUnauthorized}, which
 * renews the connection silently; the pass ends with every event queued, and
 * the next pass sends the same events under the verified successor. 403 goes
 * to {@link PluginSession#reportForbidden} (paused), 429 waits out {@code
 * Retry-After}. A 503 or other 5xx, network failure, timeout, shutdown or
 * session change ends the pass and keeps every event queued.
 * A reply applies only while the session that sent it is still current, so
 * an acknowledgement for Account A never touches anything once Account B is
 * bound; a reply after a timeout or shutdown is dropped, and the next pass
 * resends the same events for the server to acknowledge again.
 *
 * <b>Threads and processes.</b> Every state change runs on {@code work}, one
 * background thread. Public methods only hop onto it, so the client thread
 * never waits on the network or the disk here. Every RuneLite process of the
 * installation may deliver: a batch is read and its acknowledgement applied
 * under the partition's delivery lease, which one process at a time holds
 * ({@link OfferObservationOutbox#tryDeliveryLease}), so two windows never
 * send one partition's events at once; a partition another process is
 * delivering is skipped for the pass. Reading the batch and removing its
 * acknowledged IDs hold the partition's file lock, which the recorder holds
 * across an append and its sequence checkpoint, so an event appended in any
 * process while a batch is in flight is neither lost nor resent in that pass.
 * Statuses go out on {@code ui}.
 */
public final class EvidenceDelivery
{
	private static final Logger log = LoggerFactory.getLogger(EvidenceDelivery.class);

	/** Minimum ordinary wait after a completed pass, so new observations can batch. */
	public static final long CADENCE_MS = TimeUnit.MINUTES.toMillis(5);
	/** A pass starts no batch after this long, and a request in flight is abandoned by then. */
	public static final long PASS_BUDGET_MS = 20_000;
	/** A request with no answer by then is treated as lost; its events stay queued. */
	public static final long REQUEST_TIMEOUT_MS = 15_000;

	/**
	 * Delays before each retry of a pass that left evidence queued; its length
	 * bounds the retries before the next ordinary attempt. A rate-limited pass waits
	 * for Retry-After instead, at least {@link #MIN_RATE_LIMITED_RETRY_MS}.
	 */
	static final long[] RETRY_DELAYS_MS = {2_000, 5_000, 15_000};
	static final long MIN_RATE_LIMITED_RETRY_MS = 1_000;
	/** The device's upload burst: a pass sends at most this many batches. */
	public static final int MAX_BATCHES_PER_PASS = 4;
	static final long DEFAULT_RETRY_AFTER_SECONDS = 60;

	/** The server's per-request bounds for {@code POST /api/offer-observations}. */
	public static final class Limits
	{
		public static final Limits SERVER = new Limits(1 << 20, 1_000, 5_000);

		final int maxBytes;
		final int maxParents;
		final int maxObservations;

		public Limits(int maxBytes, int maxParents, int maxObservations)
		{
			if (maxBytes <= 0 || maxParents <= 0 || maxObservations <= 0)
			{
				throw new IllegalArgumentException("batch limits must be positive");
			}
			this.maxBytes = maxBytes;
			this.maxParents = maxParents;
			this.maxObservations = maxObservations;
		}
	}

	/** How a pass ended. Every outcome but IDLE and DELIVERED leaves work queued. */
	public enum Outcome
	{
		/** Nothing was queued for the connected partition. */
		IDLE,
		/** Every queued event was resolved. */
		DELIVERED,
		/** The pass used its batches or its budget; the rest waits for the next pass. */
		MORE_PENDING,
		/** The acknowledgement named only part of the batch; the rest is sent again later. */
		PARTIAL,
		/** No connected Account: nothing was read or sent. */
		NOT_CONNECTED,
		/** 429: no pass sends until Retry-After has passed. */
		RATE_LIMITED,
		/** 401: the session is renewing its bearer; everything stays queued for the next pass under the successor. */
		UNAUTHORIZED,
		/** 403: the session paused. */
		FORBIDDEN,
		/** 5xx, network failure, or a refused or malformed response. */
		RETRY,
		/** No answer within the request timeout or the pass budget. */
		TIMED_OUT,
		/** The session changed while the pass ran; nothing it brought back was applied. */
		STALE,
		/** A local file could not be read or written; affected events stay queued. */
		STORAGE_FAILED,
		/** The plugin is stopping; a reply still in flight is dropped. */
		SHUT_DOWN
	}

	/** One pass's end, for the Sidebar. Counts cover the connected identity's partitions. */
	public static final class Status
	{
		private final Outcome outcome;
		private final SessionAuthorization authorization;
		private final int pending;
		private final int unresolved;
		private final boolean acceptedChanges;

		Status(Outcome outcome, SessionAuthorization authorization, int pending, int unresolved, boolean acceptedChanges)
		{
			this.outcome = outcome;
			this.authorization = authorization;
			this.pending = pending;
			this.unresolved = unresolved;
			this.acceptedChanges = acceptedChanges;
		}

		/** True when the server accepted at least one event, so personal advice may have changed. */
		public boolean acceptedChanges()
		{
			return acceptedChanges;
		}

		public Outcome outcome()
		{
			return outcome;
		}

		/** The session the counts belong to; null when they belong to none. Check it with {@link PluginSession#isCurrent}. */
		public SessionAuthorization authorization()
		{
			return authorization;
		}

		/** Events still queued across the identity's partitions. */
		public int pending()
		{
			return pending;
		}

		/** Acknowledged events the server retained but does not count. */
		public int unresolved()
		{
			return unresolved;
		}

		@Override
		public String toString()
		{
			return "Status{outcome=" + outcome + ", pending=" + pending + ", unresolved=" + unresolved + "}";
		}
	}

	/** Receives every pass's end, on {@code ui}. */
	public interface Listener
	{
		void onStatus(Status status);
	}

	private static final class Pass
	{
		final long deadlineMs;
		final SessionAuthorization authorization;
		final List<PartitionedOfferEvidence.Partition> partitions;
		/** The partitions still to take a batch from this pass, in turn. */
		final ArrayDeque<PartitionedOfferEvidence.Partition> turns;
		/** The partition whose batch is being read or is in flight, with its lease. */
		PartitionedOfferEvidence.Partition partition;
		OfferObservationOutbox.DeliveryLease lease;
		int batches;
		boolean resolvedAny;
		boolean acceptedChanges;
		/** Another process holds a partition's lease; its queue waits for a later pass. */
		boolean busy;
		/** The first partition that stopped early, and why; the pass ends with it. */
		Outcome held;

		Pass(long deadlineMs, SessionAuthorization authorization, List<PartitionedOfferEvidence.Partition> partitions,
			String after)
		{
			this.deadlineMs = deadlineMs;
			this.authorization = authorization;
			this.partitions = partitions;
			int first = 0;
			while (after != null && first < partitions.size() && partitions.get(first).characterId.compareTo(after) <= 0)
			{
				first++;
			}
			turns = new ArrayDeque<>(partitions.size());
			for (int i = 0; i < partitions.size(); i++)
			{
				turns.add(partitions.get((first + i) % partitions.size()));
			}
		}

		void hold(Outcome outcome)
		{
			if (held == null)
			{
				held = outcome;
			}
		}
	}

	private final FlipApiClient api;
	private final Gson gson;
	private final PluginSession session;
	private final Filepath root;
	private final Executor work;
	private final Scheduler scheduler;
	private final Executor ui;
	private final Clock clock;
	private final Random random;
	private final Limits limits;
	private final Listener listener;
	private final OfferObservationOutbox outbox;

	private volatile boolean shutDown;
	// Confined to `work`.
	private Pass pass;
	/** A pass was asked for while one ran; it starts when that one ends, under whatever is connected then. */
	private boolean again;
	/** Bumped for every request and when one is abandoned; a reply for an older one is dropped. */
	private long flight;
	private Scheduler.Cancellable timeout;
	private Scheduler.Cancellable cadence;
	private long cadenceGeneration;
	private boolean started;
	private String rateLimitedIdentity;
	private long notBeforeMs;
	private int retryAttempts;
	/** The one waiting retry; a callback of any other, superseded or cancelled, does nothing. */
	private WaitingRetry retry;
	/** The Character ID of the partition this deliverer last sent a batch for; the next pass starts after it. */
	private String lastServed;

	/**
	 * @param root      the authenticated evidence root the Offer Tracker records under
	 * @param work      one background thread of this deliverer's own
	 * @param scheduler fires the cadence and request timeouts
	 * @param ui        the Sidebar's thread
	 */
	public EvidenceDelivery(FlipApiClient api, Gson gson, PluginSession session, Filepath root, Executor work, Scheduler scheduler,
		Executor ui, Clock clock, Limits limits, Listener listener)
	{
		this(api, gson, session, root, work, scheduler, ui, clock, limits, listener, ThreadLocalRandom.current());
	}

	/** Accepts a random source so the ordinary wait can be controlled alongside time. */
	public EvidenceDelivery(FlipApiClient api, Gson gson, PluginSession session, Filepath root, Executor work, Scheduler scheduler,
		Executor ui, Clock clock, Limits limits, Listener listener, Random random)
	{
		this.api = api;
		this.gson = gson;
		this.session = session;
		this.root = root;
		this.outbox = new OfferObservationOutbox(gson);
		this.work = work;
		this.scheduler = scheduler;
		this.ui = ui;
		this.clock = clock;
		this.random = random;
		this.limits = limits;
		this.listener = listener;
	}

	/** Checks queued evidence now, then after each batching wait, in the game or not. */
	public void start()
	{
		hop(() -> {
			if (started || shutDown) return;
			started = true;
			if (pass == null)
			{
				if (retry == null) startPass();
				else scheduleCadence();
			}
		});
	}

	/** Starts a bounded pass now, or once the running one ends. Returns at once. */
	public void deliver()
	{
		hop(() -> {
			retryAttempts = 0;
			cancelRetry();
			startPass();
		});
	}

	/** Stops the cadence and drops any reply still in flight. Queued events stay queued. */
	public void shutdown()
	{
		shutDown = true;
		hop(() -> {
			cancelRetry();
			cancelCadence();
			if (pass != null)
			{
				flight++;
				end(Outcome.SHUT_DOWN);
			}
		});
	}

	// -- on `work` ------------------------------------------------------------

	private void scheduleCadence()
	{
		if (shutDown || !started)
		{
			return;
		}
		cancelCadence();
		long generation = cadenceGeneration;
		long delay = CADENCE_MS + random.nextInt(30_001);
		SessionAuthorization authorization = session.authorization();
		if (authorization != null && identity(authorization).equals(rateLimitedIdentity))
		{
			delay = Math.max(delay, notBeforeMs - clock.millis());
		}
		cadence = scheduler.schedule(() -> hop(() -> {
			if (shutDown || generation != cadenceGeneration) return;
			cadence = null;
			// A long Retry-After can outlive the ordinary wait. Only its retry may spend the retry budget.
			if (retry != null) return;
			retryAttempts = 0;
			startPass();
		}), Duration.ofMillis(delay));
	}

	private void cancelCadence()
	{
		cadenceGeneration++;
		if (cadence != null)
		{
			cadence.cancel();
			cadence = null;
		}
	}

	private void startPass()
	{
		if (shutDown)
		{
			return;
		}
		if (pass != null)
		{
			again = true;
			return;
		}
		cancelCadence();
		cancelRetry();
		SessionAuthorization authorization = session.authorization();
		if (authorization == null)
		{
			publish(new Status(Outcome.NOT_CONNECTED, null, 0, 0, false));
			scheduleCadence();
			return;
		}
		List<PartitionedOfferEvidence.Partition> partitions;
		try
		{
			partitions = PartitionedOfferEvidence.selectAll(gson, root, authorization.origin().toString(),
				authorization.identity().userId());
		}
		catch (IOException | IllegalArgumentException e)
		{
			log.warn("Offer evidence partitions are unreadable; they stay queued: {}", e.getClass().getSimpleName());
			pass = new Pass(clock.millis() + PASS_BUDGET_MS, authorization, List.of(), null);
			end(Outcome.STORAGE_FAILED);
			return;
		}
		pass = new Pass(clock.millis() + PASS_BUDGET_MS, authorization, partitions, lastServed);
		sendNext();
	}

	/** Takes the next batch in turn, or ends the pass once no partition has one to send. */
	private void sendNext()
	{
		if (!session.isCurrent(pass.authorization))
		{
			end(Outcome.STALE);
			return;
		}
		if (rateLimited())
		{
			end(Outcome.RATE_LIMITED);
			return;
		}
		for (PartitionedOfferEvidence.Partition partition; (partition = pass.turns.poll()) != null; )
		{
			Filepath directory = partition.outbox.getParent();
			try
			{
				pass.lease = OfferObservationOutbox.tryDeliveryLease(directory);
			}
			catch (IOException e)
			{
				log.warn("Offer evidence delivery lease is unavailable; the queue stays: {}", e.getClass().getSimpleName());
				pass.hold(Outcome.STORAGE_FAILED);
				continue;
			}
			if (pass.lease == null)
			{
				pass.busy = true;
				continue;
			}
			pass.partition = partition;
			List<OfferObservationOutbox.PendingEvent> pending;
			try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(directory))
			{
				pending = outbox.readAll(partition.outbox);
				for (OfferObservationOutbox.PendingEvent event : pending)
				{
					if (!partition.owns(event))
					{
						throw new IOException("queued Offer evidence has a different partition stamp");
					}
				}
				if (!pending.isEmpty())
				{
					partition.coverSequences(pending);
				}
			}
			catch (IOException e)
			{
				log.warn("Offer evidence queue is unreadable; it stays queued: {}", e.getClass().getSimpleName());
				releaseLease();
				pass.hold(Outcome.STORAGE_FAILED);
				continue;
			}
			if (pending.isEmpty())
			{
				releaseLease();
				continue;
			}
			long now = clock.millis();
			if (pass.batches >= MAX_BATCHES_PER_PASS || now >= pass.deadlineMs)
			{
				end(pass.held != null ? pass.held : Outcome.MORE_PENDING);
				return;
			}
			EvidenceBatch built = EvidenceBatch.build(gson, pending, limits, UUID.randomUUID().toString(), now);
			if (!built.oversizedHead())
			{
				send(built);
				return;
			}
			if (deadLetterOversized(built))
			{
				// The rest of this queue moves on without spending a batch.
				pass.turns.addFirst(partition);
			}
			else
			{
				pass.hold(Outcome.STORAGE_FAILED);
			}
			releaseLease();
		}
		end(pass.held != null ? pass.held : pass.busy ? Outcome.MORE_PENDING
			: pass.resolvedAny ? Outcome.DELIVERED : Outcome.IDLE);
	}

	private boolean deadLetterOversized(EvidenceBatch built)
	{
		OfferObservationOutbox.PendingEvent head = built.events().get(0);
		String reason = "oversized: encoded alone as " + built.bytes() + " bytes, over the " + limits.maxBytes
			+ "-byte batch limit";
		try
		{
			outbox.appendDeadLetters(pass.partition.deadLetter,
				List.of(new OfferObservationOutbox.DeadLetter(head, reason, clock.millis())));
			outbox.remove(pass.partition.outbox, Set.of(head.observation.eventId));
		}
		catch (IOException e)
		{
			log.warn("Failed to dead-letter oversized Offer observation; it stays queued: {}", e.getClass().getSimpleName());
			return false;
		}
		pass.resolvedAny = true;
		log.warn("Oversized Offer observation was dead-lettered");
		return true;
	}

	private void send(EvidenceBatch built)
	{
		pass.batches++;
		// Set before the request so any outcome rotates the next pass past this partition: a Character whose
		// batch keeps failing must not hold every other Character's evidence behind it.
		lastServed = pass.partition.characterId;
		long sent = ++flight;
		long wait = Math.max(1, Math.min(REQUEST_TIMEOUT_MS, pass.deadlineMs - clock.millis()));
		timeout = scheduler.schedule(() -> hop(() -> timedOut(sent)), Duration.ofMillis(wait));
		api.pushOfferObservations(pass.authorization.credential(), pass.partition.characterId, built.batch(),
			new FlipApiClient.PushOfferObservationsCallback()
			{
				@Override
				public void onSuccess(OfferObservation.BatchResponse response)
				{
					hop(() -> answered(sent, built, response));
				}

				@Override
				public void onFailure(IOException e)
				{
					hop(() -> failed(sent, e));
				}
			});
	}

	private void answered(long sent, EvidenceBatch built, OfferObservation.BatchResponse response)
	{
		if (sent != flight || pass == null)
		{
			return;
		}
		cancelTimeout();
		if (!session.isCurrent(pass.authorization))
		{
			end(Outcome.STALE);
			return;
		}
		PartitionedOfferEvidence.Partition served = pass.partition;
		Outcome stop = apply(built, response);
		releaseLease();
		if (stop == null)
		{
			pass.turns.addLast(served);
		}
		else
		{
			pass.hold(stop);
		}
		sendNext();
	}

	/** Applies a committed acknowledgement; null when every sent event was resolved and the pass may go on. */
	private Outcome apply(EvidenceBatch built, OfferObservation.BatchResponse response)
	{
		long now = clock.millis();
		Map<String, OfferObservationOutbox.PendingEvent> sent = new HashMap<>();
		for (OfferObservationOutbox.PendingEvent event : built.events())
		{
			sent.put(event.observation.eventId, event);
		}
		Map<String, String> unresolved = new HashMap<>();
		for (OfferObservation.UnresolvedEvent event : response.unresolvedEvents)
		{
			unresolved.put(event.eventId, event.reason);
		}
		Set<String> remove = new HashSet<>();
		List<OfferObservationOutbox.UnresolvedRecord> keep = new ArrayList<>();
		List<String> keepIds = new ArrayList<>();
		for (String eventId : response.acknowledgedEventIds)
		{
			OfferObservationOutbox.PendingEvent event = sent.get(eventId);
			if (event == null)
			{
				continue;
			}
			String reason = unresolved.get(eventId);
			if (reason == null)
			{
				remove.add(eventId);
				pass.acceptedChanges = true;
				continue;
			}
			keep.add(new OfferObservationOutbox.UnresolvedRecord(event, reason, now));
			keepIds.add(eventId);
		}
		List<OfferObservationOutbox.DeadLetter> letters = new ArrayList<>();
		for (OfferObservation.RejectedEvent rejected : response.rejectedEvents)
		{
			OfferObservationOutbox.PendingEvent event = sent.get(rejected.eventId);
			if (event == null)
			{
				continue;
			}
			letters.add(new OfferObservationOutbox.DeadLetter(event, rejected.reason, now));
		}
		// A failed outcome write keeps its events queued; a retry adds only outcomes
		// absent from the durable file before removing acknowledged IDs.
		boolean storageFailed = false;
		if (!keep.isEmpty())
		{
			try
			{
				outbox.appendUnresolved(pass.partition.unresolved, keep);
				remove.addAll(keepIds);
			}
			catch (IOException e)
			{
				log.warn("Failed to keep unresolved Offer observations; they stay queued: {}", e.getClass().getSimpleName());
				storageFailed = true;
			}
		}
		if (!letters.isEmpty())
		{
			try
			{
				outbox.appendDeadLetters(pass.partition.deadLetter, letters);
				for (OfferObservationOutbox.DeadLetter letter : letters)
				{
					remove.add(letter.event.observation.eventId);
				}
				log.warn("Offer evidence permanently rejected and dead-lettered");
			}
			catch (IOException e)
			{
				log.warn("Failed to dead-letter rejected Offer observations; they stay queued: {}",
					e.getClass().getSimpleName());
				storageFailed = true;
			}
		}
		try
		{
			outbox.remove(pass.partition.outbox, remove);
		}
		catch (IOException e)
		{
			log.warn("Failed to remove acknowledged Offer observations; they stay queued: {}", e.getClass().getSimpleName());
			return Outcome.STORAGE_FAILED;
		}
		pass.resolvedAny |= !remove.isEmpty();
		if (storageFailed)
		{
			return Outcome.STORAGE_FAILED;
		}
		return remove.size() == sent.size() ? null : Outcome.PARTIAL;
	}

	private void failed(long sent, IOException failure)
	{
		if (sent != flight || pass == null)
		{
			return;
		}
		cancelTimeout();
		Outcome outcome = Outcome.RETRY;
		if (failure instanceof TransportException)
		{
			TransportException transport = (TransportException) failure;
			switch (transport.kind())
			{
				case AUTHENTICATION:
					session.reportUnauthorized(pass.authorization);
					outcome = Outcome.UNAUTHORIZED;
					break;
				case SCOPE:
					session.reportForbidden(pass.authorization);
					outcome = Outcome.FORBIDDEN;
					break;
				case RATE_LIMITED:
					long seconds = transport.retryAfterSeconds() >= 0
						? transport.retryAfterSeconds() : DEFAULT_RETRY_AFTER_SECONDS;
					rateLimitedIdentity = identity(pass.authorization);
					notBeforeMs = clock.millis() + seconds * 1000;
					outcome = Outcome.RATE_LIMITED;
					break;
				case NOT_FOUND:
				case CONFLICT:
				case REQUEST_REFUSED:
				case MALFORMED_RESPONSE:
					// About this partition's Character or batch alone: the others go on.
					log.info("Offer observation batch kept queued for its Character: error={}", transport.kind());
					releaseLease();
					pass.hold(Outcome.RETRY);
					sendNext();
					return;
				default:
					break;
			}
		}
		log.info("Offer observation batch kept queued: outcome={}, error={}", outcome, TransportException.category(failure));
		end(outcome);
	}

	private void timedOut(long sent)
	{
		if (sent != flight || pass == null)
		{
			return;
		}
		timeout = null;
		flight++;
		end(Outcome.TIMED_OUT);
	}

	private boolean rateLimited()
	{
		return identity(pass.authorization).equals(rateLimitedIdentity) && clock.millis() < notBeforeMs;
	}

	private void end(Outcome outcome)
	{
		Pass ended = pass;
		releaseLease();
		pass = null;
		cancelTimeout();
		SessionAuthorization owner = null;
		int pending = 0;
		int unresolved = 0;
		if (outcome != Outcome.STALE && session.isCurrent(ended.authorization))
		{
			owner = ended.authorization;
			for (PartitionedOfferEvidence.Partition partition : ended.partitions)
			{
				try
				{
					pending += outbox.readAll(partition.outbox).size();
					unresolved += outbox.unresolvedEventIds(partition.unresolved).size();
				}
				catch (IOException e)
				{
					log.warn("Failed to count queued Offer evidence: {}", e.getClass().getSimpleName());
				}
			}
		}
		publish(new Status(outcome, owner, pending, unresolved, ended.acceptedChanges));
		scheduleCadence();
		if (!shutDown && owner != null && retryable(outcome) && retryAttempts < RETRY_DELAYS_MS.length)
		{
			scheduleRetry(outcome, owner);
		}
		else if (outcome == Outcome.DELIVERED || outcome == Outcome.IDLE)
		{
			retryAttempts = 0;
		}
		if (again)
		{
			again = false;
			hop(this::startPass);
		}
	}

	private void releaseLease()
	{
		if (pass == null || pass.lease == null)
		{
			return;
		}
		try
		{
			pass.lease.close();
		}
		catch (IOException e)
		{
			log.warn("Failed to release Offer delivery lease: {}", e.getClass().getSimpleName());
		}
		pass.lease = null;
		pass.partition = null;
	}

	/** A pass that left evidence queued for a reason a later attempt can clear. */
	private static boolean retryable(Outcome outcome)
	{
		return outcome == Outcome.RETRY || outcome == Outcome.TIMED_OUT || outcome == Outcome.PARTIAL
			|| outcome == Outcome.RATE_LIMITED;
	}

	/** Starts another pass for {@code owner} after the next back-off, unless its session ends first. */
	private void scheduleRetry(Outcome outcome, SessionAuthorization owner)
	{
		long delay = outcome == Outcome.RATE_LIMITED
			? Math.max(MIN_RATE_LIMITED_RETRY_MS, notBeforeMs - clock.millis())
			: RETRY_DELAYS_MS[retryAttempts];
		retryAttempts++;
		cancelRetry();
		WaitingRetry waiting = new WaitingRetry();
		waiting.timer = scheduler.schedule(() -> hop(() -> {
			// A cancel can lose the race with its timer; only the retry still waiting may run or clear.
			if (shutDown || retry != waiting) return;
			retry = null;
			if (session.isCurrent(owner))
			{
				startPass();
			}
			else
			{
				scheduleCadence();
			}
		}), Duration.ofMillis(delay));
		retry = waiting;
	}

	private void cancelRetry()
	{
		if (retry != null)
		{
			retry.timer.cancel();
			retry = null;
		}
	}

	/** One scheduled retry; its identity, not its timer, decides whether a callback still owns the wait. */
	private static final class WaitingRetry
	{
		Scheduler.Cancellable timer;
	}

	private void cancelTimeout()
	{
		if (timeout != null)
		{
			timeout.cancel();
			timeout = null;
		}
	}

	private void publish(Status status)
	{
		try
		{
			ui.execute(() -> listener.onStatus(status));
		}
		catch (RejectedExecutionException e)
		{
			// Nothing is listening once the Sidebar is gone.
		}
	}

	private static String identity(SessionAuthorization authorization)
	{
		return authorization.origin() + "\n" + authorization.identity().userId() + "\n"
			+ authorization.identity().deviceId();
	}

	/** Runs {@code task} on {@code work}; a task that throws ends its pass instead of leaving it running. */
	private void hop(Runnable task)
	{
		try
		{
			work.execute(() -> {
				try
				{
					task.run();
				}
				catch (RuntimeException e)
				{
					log.warn("Offer evidence delivery failed; events stay queued: {}", e.getClass().getSimpleName());
					if (pass != null)
					{
						flight++;
						end(Outcome.RETRY);
					}
				}
			});
		}
		catch (RejectedExecutionException e)
		{
			// The plugin is stopping; nothing queued is lost.
		}
	}
}
