package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.ItemQuote;
import com.qualityflippingalgorithm.api.ShortlistItem;
import java.util.Collections;
import java.util.HashSet;
import java.util.List;
import java.util.Set;
import javax.annotation.Nullable;

/**
 * The plugin's own recommendations session: the skip set, and the item
 * currently pinned to the Sidebar's trade card. Implements two rules: the
 * skip set (session-only, cleared at login, NOT on a world hop) and the pin
 * -- a nonempty response refreshes the pin in place or leaves it pending
 * an on-demand quote; an authenticated empty response clears it).
 *
 * EDT-only, matching the discipline currentItems/candidateIndex used to
 * carry in QfaPlugin (see that class's own field comments): every
 * mutating method here (skip(), startNewSession(), clearPin(),
 * applyResponse(), applyPinQuote()) must only ever be called from the Swing
 * EDT. Callers on the client thread or a background timer hop there first --
 * see QfaPlugin.fetchRecommendations, whose own doc comment states
 * this as its precondition. The pin is one immutable {@link Pin} behind a
 * single `volatile` reference, replaced whole on every transition, because
 * QfaPlugin's client-thread readers (onGameTick, the search
 * suggestion) read it without hopping to the EDT. A reader captures
 * {@link #pin()} once and reads every field from that capture, so it never
 * pairs one answer's item with another's source or quote. skipIds has
 * no such reader, so it stays a plain (non-volatile, non-thread-safe)
 * HashSet -- safe only because every access to it, read or write, is
 * already confined to the EDT.
 *
 * Deliberately holds no reference to the server, the config, or Swing --
 * pure state plus the merge rule, so it is directly unit-testable (see
 * QfaPluginTest) without a live RuneLite client. {@link
 * #pendingDecision()} extends that same rule to Decisions:
 * the numbers a POST /api/decisions call should carry are read from
 * whatever is actually driving the card right now, resolved here rather
 * than in QfaPlugin, so the resolution itself stays directly
 * unit-testable too.
 */
class RecommendationSession
{
	static final int NO_ITEM = -1;

	/**
	 * What {@link #applyResponse} did, so the caller (QfaPlugin)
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
		/** The pinned item is no longer in the response. It stays pinned (never removed) -- the caller should fetch an on-demand quote for its reason. */
		DROPPED,
	}

	private final Set<Integer> skipIds = new HashSet<>();
	/** Null while nothing is pinned. */
	@Nullable
	private volatile Pin pin;
	@Nullable private Long latestSource;
	// A temporarily missing pin can recover back to the list. A deliberate
	// preview stays open as long as the same item remains pinned.
	private enum Preview { LIST, SELECTED, CHECKING }
	private Preview preview = Preview.LIST;

	/** Only the exact row of the latest answer may replace the pin. */
	boolean select(ShortlistItem item, List<ShortlistItem> current)
	{
		if (pin == null || findItemInList(current, item.getItemId()) != item || skipIds.contains(item.getItemId()))
		{
			return false;
		}
		pin = Pin.listed(item, latestSource);
		preview = Preview.SELECTED;
		return true;
	}

	boolean previewing()
	{
		return preview != Preview.LIST;
	}

	void closePreview()
	{
		preview = Preview.LIST;
	}

	/**
	 * Bumped whenever a response would no longer describe the card we want to
	 * show. A request captures it and its response is dropped if it no longer
	 * matches, so a reply the server was already preparing cannot repopulate a
	 * card the operator has moved on from. This matters for a trade-horizon
	 * change and for accepting a buy: the latter's old response does not yet
	 * exclude the newly bought item.
	 */
	private volatile long generation;

	/** A read-only snapshot of the skip set, for building the next request's `skip` query parameter. */
	Set<Integer> skipIds()
	{
		return Collections.unmodifiableSet(skipIds);
	}

	/** The current pin, or null. Capture it once per reader; see the class comment. */
	@Nullable
	Pin pin()
	{
		return pin;
	}

	int pinnedItemId()
	{
		Pin current = pin;
		return current == null ? NO_ITEM : current.itemId;
	}

	/**
	 * The operator skipped the pinned item: add it to the skip set (so the
	 * next request excludes it) and clear the pin, so the next
	 * {@link #applyResponse} adopts that response's first item. A no-op on
	 * the skip set itself if nothing is currently pinned.
	 */
	void skip()
	{
		Pin current = pin;
		if (current != null)
		{
			skipIds.add(current.itemId);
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
		Pin current = pin;
		if (current != null)
		{
			skipIds.add(current.itemId);
		}
		clearPin();
		generation++;
	}

	/**
	 * Starts a fresh session: clears the skip set and the pin, and invalidates
	 * every request already in flight (see {@link #generation()}). Call this
	 * on a real login (QfaPlugin.isNewLogin) -- never on a world hop,
	 * which must leave the skip set untouched -- and when the operator picks a
	 * different trade horizon, which reprices every candidate and so makes the
	 * previous tier's skips answers to a question no longer being asked.
	 */
	void startNewSession()
	{
		skipIds.clear();
		clearPin();
		generation++;
	}

	/**
	 * The Character's Free allowance became spent ({@link AdviceMode.Kind#SELL_ONLY}):
	 * no buy advice may stay on screen. Clears the pin and invalidates every
	 * request in flight, because each was asked while buy advice was still
	 * served and could pin it again. The skip set stays: it answers the same
	 * question once buy advice returns.
	 */
	void exhaust()
	{
		clearPin();
		generation++;
	}

	/**
	 * The Character holds no Character slot: no advice of any kind may stay on
	 * screen, and every request in flight was asked while some was served.
	 * The skip set stays, for when access returns.
	 */
	void deactivate()
	{
		clearPin();
		generation++;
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
		pin = null;
		closePreview();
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
		latestSource = sourceId;
		if (sourceId != null && items.isEmpty())
		{
			clearPin();
			return Outcome.EMPTY;
		}
		Pin current = pin;
		if (current == null)
		{
			if (items.isEmpty())
			{
				return Outcome.EMPTY;
			}
			pin = Pin.listed(items.get(0), sourceId);
			return Outcome.NEW_PIN;
		}
		ShortlistItem match = findItemInList(items, current.itemId);
		if (match != null)
		{
			pin = Pin.listed(match, sourceId);
			if (preview == Preview.CHECKING)
			{
				closePreview();
			}
			return Outcome.UPDATED_IN_PLACE;
		}
		if (current.stage == Pin.Stage.LISTED)
		{
			pin = current.dropped();
			if (preview == Preview.LIST)
			{
				preview = Preview.CHECKING;
			}
		}
		return Outcome.DROPPED;
	}

	/**
	 * Applies an on-demand GET /api/quote/{item_id} fetched for the pinned
	 * item after it dropped out of a response ({@link Outcome#DROPPED}) --
	 * supplies fresh numbers and, if set, the reason it stopped qualifying.
	 * Dropped silently if the pin already moved on to a different item, or
	 * is listed again, before this landed (a skip, or a fresher response,
	 * arrived first).
	 */
	void applyPinQuote(int itemId, ItemQuote quote)
	{
		Pin current = pin;
		if (current != null && current.itemId == itemId && current.stage != Pin.Stage.LISTED)
		{
			pin = current.requoted(quote);
		}
	}

	/**
	 * The numbers a POST /api/decisions call for the currently pinned item
	 * should carry; see {@link Pin#pendingDecision()}. Callers
	 * (QfaPlugin's skip and accept paths) must resolve this BEFORE
	 * calling {@link #skip()} or {@link #clearPin()}, since both blank the pin
	 * this reads from. Null if nothing is pinned.
	 */
	@Nullable
	PendingDecision pendingDecision()
	{
		Pin current = pin;
		return current == null ? null : current.pendingDecision();
	}

	/**
	 * One pinned item as a single immutable value: its last listed numbers,
	 * the saved Recommendation they came from, and the on-demand Quote once it
	 * has dropped out and been requoted. Transitions return a new Pin.
	 */
	static final class Pin
	{
		enum Stage
		{
			/** The newest answer lists the item; {@link Pin#item} drives the card. */
			LISTED,
			/** The newest answer no longer lists it; its last numbers stay on screen pending a Quote. */
			DROPPED,
			/** Dropped, and an on-demand {@link Pin#quote} now drives the card. */
			REQUOTED,
		}

		final int itemId;
		/** The last listed numbers; never null, so the card never blanks. */
		final ShortlistItem item;
		/**
		 * Which saved Recommendation (its {@code recommendation_id}) {@link #item}
		 * came from; null for an answer that names none. A Decision must echo
		 * the Recommendation that showed the numbers, and a dropped pin still
		 * shows an older one's.
		 */
		@Nullable
		final Long sourceId;
		/** Non-null exactly when {@link #stage} is {@link Stage#REQUOTED}. */
		@Nullable
		final ItemQuote quote;
		final Stage stage;

		private Pin(ShortlistItem item, @Nullable Long sourceId, @Nullable ItemQuote quote, Stage stage)
		{
			this.itemId = item.getItemId();
			this.item = item;
			this.sourceId = sourceId;
			this.quote = quote;
			this.stage = stage;
		}

		static Pin listed(ShortlistItem item, @Nullable Long sourceId)
		{
			return new Pin(item, sourceId, null, Stage.LISTED);
		}

		Pin dropped()
		{
			return new Pin(item, sourceId, null, Stage.DROPPED);
		}

		Pin requoted(ItemQuote quote)
		{
			return new Pin(item, sourceId, quote, Stage.REQUOTED);
		}

		/**
		 * The numbers on screen for this pin, not numbers re-fetched
		 * afterward, mirroring QfaPlugin.renderCurrentCandidate's
		 * precedence: the on-demand {@link #quote} once requoted, else the
		 * listed {@link #item} (also while dropped but not yet requoted). A
		 * landed Quote is authoritative, so item's stale numbers are never used
		 * again for this pin. Null if that Quote is missing any of
		 * buy/sell/qty ({@link ItemQuote#hasQuote()} false) or net_unit
		 * (checked separately -- hasQuote() doesn't cover it): no pending
		 * decision beats one with fabricated or stale numbers.
		 */
		@Nullable
		PendingDecision pendingDecision()
		{
			if (quote != null)
			{
				if (quote.hasQuote() && quote.getNetUnit() != null)
				{
					return new PendingDecision(itemId, quote.getBuy(), quote.getSell(),
						quote.getQty(), quote.getNetUnit(), sourceId);
				}
				return null;
			}
			return new PendingDecision(itemId, item.getBuy(), item.getSell(),
				item.getQty(), item.getNetUnit(), sourceId);
		}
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
