package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.List;
import javax.annotation.Nullable;

/**
 * The 200 body of GET /api/quote/{item_id} on the authenticated server
 * (internal/tradelog/web/quote_api.go's {@code quoteResponse}): one Account's
 * Quote for one item at the stated horizon, gold and free Slots. Every member
 * is always present; the nullable ones are null, never absent.
 *
 * Null {@code buy}, {@code sell}, {@code qty}, {@code net_unit},
 * {@code e_profit}, {@code score} and {@code full_qty} together mean the
 * market has no plan for the item. Zero {@code qty}, {@code e_profit} and
 * {@code score} beside a {@code full_qty} mean the plan exists but nothing
 * fits the Account's capacity ({@code live_capped}). A non-null
 * {@code rejected} names the first check the item fails and the price is
 * unvetted. {@code score_generated_at_ms} is the Market Snapshot's own score
 * time in Unix milliseconds. An exhausted Character's Quote is sell-only:
 * no buy plan, and a sell price only beside its {@code sell_guidance}.
 * {@link FlipApiClient} refuses a body that mixes these variants.
 *
 * {@link ItemQuote} is the Sidebar's view of one.
 */
public class PersonalQuote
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

	@Nullable
	public CharacterAccess currentAccess()
	{
		return accessDecision == null ? null
			: new CharacterAccess(characterId, accessDecision, billingNotice, allowance, 0);
	}

	@SerializedName("sell_guidance")
	@Nullable
	private SellGuidance sellGuidance;

	/** True when the Character may only finish its allocated trades; such a Quote has no buy plan. */
	public boolean isExhausted()
	{
		return accessDecision != null && accessDecision.exhausted();
	}

	/** The item's sell guidance on an exhausted Quote, else null. */
	@Nullable
	public SellGuidance sellGuidance()
	{
		return sellGuidance;
	}
	@SerializedName("character_id")
	@Nullable
	private String characterId;

	@SerializedName("user_id")
	@Nullable
	private String userId;

	@SerializedName("score_generated_at_ms")
	@Nullable
	private Long scoreGeneratedAtMs;

	@SerializedName("item_id")
	private int itemId;

	@Nullable
	private String name;

	@Nullable
	private Integer buy;

	@Nullable
	private Integer sell;

	@Nullable
	private Integer qty;

	@SerializedName("net_unit")
	@Nullable
	private Double netUnit;

	@SerializedName("e_profit")
	@Nullable
	private Double eProfit;

	@Nullable
	private Double score;

	@SerializedName("full_qty")
	@Nullable
	private Integer fullQty;

	@SerializedName("live_capped")
	@Nullable
	private Boolean liveCapped;

	@Nullable
	private String rejected;

	@SerializedName("capacity_reasons")
	private List<String> capacityReasons;

	@SerializedName("insta_buy")
	@Nullable
	private Integer instaBuy;

	@SerializedName("insta_sell")
	@Nullable
	private Integer instaSell;

	@SerializedName("last_buy_price")
	@Nullable
	private Long lastBuyPrice;

	@SerializedName("last_sell_price")
	@Nullable
	private Long lastSellPrice;

	@SerializedName("remaining_gold")
	@Nullable
	private Long remainingGold;

	@SerializedName("remaining_slots")
	@Nullable
	private Integer remainingSlots;

	@SerializedName("open_offers")
	@Nullable
	private Integer openOffers;

	@SerializedName("remaining_buy_limit")
	@Nullable
	private Long remainingBuyLimit;

	/** True when every member the contract never leaves null is present. */
	boolean isComplete()
	{
		return userId != null && scoreGeneratedAtMs != null && itemId > 0 && name != null
			&& liveCapped != null && remainingGold != null && remainingSlots != null
			&& openOffers != null && remainingBuyLimit != null && capacityReasons != null;
	}

	public String getUserId()
	{
		return userId;
	}

	public long getScoreGeneratedAtMs()
	{
		return scoreGeneratedAtMs;
	}

	public int getItemId()
	{
		return itemId;
	}

	public String getName()
	{
		return name;
	}

	@Nullable
	public Integer getBuy()
	{
		return buy;
	}

	@Nullable
	public Integer getSell()
	{
		return sell;
	}

	@Nullable
	public Integer getQty()
	{
		return qty;
	}

	@Nullable
	public Double getNetUnit()
	{
		return netUnit;
	}

	@Nullable
	public Double getEProfit()
	{
		return eProfit;
	}

	@Nullable
	public Double getScore()
	{
		return score;
	}

	@Nullable
	public Integer getFullQty()
	{
		return fullQty;
	}

	/** True when the plan exists but the Account's gold, Slots or buy limit cut its quantity. */
	public boolean isLiveCapped()
	{
		return liveCapped;
	}

	@Nullable
	public String getRejected()
	{
		return rejected;
	}

	@Nullable
	public Integer getInstaBuy()
	{
		return instaBuy;
	}

	@Nullable
	public Integer getInstaSell()
	{
		return instaSell;
	}

	@Nullable
	public Long getLastBuyPrice()
	{
		return lastBuyPrice;
	}

	@Nullable
	public Long getLastSellPrice()
	{
		return lastSellPrice;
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

	public long getRemainingBuyLimit()
	{
		return remainingBuyLimit;
	}

	/** The server's stable names for the personal constraints on qty, in its order. */
	public List<String> getCapacityReasons()
	{
		return capacityReasons;
	}

	/** True if the market has a priced buy/sell/qty plan for this item at all. */
	public boolean hasQuote()
	{
		return buy != null && sell != null && qty != null;
	}
}
