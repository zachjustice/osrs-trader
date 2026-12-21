package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.UUID;

/**
 * The strict body of POST /api/decisions on the authenticated server
 * (internal/tradelog/web/decisions.go): exactly {@code decision_id},
 * {@code recommendation_id}, {@code item_id}, {@code action}, {@code buy},
 * {@code sell}, {@code qty} and {@code net_unit}. The decision time and the
 * Linked device are the server's; the body names neither, nor an owner.
 *
 * {@code decision_id} is required and names one logical decision: a new
 * choice is a new {@code DecisionSubmission} (a fresh random id), and a
 * transport retry sends this same object again so the server answers
 * {@code recorded:false} instead of storing a second row. The same id with
 * different values is a 409.
 *
 * buy, sell, qty and net_unit are the numbers that were on screen when the
 * operator chose, and must equal the saved Suggestion's (qty from 0 up to
 * it).
 */
public final class DecisionSubmission
{
	public static final String ACCEPT = "accept";
	public static final String SKIP = "skip";

	@SerializedName("decision_id")
	private final String decisionId;
	@SerializedName("recommendation_id")
	private final long recommendationId;
	@SerializedName("item_id")
	private final int itemId;
	private final String action;
	private final int buy;
	private final int sell;
	private final int qty;
	@SerializedName("net_unit")
	private final double netUnit;

	/** A new logical decision under a fresh random decision id. */
	public DecisionSubmission(long recommendationId, int itemId, String action, int buy, int sell, int qty,
		double netUnit)
	{
		this(UUID.randomUUID().toString(), recommendationId, itemId, action, buy, sell, qty, netUnit);
	}

	public DecisionSubmission(String decisionId, long recommendationId, int itemId, String action, int buy,
		int sell, int qty, double netUnit)
	{
		if (decisionId == null || decisionId.isBlank())
		{
			throw new IllegalArgumentException("decision id is required");
		}
		if (recommendationId < 1 || itemId < 1)
		{
			throw new IllegalArgumentException("recommendation id and item id must be positive");
		}
		if (!ACCEPT.equals(action) && !SKIP.equals(action))
		{
			throw new IllegalArgumentException("action must be accept or skip");
		}
		if (buy < 0 || sell < 0 || qty < 0 || Double.isNaN(netUnit) || Double.isInfinite(netUnit))
		{
			throw new IllegalArgumentException("on-screen values must be finite and not negative");
		}
		this.decisionId = decisionId;
		this.recommendationId = recommendationId;
		this.itemId = itemId;
		this.action = action;
		this.buy = buy;
		this.sell = sell;
		this.qty = qty;
		this.netUnit = netUnit;
	}

	public String decisionId()
	{
		return decisionId;
	}
}
