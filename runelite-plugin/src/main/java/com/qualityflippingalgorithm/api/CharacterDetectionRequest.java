package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/**
 * The strict body of POST /api/character-detections
 * (internal/tradelog/web/character_detections_api.go): exactly
 * {@code account_hash}, {@code profile_type}, {@code display_name} and
 * {@code membership}. The Account and Linked device are the bearer's; the body
 * names neither.
 *
 * The account hash is the Character's binding, never a label: it travels as
 * the canonical decimal string of the Java long (a JavaScript client cannot
 * hold every long as a number), and {@link #toString} never shows it. Only
 * the ordinary game is detected, so the profile type is always standard.
 * {@code display_name} is sent as null, not omitted, when no name is readable.
 */
public final class CharacterDetectionRequest
{
	public static final String STANDARD = "standard";
	public static final String MEMBER = "member";
	public static final String F2P = "f2p";
	public static final String UNKNOWN = "unknown";

	@SerializedName("account_hash")
	private final String accountHash;
	@SerializedName("profile_type")
	private final String profileType = STANDARD;
	@SerializedName("display_name")
	@Nullable
	private final String displayName;
	private final String membership;

	public CharacterDetectionRequest(long accountHash, @Nullable String displayName, String membership)
	{
		if (accountHash == -1)
		{
			throw new IllegalArgumentException("the account hash is unavailable");
		}
		if (!MEMBER.equals(membership) && !F2P.equals(membership) && !UNKNOWN.equals(membership))
		{
			throw new IllegalArgumentException("membership must be member, f2p or unknown");
		}
		this.accountHash = Long.toString(accountHash);
		this.displayName = displayName == null || displayName.isBlank() ? null : displayName.strip();
		this.membership = membership;
	}

	@Nullable
	public String displayName()
	{
		return displayName;
	}

	public String membership()
	{
		return membership;
	}

	/**
	 * The key Offer evidence is recorded under for an account hash. Recording
	 * and delivery both spell it here: if they disagreed, every delivery pass
	 * would wait for a Character that never matches.
	 */
	public static String recordingKey(long accountHash)
	{
		return "account:" + accountHash;
	}

	/** The key this login's Offer evidence is recorded under. */
	public String recordingKey()
	{
		return recordingKey(Long.parseLong(accountHash));
	}

	/** True when both describe one observation of one Character. */
	public boolean sameAs(CharacterDetectionRequest other)
	{
		return other != null && accountHash.equals(other.accountHash)
			&& java.util.Objects.equals(displayName, other.displayName) && membership.equals(other.membership);
	}

	/** True when both name the same Character binding, whatever its label or membership. */
	public boolean sameCharacter(CharacterDetectionRequest other)
	{
		return other != null && accountHash.equals(other.accountHash);
	}

	@Override
	public String toString()
	{
		return "CharacterDetectionRequest{membership=" + membership + "}";
	}
}
