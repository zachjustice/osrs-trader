package com.flipcopilot;

import com.flipcopilot.api.ItemQuote;
import com.flipcopilot.api.SellGuidance;
import com.flipcopilot.api.ShortlistItem;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import javax.annotation.Nullable;

/**
 * The plugin's own recommendations session: the skip set, and the item
 * currently pinned to the Sidebar's trade card. Implements the two rules
 * from plans/done/2026_08_22-recommendation-query-layer.md: Change 3 (the skip set --
 * session-only, cleared at login, NOT on a world hop) and Change 4 (the pin
 * -- a nonempty response refreshes the pin in place or leaves it pending
 * an on-demand quote; an authenticated empty response clears it).
 *
 * EDT-only, matching the discipline currentItems/candidateIndex used to
 * carry in FlipCopilotPlugin (see that class's own field comments): every
 * mutating method here (skip(), startNewSession(), clearPin(),
 * applyResponse(), applyPinQuote()) must only ever be called from the Swing
 * EDT. Callers on the client thread or a background timer hop there first --
 * see FlipCopilotPlugin.fetchRecommendations, whose own doc comment states
 * this as its precondition. pinnedItemId/pinnedItem/pinnedItemQuote are
 * still `volatile`, not because more than one thread ever WRITES them, but
 * because FlipCopilotPlugin's onGameTick (client thread) reads the
 * currently pinned item directly, without hopping to the EDT first --
 * mirroring viewingItemId's own cross-thread rule in that file. skipIds has
 * no such reader, so it stays a plain (non-volatile, non-thread-safe)
 * HashSet -- safe only because every access to it, read or write, is
 * already confined to the EDT.
 *
 * Deliberately holds no reference to the server, the config, or Swing --
 * pure state plus the merge rule, so it is directly unit-testable (see
 * FlipCopilotPluginTest) without a live RuneLite client. {@link
 * #pendingDecision()} extends that same rule to Change 7
 * (plans/done/2026_08_22-recommendation-query-layer.md, "Record what the operator does"):
 * the numbers a POST /api/decisions call should carry are read from
 * whatever is actually driving the card right now, resolved here rather
 * than in FlipCopilotPlugin, so the resolution itself stays directly
 * unit-testable too.
 */
class RecommendationSession
{
	static final int NO_ITEM = -1;

	/**
	 * What {@link #applyResponse} did, so the caller (FlipCopilotPlugin)
	 * knows whether to play the "updated in place" animation, go fetch an
	 * on-demand quote for a dropped item, or just render.
	 */
	enum Outcome
	{
		/** Nothing was pinned, and the response has nothing to pin either. */
		EMPTY,
		/** Nothing was pinned; the response's first item was adopted as the new pin. */
		NEW_PIN,
		/** The pinned item is still in the response; its numbers were refreshed in place. */
		UPDATED_IN_PLACE,
		/** The pinned item is no longer in the response. It stays pinned (Change 4: never removed) -- the caller should fetch an on-demand quote for its reason. */
		DROPPED,
	}

	private final Set<Integer> skipIds = new HashSet<>();
	private volatile int pinnedItemId = NO_ITEM;
	private volatile ShortlistItem pinnedItem;
	private volatile ItemQuote pinnedItemQuote;
	/**
	 * Which saved Recommendation (its {@code recommendation_id}) the pinned
	 * item's numbers came from; null until an answer has pinned one.
	 * A Decision must echo the Recommendation that showed the numbers, and a
	 * pin that dropped out of the newest answer still shows an older one's.
	 */
	private volatile Long pinnedSourceId;

	/**
	 * Bumped whenever a response would no longer describe the card we want to
	 * show. A request captures it and its response is dropped if it no longer
	 * matches, so a reply the server was already preparing cannot repopulate a
	 * card the operator has moved on from. This matters for a trade-horizon
	 * change and for accepting a buy: the latter's old response does not yet
	 * exclude the newly bought item.
	 */
	private volatile long generation;

	/** Non-null while the Character's Free allowance is spent; see {@link #exhaust}. */
	@Nullable
	private volatile Exhaustion exhaustion;

	/** A read-only snapshot of the skip set, for building the next request's `skip` query parameter. */
	Set<Integer> skipIds()
	{
		return Collections.unmodifiableSet(skipIds);
	}

	int pinnedItemId()
	{
		return pinnedItemId;
	}

	@Nullable
	ShortlistItem pinnedItem()
	{
		return pinnedItem;
	}

	/** Non-null only once the pinned item has dropped out of a response and an on-demand quote was fetched for it -- see {@link Outcome#DROPPED}. */
	@Nullable
	ItemQuote pinnedItemQuote()
	{
		return pinnedItemQuote;
	}

	/**
	 * The operator skipped the pinned item: add it to the skip set (so the
	 * next request excludes it) and clear the pin, so the next
	 * {@link #applyResponse} adopts that response's first item -- "The
	 * plugin shows the FIRST item the server returns. A skip adds an ID to
	 * the skip set and re-queries." (Change 3). A no-op on the skip set
	 * itself if nothing is currently pinned.
	 */
	void skip()
	{
		if (pinnedItemId != NO_ITEM)
		{
			skipIds.add(pinnedItemId);
		}
		clearPin();
	}

	/**
	 * The operator placed the pinned buy offer. Keep that item out of later
	 * recommendations for this session, then clear the card so the next
	 * response can adopt the next candidate. This uses the request's existing
	 * exclusion set, but does not make this an operator "skip" decision.
	 * In particular it covers a buy that filled immediately: it is no longer
	 * in the server's standing-BUYING holding set by the time we re-query.
	 */
	void accept()
	{
		if (pinnedItemId != NO_ITEM)
		{
			skipIds.add(pinnedItemId);
		}
		clearPin();
		generation++;
	}

	/**
	 * Starts a fresh session: clears the skip set and the pin, and invalidates
	 * every request already in flight (see {@link #generation()}). Call this
	 * on a real login (FlipCopilotPlugin.isNewLogin) -- never on a world hop,
	 * which must leave the skip set untouched -- and when the operator picks a
	 * different trade horizon, which reprices every candidate and so makes the
	 * previous tier's skips answers to a question no longer being asked.
	 */
	void startNewSession()
	{
		skipIds.clear();
		clearPin();
		exhaustion = null;
		generation++;
	}

	/**
	 * The Character's Free allowance is spent: no buy advice may stay on
	 * screen. Clears the pin and, on the first exhausted answer, invalidates
	 * every request in flight, because each was asked while buy advice was
	 * still served and could pin it again. The skip set stays: it answers the
	 * same question once buy advice returns.
	 */
	void exhaust(List<SellGuidance> guidance, @Nullable Long resetAtMs)
	{
		clearPin();
		if (exhaustion == null)
		{
			generation++;
		}
		exhaustion = new Exhaustion(guidance, resetAtMs);
	}

	/** An answer offered buy advice again (a new Usage window, or paid access). */
	void restoreBuyAdvice()
	{
		exhaustion = null;
	}

	/** What the Sidebar shows instead of a candidate while the allowance is spent, or null. */
	@Nullable
	Exhaustion exhaustion()
	{
		return exhaustion;
	}

	/**
	 * The current session generation. Read it before firing a request, and
	 * compare it again in the callback: a mismatch means the session was
	 * restarted while the request was out, and the response describes a state
	 * that no longer exists.
	 */
	long generation()
	{
		return generation;
	}

	/**
	 * Unpins without touching the skip set -- used when the pinned item
	 * enters a state that makes it stop being useful to keep showing (e.g. a
	 * buy offer just placed for it) without the operator having pressed
	 * Skip.
	 */
	void clearPin()
	{
		pinnedItemId = NO_ITEM;
		pinnedItem = null;
		pinnedItemQuote = null;
		pinnedSourceId = null;
	}

	/**
	 * Merges a new response against the current pin. An authenticated empty
	 * result clears the pin; a nonempty result preserves a dropped pin pending
	 * an on-demand quote.
	 */
	Outcome applyResponse(List<ShortlistItem> items)
	{
		return applyResponse(items, null);
	}

	/** {@link #applyResponse(List)} for an answer that names the saved Recommendation it is, which the pin remembers for its Decision. */
	Outcome applyResponse(List<ShortlistItem> items, @Nullable Long sourceId)
	{
		if (sourceId != null && items.isEmpty())
		{
			clearPin();
			return Outcome.EMPTY;
		}
		if (pinnedItemId == NO_ITEM)
		{
			if (items.isEmpty())
			{
				return Outcome.EMPTY;
			}
			ShortlistItem first = items.get(0);
			pinnedItemId = first.getItemId();
			pinnedItem = first;
			pinnedItemQuote = null;
			pinnedSourceId = sourceId;
			return Outcome.NEW_PIN;
		}
		ShortlistItem match = findItemInList(items, pinnedItemId);
		if (match != null)
		{
			pinnedItem = match;
			pinnedItemQuote = null;
			pinnedSourceId = sourceId;
			return Outcome.UPDATED_IN_PLACE;
		}
		return Outcome.DROPPED;
	}

	/**
	 * Applies an on-demand GET /api/quote/{item_id} fetched for the pinned
	 * item after it dropped out of a response ({@link Outcome#DROPPED}) --
	 * supplies fresh numbers and, if set, the reason it stopped qualifying.
	 * Dropped silently if the pin already moved on to a different item
	 * before this landed (a skip, or a fresher response, arrived first).
	 */
	void applyPinQuote(int itemId, ItemQuote quote)
	{
		if (pinnedItemId == itemId)
		{
			pinnedItemQuote = quote;
		}
	}

	/**
	 * The numbers a POST /api/decisions call for the currently pinned item
	 * should carry -- Change 7's "the numbers that were on screen at that
	 * moment", not numbers re-fetched afterward. Callers (FlipCopilotPlugin's
	 * skip and accept paths) must resolve this BEFORE calling {@link #skip()}
	 * or {@link #clearPin()}, since both blank the pin this reads from.
	 *
	 * Resolves from whichever source is actually driving the card right now,
	 * mirroring FlipCopilotPlugin.renderCurrentCandidate's own precedence:
	 * the on-demand {@link #pinnedItemQuote()} if one has been fetched (only
	 * possible once the pin has dropped out of a response -- Change 4 --
	 * since applyResponse() clears it on every NEW_PIN/UPDATED_IN_PLACE),
	 * else the live {@link #pinnedItem()} (the common case, and also the
	 * dropped-but-not-yet-requoted case). Once a quote has landed it is
	 * authoritative and pinnedItem's now-stale numbers are never used again
	 * for this pin, even though pinnedItem itself is left untouched (Change
	 * 4: the card must never blank). Returns null if nothing is pinned, or
	 * if the only thing known about the pin is a quote missing any of
	 * buy/sell/qty ({@link ItemQuote#hasQuote()} false) or net_unit (checked
	 * separately -- hasQuote() doesn't cover it) -- callers must not post a
	 * decision with fabricated or stale numbers, so no pending decision
	 * beats a wrong one.
	 */
	@Nullable
	PendingDecision pendingDecision()
	{
		if (pinnedItemId == NO_ITEM)
		{
			return null;
		}
		ItemQuote quote = pinnedItemQuote;
		if (quote != null)
		{
			if (quote.hasQuote() && quote.getNetUnit() != null)
			{
				return new PendingDecision(pinnedItemId, quote.getBuy(), quote.getSell(),
					quote.getQty(), quote.getNetUnit(), pinnedSourceId);
			}
			return null;
		}
		if (pinnedItem != null)
		{
			return new PendingDecision(pinnedItemId, pinnedItem.getBuy(), pinnedItem.getSell(),
				pinnedItem.getQty(), pinnedItem.getNetUnit(), pinnedSourceId);
		}
		return null;
	}

	/** See {@link #pendingDecision()}. Immutable snapshot -- safe to hold across the skip()/clearPin() call that follows resolving it. */
	static final class PendingDecision
	{
		final int itemId;
		final int buy;
		final int sell;
		final int qty;
		final double netUnit;
		/** The saved Recommendation the numbers came from, or null when none is known. */
		@Nullable
		final Long sourceId;

		PendingDecision(int itemId, int buy, int sell, int qty, double netUnit)
		{
			this(itemId, buy, sell, qty, netUnit, null);
		}

		PendingDecision(int itemId, int buy, int sell, int qty, double netUnit, @Nullable Long sourceId)
		{
			this.sourceId = sourceId;
			this.itemId = itemId;
			this.buy = buy;
			this.sell = sell;
			this.qty = qty;
			this.netUnit = netUnit;
		}
	}

	/** The allocated trades left to finish, and when the Usage window resets (null when unknown). */
	static final class Exhaustion
	{
		final List<SellGuidance> guidance;
		@Nullable
		final Long resetAtMs;

		Exhaustion(List<SellGuidance> guidance, @Nullable Long resetAtMs)
		{
			this.guidance = List.copyOf(guidance);
			this.resetAtMs = resetAtMs;
		}
	}

	@Nullable
	static ShortlistItem findItemInList(List<ShortlistItem> items, int itemId)
	{
		for (ShortlistItem item : items)
		{
			if (item.getItemId() == itemId)
			{
				return item;
			}
		}
		return null;
	}
}
