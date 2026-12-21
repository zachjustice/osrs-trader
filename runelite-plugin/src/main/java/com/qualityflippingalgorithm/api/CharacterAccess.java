package com.qualityflippingalgorithm.api;

import java.util.Objects;
import javax.annotation.Nullable;

/**
 * One Character's access as the server last answered it: the access decision,
 * the Account's billing notice and Free allowance, and its Character
 * capacity. The decision says what advice the Character may have; the notice
 * is independent of it, so an active Character can carry a payment notice
 * and keep its advice. Immutable.
 */
public final class CharacterAccess
{
	public static final String PAID = "paid";
	public static final String FREE = "free";
	public static final String INACTIVE = "inactive";

	public static final String UNASSIGNED = "unassigned";
	public static final String NO_CAPACITY = "no_capacity";
	public static final String COOLDOWN = "cooldown";

	public static final String PAYMENT_PENDING = "payment_pending";
	public static final String PAYMENT_FAILED = "payment_failed";
	public static final String RENEWAL_GRACE = "renewal_grace";

	@Nullable
	private final String characterId;
	private final AccessDecision decision;
	@Nullable
	private final AccessDecision.BillingNotice notice;
	@Nullable
	private final AccessDecision.Allowance allowance;
	private final int slotCapacity;

	CharacterAccess(@Nullable String characterId, AccessDecision decision, @Nullable AccessDecision.BillingNotice notice,
		@Nullable AccessDecision.Allowance allowance, int slotCapacity)
	{
		this.characterId = characterId;
		this.decision = Objects.requireNonNull(decision);
		this.notice = notice;
		this.allowance = allowance;
		this.slotCapacity = slotCapacity;
	}

	/** The Character this answer was about, or null when the answer named none. */
	@Nullable
	public String characterId()
	{
		return characterId;
	}

	public String state()
	{
		return decision.state();
	}

	/** No advice of any kind: the Character holds no Character slot. */
	public boolean inactive()
	{
		return INACTIVE.equals(decision.state());
	}

	/** The free slot's allowance is spent: sell guidance for allocated buys only. */
	public boolean exhausted()
	{
		return decision.exhausted();
	}

	/** Why an inactive Character holds no slot: {@link #UNASSIGNED}, {@link #NO_CAPACITY} or {@link #COOLDOWN}. */
	@Nullable
	public String reason()
	{
		return decision.reason();
	}

	/** When the cooldown blocking this Character's switch ends, or null when none does. */
	@Nullable
	public Long reassignmentDeadlineMs()
	{
		return decision.reassignmentDeadlineMs();
	}

	/** {@link #PAYMENT_PENDING}, {@link #PAYMENT_FAILED}, {@link #RENEWAL_GRACE}, or null when billing needs nothing. */
	@Nullable
	public String notice()
	{
		return notice == null ? null : notice.kind();
	}

	/** The renewal grace deadline, or null when the notice has none. */
	@Nullable
	public Long noticeDeadlineMs()
	{
		return notice == null ? null : notice.deadlineMs();
	}

	@Nullable
	public AccessDecision.Allowance allowance()
	{
		return allowance;
	}

	/** When the Free allowance's Usage window ends, or null when none is open or the Character is not on the free slot. */
	@Nullable
	public Long allowanceResetMs()
	{
		return allowance == null ? null : allowance.windowEndMs();
	}

	/** The Account's Character capacity, or 0 when this answer did not say. */
	public int slotCapacity()
	{
		return slotCapacity;
	}

	/** This answer, keeping {@code earlier}'s capacity when this one did not state it for the same Character. */
	public CharacterAccess orCapacityOf(@Nullable CharacterAccess earlier)
	{
		if (slotCapacity > 0 || earlier == null || earlier.slotCapacity == 0
			|| !Objects.equals(characterId, earlier.characterId))
		{
			return this;
		}
		return new CharacterAccess(characterId, decision, notice, allowance, earlier.slotCapacity);
	}
}
