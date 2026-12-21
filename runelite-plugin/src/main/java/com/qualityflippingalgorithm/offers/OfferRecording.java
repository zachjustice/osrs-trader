package com.qualityflippingalgorithm.offers;

import com.qualityflippingalgorithm.api.DetectedCharacter;
import com.google.gson.Gson;
import java.io.IOException;
import java.util.Map;
import net.runelite.api.GameState;
import net.runelite.client.util.Filepath;

/**
 * One login's ordered work. Only the recording worker touches the partition
 * and reconciliation. Readers get an immutable holdings snapshot through
 * the current binding, so finishing retired work cannot publish into a new login.
 */
final class OfferRecording
{
	private final PartitionedOfferEvidence evidence;
	private final SlotReconciliation pass;
	private volatile Map<Integer, Long> holdings = Map.of();
	private boolean stopped;

	OfferRecording(Gson gson, Filepath root)
	{
		evidence = new PartitionedOfferEvidence(gson, root);
		pass = new SlotReconciliation(evidence);
	}

	boolean open(String[] partition, DetectedCharacter character) throws IOException
	{
		evidence.connected(partition[0], partition[1]);
		if (!evidence.login(character))
		{
			return false;
		}
		refreshHoldings();
		return true;
	}

	Long heldBuyPrice(int itemId)
	{
		return holdings.get(itemId);
	}

	Filepath outboxPath()
	{
		return evidence.outboxPath();
	}

	void stop()
	{
		stopped = true;
	}

	boolean stopped()
	{
		return stopped;
	}

	void gameChanged(GameState state)
	{
		if (state != GameState.LOADING) evidence.interruptPlacementChecks();
		if (state == GameState.HOPPING || state == GameState.LOADING) pass.clearGameSnapshots();
	}

	boolean slots(OfferObservation.SlotsResponse view, boolean loggedIn, long now) throws IOException
	{
		if (!loggedIn) pass.clearGameSnapshots();
		long before = evidence.recordedChanges();
		if (view == null)
		{
			pass.slotsReadFailed(now);
		}
		else
		{
			pass.slotsRead(view, now);
		}
		refreshHoldings();
		return before != evidence.recordedChanges();
	}

	/** Reconciliation prompts delivery for any discovery. Live partial fills wait for batching. */
	boolean observe(int slot, CapturedOffer offer, boolean adopted, long now) throws IOException
	{
		boolean live = evidence.reconciled(slot);
		long before = evidence.recordedChanges();
		if (!pass.complete())
		{
			pass.offer(slot, offer, now);
		}
		boolean discovered = before != evidence.recordedChanges();
		long prompt = evidence.promptDeliveryChanges();
		if (live)
		{
			evidence.observe(slot, offer, adopted, now);
		}
		if (before != evidence.recordedChanges()) refreshHoldings();
		return discovered || prompt != evidence.promptDeliveryChanges();
	}

	private void refreshHoldings()
	{
		holdings = Holdings.heldBuyPrices(evidence.fills());
	}
}
