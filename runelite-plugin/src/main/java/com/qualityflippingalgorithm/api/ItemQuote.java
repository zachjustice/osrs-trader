package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * Mirrors GET /api/quote/{item_id} -- an on-demand buy/sell/qty suggestion
 * for one item, independent of the Account's Recommendations.
 * Used for the sidebar's "viewing item" view when the open "Set up offer"
 * screen is for an item that isn't in the current shortlist at all (e.g.
 * birdhouse loot the operator is offloading).
 *
 * `buy`/`sell`/`qty`/`netUnit`/`eProfit`/`score` are null when the item has
 * no viable quote at all (e.g. too little price history). `rejected` names
 * the first filter check this item itself fails, or is null if it would
 * pass every gate -- callers should treat a non-null `rejected` as an
 * unvetted price, not a vetted recommendation.
 */
public class ItemQuote
{
	@SerializedName("item_id")
	private int itemId;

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

	@Nullable
	private String rejected;

	// Set only by a personal Quote's copy; the anonymous route sends none.
	private transient List<String> capacityReasons = Collections.emptyList();
	@Nullable
	private transient Double scoredAt;

	// Same meaning as ShortlistItem's own fields of the same names -- see
	// that class's field comments.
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

	// Uncapped quote size (before budget/slot/buy-limit capping down to
	// `qty`), and the item's buy limit minus what's already been bought in
	// the trailing 4h window. Both null/absent-meaning is the same as
	// buy/sell/qty above: no priced plan at all means no full_qty either,
	// but remaining_buy_limit is always present since it doesn't depend on
	// a priced plan existing.
	@SerializedName("full_qty")
	@Nullable
	private Integer fullQty;

	@SerializedName("remaining_buy_limit")
	private int remainingBuyLimit;

	/** For Gson, which builds the answer field by field. */
	private ItemQuote()
	{
	}

	/**
	 * The shape every Sidebar and highlighter consumer reads, built from the
	 * authenticated Quote so they need not know which transport answered. The
	 * Account-only members ({@code user_id}, remaining gold, Slots and open
	 * offers) are not carried: the consumers never read them.
	 */
	public static ItemQuote of(PersonalQuote quote)
	{
		ItemQuote copy = new ItemQuote();
		copy.itemId = quote.getItemId();
		copy.name = quote.getName();
		copy.buy = quote.getBuy();
		copy.sell = quote.getSell();
		copy.qty = quote.getQty();
		copy.netUnit = quote.getNetUnit();
		copy.eProfit = quote.getEProfit();
		copy.score = quote.getScore();
		copy.rejected = quote.getRejected();
		copy.capacityReasons = quote.getCapacityReasons();
		copy.scoredAt = quote.getScoreGeneratedAtMs() / 1000.0;
		copy.instaBuy = quote.getInstaBuy();
		copy.instaSell = quote.getInstaSell();
		copy.lastBuyPrice = quote.getLastBuyPrice();
		copy.lastSellPrice = quote.getLastSellPrice();
		copy.fullQty = quote.getFullQty();
		copy.remainingBuyLimit = (int) Math.min(Integer.MAX_VALUE, quote.getRemainingBuyLimit());
		return copy;
	}

	/** Score time in Unix seconds, available on authenticated Quotes only. */
	@Nullable
	public Double scoredAt()
	{
		return scoredAt;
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

	@Nullable
	public Integer getFullQty()
	{
		return fullQty;
	}

	public int getRemainingBuyLimit()
	{
		return remainingBuyLimit;
	}

	/** The server's stable names for the personal constraints on qty, in its order. */
	public List<String> getCapacityReasons()
	{
		return capacityReasons;
	}

	/** True if this item has a priced buy/sell/qty plan at all (some items never do, e.g. too little price history). */
	public boolean hasQuote()
	{
		return buy != null && sell != null && qty != null;
	}
}
