package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/** The server's current Character policy result on an advice response or Character. */
public final class AccessDecision
{
	private String state;
	@Nullable
	private String reason;
	@SerializedName("reassignment_deadline_ms")
	@Nullable
	private Long reassignmentDeadlineMs;

	/** The free slot's state once its Account's Usage window holds the whole Free allowance: sell guidance only. */
	public static final String FREE_EXHAUSTED = "free_exhausted";

	public String state() { return state; }
	public boolean exhausted() { return FREE_EXHAUSTED.equals(state); }
	@Nullable public String reason() { return reason; }
	@Nullable public Long reassignmentDeadlineMs() { return reassignmentDeadlineMs; }

	public static final class Allowance
	{
		private int uses;
		private int limit;
		@SerializedName("window_end_ms")
		@Nullable private Long windowEndMs;
		public int uses() { return uses; }
		public int limit() { return limit; }
		@Nullable public Long windowEndMs() { return windowEndMs; }
	}

	public static final class BillingNotice
	{
		private String kind;
		@SerializedName("deadline_ms")
		@Nullable private Long deadlineMs;
		public String kind() { return kind; }
		@Nullable public Long deadlineMs() { return deadlineMs; }
	}
}
