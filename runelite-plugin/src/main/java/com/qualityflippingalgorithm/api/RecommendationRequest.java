package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.ArrayList;
import java.util.Collection;
import java.util.List;
import java.util.TreeSet;
import javax.annotation.Nullable;

/**
 * The strict body of POST /api/recommendations (internal/tradelog/web/
 * recommendations_api.go): {@code gold} and {@code slots} always, and
 * {@code active_offers} always, {@code skip} and {@code horizon_minutes} only when set.
 * The server refuses any other member, a repeat, a null and a wrong type, so
 * this class holds exactly these fields and the constructor enforces the
 * bounds the server would otherwise answer with a 422.
 *
 * It is immutable on purpose: a retry of one poll must send the same inputs
 * under the same Idempotency-Key, and the server answers 409 to the same key
 * with anything else (see {@link RecommendationPoll}).
 */
public final class RecommendationRequest
{
	/** The server's cap on skipped item ids. */
	public static final int MAX_EXCLUDED_ITEMS = 1000;
	/** JavaScript's largest safe integer, the server's cap on gold. */
	public static final long MAX_GOLD = 9_007_199_254_740_991L;
	public static final int MAX_SLOTS = 8;

	// Each listed alternative is sized as the only new buy.
	private final boolean compare = true;
	private final long gold;
	private final int slots;
	private final String membership;
	@SerializedName("f2p_world")
	private final boolean f2pWorld;
	@Nullable
	private final List<Integer> skip;
	@SerializedName("active_offers")
	private final List<ActiveOffer> activeOffers;
	@SerializedName("horizon_minutes")
	@Nullable
	private final Integer horizonMinutes;

	/**
	 * @param gold spendable gold, already net of commitments (0 through 2^53 - 1)
	 * @param slots the Slots currently free (0 through 8)
	 * @param skip item ids the operator skipped; sent as a sorted set, omitted when empty
	 * @param activeOffers complete active buy and sell snapshot, including an explicit empty list
	 * @param horizonMinutes the configured tier to price under, or null for the operator-configured default
	 */
	public RecommendationRequest(long gold, int slots, Collection<Integer> skip, Collection<ActiveOffer> activeOffers,
		@Nullable Integer horizonMinutes)
	{
		this(gold, slots, skip, activeOffers, horizonMinutes, MEMBER, false);
	}

	private static final String MEMBER = "member";

	public RecommendationRequest(long gold, int slots, Collection<Integer> skip, Collection<ActiveOffer> activeOffers,
		@Nullable Integer horizonMinutes, String membership, boolean f2pWorld)
	{
		if (!MEMBER.equals(membership) && !"f2p".equals(membership))
		{
			throw new IllegalArgumentException("current membership is required");
		}
		if (gold < 0 || gold > MAX_GOLD)
		{
			throw new IllegalArgumentException("gold must be from 0 to " + MAX_GOLD);
		}
		if (slots < 0 || slots > MAX_SLOTS)
		{
			throw new IllegalArgumentException("slots must be from 0 to " + MAX_SLOTS);
		}
		if (horizonMinutes != null && horizonMinutes < 1)
		{
			throw new IllegalArgumentException("horizon_minutes must be a positive tier");
		}
		this.gold = gold;
		this.slots = slots;
		this.membership = membership;
		this.f2pWorld = f2pWorld;
		this.skip = idSet(skip);
		this.activeOffers = ActiveOffer.snapshot(activeOffers);
		this.horizonMinutes = horizonMinutes;
	}

	/** Distinct positive ids, ascending, or null (so Gson omits the member) when there are none. */
	@Nullable
	private static List<Integer> idSet(Collection<Integer> ids)
	{
		if (ids == null || ids.isEmpty())
		{
			return null;
		}
		TreeSet<Integer> sorted = new TreeSet<>(ids);
		if (sorted.first() < 1 || sorted.size() > MAX_EXCLUDED_ITEMS)
		{
			throw new IllegalArgumentException("item ids must be positive and at most " + MAX_EXCLUDED_ITEMS);
		}
		return new ArrayList<>(sorted);
	}

	public long gold()
	{
		return gold;
	}

	public int slots()
	{
		return slots;
	}

	@Nullable
	public Integer horizonMinutes()
	{
		return horizonMinutes;
	}
}
