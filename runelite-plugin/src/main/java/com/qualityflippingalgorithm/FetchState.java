package com.qualityflippingalgorithm;

import javax.annotation.Nullable;

/**
 * One background fetch's lifecycle: idle, in flight (with at most one rerun
 * queued), or held back until a time.
 *
 * <b>Flights.</b> {@link #begin} claims the flight and hands out a
 * {@link Ticket} only when nothing is in flight and no backoff holds, so a
 * second send can never replace a live flight or slip past a hold; a reply settles
 * the flight only with the ticket of the flight still out, so each reply
 * settles at most once and a reply sent before a {@link #reset} (the owner's
 * epoch) settles nothing. {@link #stale} tells a scheduled retry whether a
 * reset has happened since its send.
 *
 * <b>Reruns.</b> A {@link #request} while a flight is out queues one rerun,
 * however many arrive, because the answer in flight may predate what asked.
 * The owner takes it after the flight settles; a new flight drops it.
 *
 * <b>Backoff.</b> {@link #fail} holds requests back until a time and marks the
 * fetch failed until {@link #succeed}; {@link #hold} holds back without the
 * mark (an answer that stands until a reset holds until {@link Long#MAX_VALUE}).
 * A held request queues nothing: the owner asks again once it may.
 *
 * <b>Threads.</b> Not thread-safe: the owner guards it with its own lock, the
 * one that also guards what the reply applies to.
 */
final class FetchState
{
	/** One send; compared by identity, so it never matches another fetch's or a later flight. */
	static final class Ticket
	{
		private final long epoch;

		private Ticket(long epoch)
		{
			this.epoch = epoch;
		}
	}

	private long epoch;
	@Nullable
	private Ticket flight;
	private boolean rerun;
	private long notBeforeMs;
	private boolean failed;

	/** True when a send may go out at {@code nowMs}; while one is in flight, queues one rerun instead. */
	boolean request(long nowMs)
	{
		if (flight != null)
		{
			rerun = true;
			return false;
		}
		return nowMs >= notBeforeMs;
	}

	/** True when nothing is in flight and no backoff holds at {@code nowMs}. Queues nothing. */
	boolean ready(long nowMs)
	{
		return flight == null && nowMs >= notBeforeMs;
	}

	long retryAtMs()
	{
		return notBeforeMs;
	}

	boolean inFlight()
	{
		return flight != null;
	}

	/**
	 * A send goes out at {@code nowMs}: in flight, and any queued rerun is this
	 * send. Null, changing nothing, while a flight is out or a backoff holds.
	 */
	@Nullable
	Ticket begin(long nowMs)
	{
		if (!ready(nowMs))
		{
			return null;
		}
		flight = new Ticket(epoch);
		rerun = false;
		return flight;
	}

	/** Ends the flight {@code ticket} names; false, changing nothing, when it is not the flight still out. */
	boolean settle(Ticket ticket)
	{
		if (ticket == null || ticket != flight)
		{
			return false;
		}
		flight = null;
		return true;
	}

	/** True when a reset has happened since {@code ticket} was sent. */
	boolean stale(Ticket ticket)
	{
		return ticket.epoch != epoch;
	}

	/** True once when a request arrived during the flight just settled. */
	boolean takeRerun()
	{
		boolean again = rerun;
		rerun = false;
		return again;
	}

	/** A transient failure: held back until {@code retryAtMs}, and failed until a success. */
	void fail(long retryAtMs)
	{
		notBeforeMs = retryAtMs;
		failed = true;
	}

	/** Held back until {@code untilMs}, without marking a failure. */
	void hold(long untilMs)
	{
		notBeforeMs = untilMs;
	}

	/** An answer applied: no backoff, no failure. */
	void succeed()
	{
		notBeforeMs = 0;
		failed = false;
	}

	/** A transient failure has not been followed by a success since the last reset. */
	boolean failed()
	{
		return failed;
	}

	/** A new epoch: idle, with no flight, rerun, backoff or failure; replies sent before now settle nothing. */
	void reset()
	{
		epoch++;
		flight = null;
		rerun = false;
		notBeforeMs = 0;
		failed = false;
	}
}
