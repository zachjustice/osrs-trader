package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/**
 * The 200 body of POST /api/character-detections: what the server resolved
 * the logged-in Character to inside the bearer's Account. {@code character} is
 * null exactly when confirmation is needed, and {@code connection_handle} is
 * set exactly then: it names the pending connection the website confirms.
 * {@code website_path} is null exactly when access is usable, and is a path on
 * the connected origin, never an absolute URL; for a confirmation it is the
 * page that confirms this Character and already carries the handle.
 */
public final class CharacterDetection
{
	public static final String ASSIGNED = "assigned";
	public static final String INACTIVE = "inactive";
	public static final String CONFIRMATION_NEEDED = "confirmation_needed";
	/** An inactive Character's access when every Character slot is assigned to another Character. */
	public static final String NO_CAPACITY = "no_capacity";
	/**
	 * An inactive Character's access when the only open Character slots wait on
	 * a Reassignment cooldown; {@code reassignment_deadline_ms} says until when.
	 */
	public static final String COOLDOWN = "cooldown";

	private String outcome;
	@Nullable
	private Character character;
	@SerializedName("connection_handle")
	@Nullable
	private String connectionHandle;
	@SerializedName("website_path")
	@Nullable
	private String websitePath;

	public String outcome()
	{
		return outcome;
	}

	@Nullable
	public Character character()
	{
		return character;
	}

	@Nullable
	public String connectionHandle()
	{
		return connectionHandle;
	}

	@Nullable
	public String websitePath()
	{
		return websitePath;
	}

	/** The linked Character. It carries no account hash. */
	public static final class Character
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
		@SerializedName("character_id")
		private String characterId;
		@SerializedName("display_label")
		private String displayLabel;
		@SerializedName("is_primary")
		private boolean primary;
		@SerializedName("linked_at_ms")
		private long linkedAtMs;
		private String membership;
		@SerializedName("membership_observed_at_ms")
		@Nullable
		private Long membershipObservedAtMs;
		private String access;
		@SerializedName("slot_kind")
		@Nullable
		private String slotKind;
		@SerializedName("reassignment_deadline_ms")
		@Nullable
		private Long reassignmentDeadlineMs;
		@SerializedName("slot_capacity")
		private int slotCapacity;

		/** How many Character slots the Account holds: its free one, or the purchased ones that replace it. */
		public int slotCapacity()
		{
			return slotCapacity;
		}

		/** The Character's access as this answer states it, or null when it carries no decision. */
		@Nullable
		public CharacterAccess currentAccess()
		{
			return accessDecision == null ? null
				: new CharacterAccess(characterId, accessDecision, billingNotice, allowance, slotCapacity);
		}

		public String characterId()
		{
			return characterId;
		}

		public String displayLabel()
		{
			return displayLabel;
		}

		public boolean primary()
		{
			return primary;
		}

		public String access()
		{
			return access;
		}

		public String membership()
		{
			return membership;
		}

		/** When a running Reassignment cooldown blocks a switch, or null when none applies. */
		@Nullable
		public Long reassignmentDeadlineMs()
		{
			return reassignmentDeadlineMs;
		}
	}
}
