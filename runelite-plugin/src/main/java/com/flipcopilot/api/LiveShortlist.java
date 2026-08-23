package com.flipcopilot.api;

import com.google.gson.annotations.SerializedName;
import java.util.Collections;
import java.util.List;
import javax.annotation.Nullable;

/**
 * Mirrors GET /api/live-shortlist's response shape in
 * internal/tradelog/web/shortlist.go (`liveShortlistState`) -- the
 * background scheduler's latest cached shortlist. GET /api/recommendations
 * (FlipApiClient.fetchRecommendations) returns the identical shape, re-fit
 * against the caller's own gold/skip/holding instead of the server's
 * liveGold, so this same class deserializes both. `runId`/`generatedAt` are
 * null and `items` is empty until the server's first scheduler tick lands.
 */
public class LiveShortlist
{
	@SerializedName("run_id")
	@Nullable
	private Long runId;

	@SerializedName("generated_at")
	@Nullable
	private Double generatedAt;

	@Nullable
	private List<ShortlistItem> items;

	@SerializedName("remaining_slots")
	@Nullable
	private Integer remainingSlots;

	@Nullable
	public Long getRunId()
	{
		return runId;
	}

	@Nullable
	public Double getGeneratedAt()
	{
		return generatedAt;
	}

	public List<ShortlistItem> getItems()
	{
		return items != null ? items : Collections.emptyList();
	}

	/** Null (not yet resolved by the scheduler) reads as slots available, so callers don't show "all slots filled" prematurely. */
	public int getRemainingSlots()
	{
		return remainingSlots != null ? remainingSlots : Integer.MAX_VALUE;
	}
}
