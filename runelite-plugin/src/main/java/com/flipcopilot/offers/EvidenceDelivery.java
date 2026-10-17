package com.flipcopilot.offers;

import com.flipcopilot.api.DetectedCharacter;
import com.flipcopilot.api.FlipApiClient;
import com.flipcopilot.api.TransportException;
import com.flipcopilot.auth.PluginSession;
import com.flipcopilot.auth.Scheduler;
import com.flipcopilot.auth.SessionAuthorization;
import java.io.IOException;
import java.nio.file.Path;
import java.time.Clock;
import java.time.Duration;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Set;
import java.util.UUID;
import java.util.concurrent.Executor;
import java.util.concurrent.RejectedExecutionException;
import java.util.concurrent.TimeUnit;
import org.slf4j.Logger;
import org.slf4j.LoggerFactory;

/**
 * Drains each partition's recorded Offer evidence to {@code POST
 * /api/offer-observations} under that partition's own Linked device. The
 * partition is chosen from the live credential's Account and Linked device
 * alone, and a partition recorded under another Account or device is never
 * read, sent, removed or dead-lettered: it stays paused and intact until
 * its own device is connected again. Each batch goes to the Character the
 * partition was recorded for, and only while detection names that Character
 * for this window's login: while another Character, or none yet, is
 * detected, the partition waits ({@link Outcome#CHARACTER_WAIT}) rather than
 * reaching the logged-in Character's Portfolio. Game logout clears the
 * detected Character, so a queue waits through a logout until that
 * Character's next detected login.
 *
 * <b>Passes.</b> {@link #deliver()} starts one pass, or one more after the
 * pass that is running (which may belong to an Account no longer connected):
 * at most {@link #MAX_BATCHES_PER_PASS} batches within {@link
 * #PASS_BUDGET_MS}, each bounded by {@link Limits} and by {@link
 * #REQUEST_TIMEOUT_MS}. {@link #start()} runs a pass on every UTC
 * five-minute boundary. The Offer Tracker also starts one after a durable
 * completion, cancellation, collection or replacement, when an identity
 * connects, on game login and logout, and after reconciliation discovers
 * history. Posting and continuing partial fills do not start a pass, reset
 * retries or request another pass; they can join an allowed pass's normal
 * queued batch. Failures retry at most three times after 2, 5 and 15 seconds
 * (429 honors Retry-After), retaining the five-minute cadence. A pass stops
 * at the first batch that is not completely resolved.
 *
 * <b>At least once.</b> Delivery never edits a queued event: a batch is a
 * projection of the queue ({@link EvidenceBatch}), and a retry or a new cut
 * sends the same event IDs, Parents, sequences and timestamps. Only the IDs
 * a committed acknowledgement names leave the queue. An unresolved event is
 * acknowledged: a local record is kept for display first, labelled retained
 * but not counted, and is never read back into Offer state. A permanent
 * rejection is written in full to the partition's dead letter first; when
 * either write fails, the event stays queued. A head event too large to send
 * alone is dead-lettered with an audit reason and the rest keep moving.
 *
 * <b>Failures.</b> 401 goes to {@link PluginSession#reportUnauthorized}, which
 * renews the connection silently; the pass ends with every event queued, and
 * the next pass that finds this window's detected Character to be the one
 * the partition was recorded for (passes start at each boundary and at game
 * logout, but a logout pass waits) sends the same events under the verified
 * successor. 403 goes to
 * {@link PluginSession#reportForbidden} (paused), 429
 * waits out {@code Retry-After}. A 5xx, network failure, timeout, refused or
 * malformed response, shutdown or session change keeps every event queued.
 * A reply applies only while the session that sent it is still current, so
 * an acknowledgement for Account A never touches anything once Account B is
 * bound; a reply after a timeout or shutdown is dropped, and the next pass
 * resends the same events for the server to acknowledge again.
 *
 * <b>Threads.</b> Every state change runs on {@code work}, one background
 * thread. Public methods only hop onto it, so the client thread never
 * waits on the network or the disk here. Queue reads and rewrites hold
 * {@link OfferObservationOutbox#LOCK}, which the recorder also holds across
 * an append and its sequence checkpoint, so an event appended while a batch
 * is in flight is neither lost nor sent twice in one pass. The unresolved and
 * dead-letter files are the deliverer's alone: an acknowledgement writes each
 * as one list, outside the lock, and only the removal of resolved IDs takes it,
 * so a large rejected batch never stalls the client thread's next append.
 * Statuses go out on {@code ui}.
 */
public final class EvidenceDelivery
{
	private static final Logger log = LoggerFactory.getLogger(EvidenceDelivery.class);

	/** One pass on every UTC boundary of this length, the Offer Tracker's cadence. */
	public static final long CADENCE_MS = TimeUnit.MINUTES.toMillis(5);
	/** A pass starts no batch after this long, and a request in flight is abandoned by then. */
	public static final long PASS_BUDGET_MS = 20_000;
	/** A request with no answer by then is treated as lost; its events stay queued. */
	public static final long REQUEST_TIMEOUT_MS = 15_000;

	/**
	 * Delays before each retry of a pass that left evidence queued; its length
	 * bounds the retries between two cadence passes. A rate-limited pass waits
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
		/** A different or unresolved Character is logged in; this partition waits. */
		CHARACTER_WAIT,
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

	/** One pass's end, for the Sidebar. Counts are for {@link #authorization()}'s partition only. */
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

		/** Events still queued in the partition. */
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
		final DetectedCharacter character;
		PartitionedOfferEvidence.Partition partition;
		int batches;
		boolean resolvedAny;
		boolean acceptedChanges;

		Pass(long deadlineMs, SessionAuthorization authorization, DetectedCharacter character)
		{
			this.deadlineMs = deadlineMs;
			this.authorization = authorization;
			this.character = character;
		}
	}

	private final FlipApiClient api;
	private final PluginSession session;
	private final Path root;
	private final Executor work;
	private final Scheduler scheduler;
	private final Executor ui;
	private final Clock clock;
	private final Limits limits;
	private final Listener listener;
	private final OfferObservationOutbox outbox = new OfferObservationOutbox();

	private volatile boolean shutDown;
	// Confined to `work`.
	private Pass pass;
	/** A pass was asked for while one ran; it starts when that one ends, under whatever is connected then. */
	private boolean again;
	/** Bumped for every request and when one is abandoned; a reply for an older one is dropped. */
	private long flight;
	private Scheduler.Cancellable timeout;
	private Scheduler.Cancellable cadence;
	private String rateLimitedIdentity;
	private long notBeforeMs;
	private int retryAttempts;
	private Scheduler.Cancellable retry;

	/**
	 * @param root      the authenticated evidence root the Offer Tracker records under
	 * @param work      one background thread of this deliverer's own
	 * @param scheduler fires the cadence and request timeouts
	 * @param ui        the Sidebar's thread
	 */
	public EvidenceDelivery(FlipApiClient api, PluginSession session, Path root, Executor work, Scheduler scheduler,
		Executor ui, Clock clock, Limits limits, Listener listener)
	{
		this.api = api;
		this.session = session;
		this.root = root;
		this.work = work;
		this.scheduler = scheduler;
		this.ui = ui;
		this.clock = clock;
		this.limits = limits;
		this.listener = listener;
	}

	/** Starts the cadence: one pass on every UTC five-minute boundary, in the game or not. */
	public void start()
	{
		hop(this::scheduleCadence);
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
			if (cadence != null)
			{
				cadence.cancel();
				cadence = null;
			}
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
		if (shutDown || cadence != null)
		{
			return;
		}
		long delay = CADENCE_MS - Math.floorMod(clock.millis(), CADENCE_MS);
		cadence = scheduler.schedule(() -> hop(() -> {
			cadence = null;
			retryAttempts = 0;
			cancelRetry();
			startPass();
			scheduleCadence();
		}), Duration.ofMillis(delay));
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
		cancelRetry();
		SessionAuthorization authorization = session.authorization();
		if (authorization == null)
		{
			publish(new Status(Outcome.NOT_CONNECTED, null, 0, 0, false));
			return;
		}
		pass = new Pass(clock.millis() + PASS_BUDGET_MS, authorization, api.detectedCharacter());
		try
		{
			pass.partition = PartitionedOfferEvidence.select(root, authorization.origin().toString(),
				authorization.identity().userId(), authorization.identity().deviceId());
		}
		catch (IOException | IllegalArgumentException e)
		{
			log.warn("Offer evidence partition is unreadable; it stays queued: {}", e.toString());
			end(Outcome.STORAGE_FAILED);
			return;
		}
		if (pass.partition == null)
		{
			end(Outcome.IDLE);
			return;
		}
		if (pass.character == null || !pass.partition.belongsTo(pass.character.recordingKey()))
		{
			end(Outcome.CHARACTER_WAIT);
			return;
		}
		sendNext();
	}

	private void sendNext()
	{
		if (!current())
		{
			end(Outcome.STALE);
			return;
		}
		if (pass.partition == null)
		{
			end(Outcome.IDLE);
			return;
		}
		if (rateLimited())
		{
			end(Outcome.RATE_LIMITED);
			return;
		}
		for (;;)
		{
			List<OfferObservationOutbox.PendingEvent> pending;
			synchronized (OfferObservationOutbox.LOCK)
			{
				try
				{
					pending = outbox.readAll(pass.partition.outbox);
					for (OfferObservationOutbox.PendingEvent event : pending)
					{
						if (!pass.partition.owns(event))
						{
							throw new IOException("queued Offer evidence has a different partition stamp");
						}
					}
					if (!pending.isEmpty())
					{
						pass.partition.coverSequences(pending);
					}
				}
				catch (IOException e)
				{
					log.warn("Offer evidence queue is unreadable; it stays queued: {}", e.toString());
					end(Outcome.STORAGE_FAILED);
					return;
				}
			}
			if (pending.isEmpty())
			{
				end(pass.resolvedAny ? Outcome.DELIVERED : Outcome.IDLE);
				return;
			}
			long now = clock.millis();
			if (pass.batches >= MAX_BATCHES_PER_PASS || now >= pass.deadlineMs)
			{
				end(Outcome.MORE_PENDING);
				return;
			}
			EvidenceBatch built = EvidenceBatch.build(pending, limits, UUID.randomUUID().toString(), now);
			if (!built.oversizedHead())
			{
				send(built);
				return;
			}
			if (!deadLetterOversized(built))
			{
				end(Outcome.STORAGE_FAILED);
				return;
			}
		}
	}

	/** A reply or a next batch applies only while the pass's session and Character are still this window's. */
	private boolean current()
	{
		return session.isCurrent(pass.authorization) && pass.character.equals(api.detectedCharacter());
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
			log.warn("Failed to dead-letter oversized Offer observation {}; it stays queued: {}",
				head.observation.eventId, e.toString());
			return false;
		}
		pass.resolvedAny = true;
		log.warn("Offer observation {} was dead-lettered: {}", head.observation.eventId, reason);
		return true;
	}

	private void send(EvidenceBatch built)
	{
		pass.batches++;
		long sent = ++flight;
		long wait = Math.max(1, Math.min(REQUEST_TIMEOUT_MS, pass.deadlineMs - clock.millis()));
		timeout = scheduler.schedule(() -> hop(() -> timedOut(sent)), Duration.ofMillis(wait));
		api.pushOfferObservations(pass.authorization.credential(), pass.character, built.batch(),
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
		if (!current())
		{
			end(Outcome.STALE);
			return;
		}
		Outcome stop = apply(built, response);
		if (stop != null)
		{
			end(stop);
			return;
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
		List<OfferObservation.RejectedEvent> letterEvents = new ArrayList<>();
		for (OfferObservation.RejectedEvent rejected : response.rejectedEvents)
		{
			OfferObservationOutbox.PendingEvent event = sent.get(rejected.eventId);
			if (event == null)
			{
				continue;
			}
			letters.add(new OfferObservationOutbox.DeadLetter(event, rejected.reason, now));
			letterEvents.add(rejected);
		}
		// The unresolved and dead-letter files are written by this thread alone, so
		// their fsyncs run outside LOCK; the recorder never waits on them. Only the
		// removal below takes it. A failed list write keeps all of that list's events.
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
				log.warn("Failed to keep {} unresolved Offer observations; they stay queued: {}", keep.size(),
					e.toString());
				storageFailed = true;
			}
		}
		if (!letters.isEmpty())
		{
			try
			{
				outbox.appendDeadLetters(pass.partition.deadLetter, letters);
				for (OfferObservation.RejectedEvent rejected : letterEvents)
				{
					remove.add(rejected.eventId);
					log.warn("Offer observation {} was permanently rejected: {}", rejected.eventId, rejected.reason);
				}
			}
			catch (IOException e)
			{
				log.warn("Failed to dead-letter {} rejected Offer observations; they stay queued: {}",
					letters.size(), e.toString());
				storageFailed = true;
			}
		}
		try
		{
			outbox.remove(pass.partition.outbox, remove);
		}
		catch (IOException e)
		{
			log.warn("Failed to remove acknowledged Offer observations; they stay queued: {}", e.toString());
			return Outcome.STORAGE_FAILED;
		}
		pass.resolvedAny |= !remove.isEmpty();
		log.info("Offer observation batch: sent={}, offers={}, bytes={}, removed={}, unresolved={}, rejected={}",
			built.events().size(), built.batch().offers.size(), built.bytes(), remove.size(), unresolved.size(),
			response.rejectedEvents.size());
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
				default:
					break;
			}
		}
		log.info("Offer observation batch kept queued: outcome={}, error={}", outcome, failure.toString());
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
		pass = null;
		cancelTimeout();
		SessionAuthorization owner = null;
		int pending = 0;
		int unresolved = 0;
		if (outcome != Outcome.STALE && session.isCurrent(ended.authorization))
		{
			owner = ended.authorization;
			if (ended.partition != null)
			{
				try
				{
					pending = outbox.readAll(ended.partition.outbox).size();
					unresolved = outbox.unresolvedEventIds(ended.partition.unresolved).size();
				}
				catch (IOException e)
				{
					log.warn("Failed to count queued Offer evidence: {}", e.toString());
				}
			}
		}
		publish(new Status(outcome, owner, pending, unresolved, ended.acceptedChanges));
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
		retry = scheduler.schedule(() -> hop(() -> {
			retry = null;
			if (session.isCurrent(owner))
			{
				startPass();
			}
		}), Duration.ofMillis(delay));
	}

	private void cancelRetry()
	{
		if (retry != null)
		{
			retry.cancel();
			retry = null;
		}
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
					log.warn("Offer evidence delivery failed; events stay queued: {}", e.toString());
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
