package com.qualityflippingalgorithm.offers;

import com.qualityflippingalgorithm.auth.Scheduler;

/**
 * Reads the server's Slot occupancy ({@code GET .../slots}) for login
 * reconciliation. The network read never runs on the client thread; every
 * answer comes back on it.
 */
public interface SlotReader
{
	/**
	 * Starts reading the slots of exactly this origin, Account and Linked
	 * device. A failed attempt is reported and retried in the background
	 * until one succeeds or the read is cancelled; a success ends the read.
	 */
	Scheduler.Cancellable read(String origin, String userId, String deviceId, Listener listener);

	/** Answers on the client thread, never after the read is cancelled. */
	interface Listener
	{
		void onSlots(OfferObservation.SlotsResponse view);

		void onFailure();
	}
}
