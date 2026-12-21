package com.qualityflippingalgorithm.auth;

import java.time.Duration;
import java.util.concurrent.ScheduledExecutorService;
import java.util.concurrent.ScheduledFuture;
import java.util.concurrent.TimeUnit;

/**
 * Runs one task after a delay. The authorization deadline goes through this
 * seam so tests can fire it by hand instead of waiting two minutes.
 */
public interface Scheduler
{
	/** Schedules {@code task}; cancelling the returned handle before it runs prevents it. */
	Cancellable schedule(Runnable task, Duration delay);

	/** A handle on work that can still be called off. */
	interface Cancellable
	{
		void cancel();
	}

	static Scheduler of(ScheduledExecutorService executor)
	{
		return (task, delay) -> {
			ScheduledFuture<?> future = executor.schedule(task, delay.toMillis(), TimeUnit.MILLISECONDS);
			return () -> future.cancel(false);
		};
	}
}
