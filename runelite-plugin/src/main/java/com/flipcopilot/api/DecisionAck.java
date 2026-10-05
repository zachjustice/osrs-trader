package com.flipcopilot.api;

import javax.annotation.Nullable;

/**
 * The 200 body of POST /api/decisions: {@code {"recorded": bool}}. True is the
 * first use of a decision_id; false is an identical retry of one already
 * stored. Both mean the Decision is durable.
 */
public class DecisionAck
{
	@Nullable
	private Boolean recorded;

	boolean isComplete()
	{
		return recorded != null;
	}

	public boolean isRecorded()
	{
		return recorded;
	}
}
