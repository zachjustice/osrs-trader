package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.ItemQuote;
import java.util.Objects;
import javax.annotation.Nullable;

/**
 * The Viewing item's on-demand Quote as one immutable value, tagged with the
 * {@link Key} it was asked under: item, trade horizon, context generation and gold.
 *
 * <p>{@link Phase#CLOSED} until a view {@link #open opens}, then
 * {@link Phase#LOADING} until a lookup for that key {@link #publish publishes}
 * a Quote ({@link Phase#READY}) or a failure ({@link Phase#UNAVAILABLE}). A
 * later lookup with nothing to give keeps the earlier Quote as
 * {@link Phase#STALE}, so the same inputs keep their last good display.
 * Opening another key drops the Quote, and a lookup asked under any key but
 * the open one changes nothing, so a reply pending across a horizon, item or
 * context change never reaches the Sidebar or the prompt labels. Readers pass
 * the key they would ask under now to {@link #quoteFor} and {@link #failureFor},
 * so a value published just before a change is never read after it.
 *
 * <p>Transitions return the next value; the plugin publishes each through one
 * {@code AtomicReference}, safe from the client thread and the EDT.
 */
final class ViewingQuote
{
	enum Phase
	{
		CLOSED,
		LOADING,
		READY,
		STALE,
		UNAVAILABLE,
	}

	/** What a Viewing item lookup is asked under. */
	static final class Key
	{
		private final int itemId;
		private final int horizonMinutes;
		private final long generation;
		private final long gold;

		Key(int itemId, int horizonMinutes, long generation, long gold)
		{
			this.itemId = itemId;
			this.horizonMinutes = horizonMinutes;
			this.generation = generation;
			this.gold = gold;
		}

		int itemId()
		{
			return itemId;
		}

		int horizonMinutes()
		{
			return horizonMinutes;
		}

		@Override
		public boolean equals(Object o)
		{
			if (!(o instanceof Key))
			{
				return false;
			}
			Key other = (Key) o;
			return itemId == other.itemId && horizonMinutes == other.horizonMinutes
				&& generation == other.generation && gold == other.gold;
		}

		@Override
		public int hashCode()
		{
			return Objects.hash(itemId, horizonMinutes, generation, gold);
		}

		@Override
		public String toString()
		{
			return "Key{item=" + itemId + ", horizon=" + horizonMinutes + ", generation=" + generation + "}";
		}
	}

	static final ViewingQuote CLOSED = new ViewingQuote(Phase.CLOSED, null, null, null);

	private final Phase phase;
	@Nullable
	private final Key key;
	@Nullable
	private final ItemQuote quote;
	@Nullable
	private final PersonalQuotes.Failure failure;

	private ViewingQuote(Phase phase, @Nullable Key key, @Nullable ItemQuote quote,
		@Nullable PersonalQuotes.Failure failure)
	{
		this.phase = phase;
		this.key = key;
		this.quote = quote;
		this.failure = failure;
	}

	Phase phase()
	{
		return phase;
	}

	/** Starts a view for {@code next}; the open key keeps what it holds. */
	ViewingQuote open(Key next)
	{
		return next.equals(key) ? this : new ViewingQuote(Phase.LOADING, next, null, null);
	}

	/**
	 * A lookup asked under {@code asked} answered {@code result} (null when
	 * nothing good is known), with {@code failed} saying why when it failed.
	 * Changes nothing unless {@code asked} is the open key.
	 */
	ViewingQuote publish(Key asked, @Nullable ItemQuote result, @Nullable PersonalQuotes.Failure failed)
	{
		if (phase == Phase.CLOSED || !asked.equals(key))
		{
			return this;
		}
		if (result != null)
		{
			return result.getItemId() == asked.itemId ? new ViewingQuote(Phase.READY, key, result, null) : this;
		}
		if (quote != null)
		{
			return phase == Phase.STALE ? this : new ViewingQuote(Phase.STALE, key, quote, null);
		}
		if (failed != null)
		{
			return new ViewingQuote(Phase.UNAVAILABLE, key, null, failed);
		}
		return this;
	}

	ViewingQuote close()
	{
		return CLOSED;
	}

	/** The Quote to show for {@code current}, or null when this value holds none for it. */
	@Nullable
	ItemQuote quoteFor(@Nullable Key current)
	{
		return current != null && current.equals(key) ? quote : null;
	}

	/** Why no Quote can be shown for {@code current}, or null when none failed for it. */
	@Nullable
	PersonalQuotes.Failure failureFor(@Nullable Key current)
	{
		return current != null && current.equals(key) ? failure : null;
	}

	@Override
	public String toString()
	{
		return "ViewingQuote{" + phase + ", " + key + "}";
	}
}
