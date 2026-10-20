package com.flipcopilot.api;

import com.google.gson.annotations.SerializedName;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * The 200 body of POST /api/recommendations (internal/tradelog/web/
 * recommendations_api.go's {@code recommendationResponse}): one saved
 * Recommendation. Every member is always present on the wire; the boxed
 * fields are only ever null on a body that is not this contract, which
 * {@link FlipApiClient} reports as a malformed response rather than reading
 * a missing number as zero.
 *
 * {@code recommendation_id} is opaque identity, never a time. The two times
 * are explicit and separate: {@code score_generated_at_ms} is when the shared
 * Market Snapshot was scored (the staleness signal), {@code requested_at_ms}
 * is when the server took this request. Both are Unix milliseconds.
 */
public class RecommendationSet
{
	@SerializedName("access_decision")
	@Nullable
	private AccessDecision accessDecision;
	@SerializedName("billing_notice")
	@Nullable
	private AccessDecision.BillingNotice billingNotice;
	@Nullable
	private AccessDecision.Allowance allowance;

	@Nullable
	public AccessDecision accessDecision() { return accessDecision; }
	@Nullable public AccessDecision.BillingNotice billingNotice() { return billingNotice; }
	@Nullable public AccessDecision.Allowance allowance() { return allowance; }

	@SerializedName("sell_guidance")
	@Nullable
	private List<SellGuidance> sellGuidance;

	/** True when the Character may only finish its allocated trades: no Suggestion is new-buy advice then. */
	public boolean isExhausted()
	{
		return accessDecision != null && accessDecision.exhausted();
	}

	/** An exhausted answer's remaining sell actions; empty otherwise. */
	public List<SellGuidance> sellGuidance()
	{
		return sellGuidance != null ? sellGuidance : Collections.emptyList();
	}
	@SerializedName("character_id")
	@Nullable
	private String characterId;

	/**
	 * The Character's access this answer was served under. It never names the
	 * Account's capacity, which only matters once the Character is inactive.
	 */
	@Nullable
	public CharacterAccess currentAccess()
	{
		return accessDecision == null ? null
			: new CharacterAccess(characterId, accessDecision, billingNotice, allowance, 0);
	}

	@SerializedName("user_id")
	@Nullable
	private String userId;

	@SerializedName("recommendation_id")
	@Nullable
	private Long recommendationId;

	@SerializedName("score_generated_at_ms")
	@Nullable
	private Long scoreGeneratedAtMs;

	@SerializedName("requested_at_ms")
	@Nullable
	private Long requestedAtMs;

	@SerializedName("horizon_minutes")
	@Nullable
	private Integer horizonMinutes;

	@SerializedName("preferences_version")
	@Nullable
	private Long preferencesVersion;

	@Nullable
	private List<ShortlistItem> items;

	@SerializedName("remaining_gold")
	@Nullable
	private Long remainingGold;

	@SerializedName("remaining_slots")
	@Nullable
	private Integer remainingSlots;

	@SerializedName("open_offers")
	@Nullable
	private Integer openOffers;

	/** True when every member the contract always sends is present and sane. */
	boolean isComplete()
	{
		if (userId == null || recommendationId == null || recommendationId < 1 || scoreGeneratedAtMs == null
			|| requestedAtMs == null || horizonMinutes == null || preferencesVersion == null
			|| items == null || remainingGold == null || remainingSlots == null || openOffers == null)
		{
			return false;
		}
		for (ShortlistItem item : items)
		{
			if (item == null || item.getItemId() < 1 || item.getName() == null)
			{
				return false;
			}
		}
		return true;
	}

	public String getUserId()
	{
		return userId;
	}

	/** The opaque Recommendation identity a Decision echoes back. */
	public long getRecommendationId()
	{
		return recommendationId;
	}

	public long getScoreGeneratedAtMs()
	{
		return scoreGeneratedAtMs;
	}

	public long getRequestedAtMs()
	{
		return requestedAtMs;
	}

	public int getHorizonMinutes()
	{
		return horizonMinutes;
	}

	public long getPreferencesVersion()
	{
		return preferencesVersion;
	}

	public List<ShortlistItem> getItems()
	{
		return items != null ? items : Collections.emptyList();
	}

	public long getRemainingGold()
	{
		return remainingGold;
	}

	public int getRemainingSlots()
	{
		return remainingSlots;
	}

	public int getOpenOffers()
	{
		return openOffers;
	}
}
