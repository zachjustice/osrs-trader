package com.flipcopilot.offers;

import java.io.IOException;
import java.util.Arrays;
import java.util.Comparator;
import java.util.List;
import net.runelite.api.GrandExchangeOffer;
import net.runelite.api.GrandExchangeOfferState;

/**
 * One genuine game login's reconciliation of the eight slots against the
 * server's Slot occupancy, or one Connect's made while already in the game.
 * Client-thread-only.
 *
 * <p>It waits for two things. The game: a slot is initialized only by a live
 * offer callback while logged in, so the cleared array the client holds while
 * logging in, and the EMPTY placeholders it sends while loading or hopping,
 * are never read as empty slots. The server: {@code GET /api/slots}, read
 * off the client thread. With both, every slot is reconciled against the
 * game's latest state for it ({@link PartitionedOfferEvidence#reconcile}).
 *
 * <p>When the read fails, only slots whose game Offer continues one of this
 * device's own local Offers are reconciled. Adopting without the server's
 * view could adopt an Offer another device already adopted, and two adopted
 * Offers never pair, so adoption and departures in the other slots wait for
 * a retried read to succeed. Those slots record nothing meanwhile; the
 * snapshot taken then is cumulative, so no fill is lost. A locally continued
 * slot is not reconciled again, but a successful read still departs its other
 * listed occupants.
 */
final class SlotReconciliation
{
	static final int SLOTS = 8;

	/** Furthest progress first: fill, then spend, then a terminal state; the uuid only breaks exact ties. */
	private static final Comparator<OfferObservation.ParentOffer> FURTHEST = Comparator
		.<OfferObservation.ParentOffer>comparingInt(parent -> parent.qtyFilled)
		.thenComparingLong(parent -> parent.spent == null ? -1 : parent.spent)
		.thenComparing(parent -> terminal(parent.state))
		.thenComparing(parent -> parent.uuid, Comparator.reverseOrder());

	private final PartitionedOfferEvidence evidence;
	private final GrandExchangeOffer[] latest = new GrandExchangeOffer[SLOTS];
	private final boolean[] localContinuations = new boolean[SLOTS];
	private OfferObservation.SlotsResponse view;
	private boolean readFailed;

	SlotReconciliation(PartitionedOfferEvidence evidence)
	{
		this.evidence = evidence;
	}

	/** True once every slot is reconciled; live callbacks then go straight to the recorder. */
	boolean complete()
	{
		if (view == null)
		{
			return false;
		}
		for (int slot = 0; slot < SLOTS; slot++)
		{
			if (!evidence.reconciled(slot))
			{
				return false;
			}
		}
		return true;
	}

	/** A hop invalidates every pending game snapshot; the same server read remains usable. */
	void clearGameSnapshots()
	{
		Arrays.fill(latest, null);
	}

	/** A live callback, while logged in, for a slot not yet reconciled. */
	void offer(int slot, GrandExchangeOffer offer, long atMs) throws IOException
	{
		if (slot < 0 || slot >= SLOTS || offer == null)
		{
			return;
		}
		latest[slot] = new Snapshot(offer);
		run(atMs);
	}

	void slotsRead(OfferObservation.SlotsResponse read, long atMs) throws IOException
	{
		view = read;
		run(atMs);
	}

	void slotsReadFailed(long atMs) throws IOException
	{
		readFailed = true;
		run(atMs);
	}

	private void run(long atMs) throws IOException
	{
		for (GrandExchangeOffer slot : latest)
		{
			if (slot == null)
			{
				return;
			}
		}
		if (view == null && !readFailed)
		{
			return;
		}
		for (int slot = 0; slot < SLOTS; slot++)
		{
			if (!evidence.reconciled(slot))
			{
				boolean reconciled = evidence.reconcile(slot, latest[slot],
					view == null ? null : view.slots.get(slot).offers, atMs);
				if (reconciled && view == null)
				{
					localContinuations[slot] = true;
				}
			}
			else if (view != null && localContinuations[slot])
			{
				evidence.departListedExceptCurrent(slot, view.slots.get(slot).offers, atMs);
				localContinuations[slot] = false;
			}
		}
	}

	/**
	 * The candidate the game Offer in {@code slot} continues, or null: of the
	 * {@link #compatible} candidates, the one with the furthest progress.
	 */
	static OfferObservation.ParentOffer furthestCompatible(int slot, GrandExchangeOffer game,
		List<OfferObservation.ParentOffer> candidates)
	{
		return candidates.stream().filter(candidate -> compatible(slot, game, candidate))
			.max(FURTHEST).orElse(null);
	}

	/**
	 * Whether the game Offer in {@code slot} can be the same Offer as
	 * {@code candidate}, at login and for live callbacks alike: slot, item,
	 * side, typed price and total quantity match and the game's cumulative
	 * fill, spend and state do not regress it. A terminal outcome is final,
	 * so a terminal candidate continues only into its own state, fill and
	 * spend; any other outcome is another Offer.
	 */
	static boolean compatible(int slot, GrandExchangeOffer game, OfferObservation.ParentOffer candidate)
	{
		GrandExchangeOfferState state = game.getState();
		return candidate.slot != null && candidate.slot == slot && candidate.itemId == game.getItemId()
			&& candidate.buy == buy(state) && candidate.price == game.getPrice()
			&& candidate.qtyTotal == game.getTotalQuantity()
			&& game.getQuantitySold() >= candidate.qtyFilled
			&& (candidate.spent == null || game.getSpent() >= candidate.spent)
			&& (!terminal(candidate.state) || (state.name().equals(candidate.state)
				&& game.getQuantitySold() == candidate.qtyFilled
				&& (candidate.spent == null || game.getSpent() == candidate.spent)));
	}

	static boolean buy(GrandExchangeOfferState state)
	{
		return state == GrandExchangeOfferState.BUYING || state == GrandExchangeOfferState.BOUGHT
			|| state == GrandExchangeOfferState.CANCELLED_BUY;
	}

	private static boolean terminal(String state)
	{
		return "BOUGHT".equals(state) || "SOLD".equals(state)
			|| "CANCELLED_BUY".equals(state) || "CANCELLED_SELL".equals(state);
	}

	/** The values a live callback carried, read once on the client thread. */
	private static final class Snapshot implements GrandExchangeOffer
	{
		private final int quantitySold;
		private final int itemId;
		private final int totalQuantity;
		private final long price;
		private final long spent;
		private final GrandExchangeOfferState state;

		Snapshot(GrandExchangeOffer offer)
		{
			quantitySold = offer.getQuantitySold();
			itemId = offer.getItemId();
			totalQuantity = offer.getTotalQuantity();
			price = offer.getPrice();
			spent = offer.getSpent();
			state = offer.getState();
		}

		@Override
		public int getQuantitySold()
		{
			return quantitySold;
		}

		@Override
		public int getItemId()
		{
			return itemId;
		}

		@Override
		public int getTotalQuantity()
		{
			return totalQuantity;
		}

		@Override
		public long getPrice()
		{
			return price;
		}

		@Override
		public long getSpent()
		{
			return spent;
		}

		@Override
		public GrandExchangeOfferState getState()
		{
			return state;
		}
	}
}
