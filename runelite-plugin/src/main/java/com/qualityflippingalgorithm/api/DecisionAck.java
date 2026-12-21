package com.qualityflippingalgorithm.api;

import com.google.gson.annotations.SerializedName;
import javax.annotation.Nullable;

/**
 * The 200 body of POST .../decisions: {@code {"character_id": string,
 * "recorded": bool}}. True is the first use of a decision_id; false is an
 * identical retry of one already stored. Both mean the Decision is durable.
 */
public class DecisionAck
{
	@SerializedName("character_id")
	@Nullable
	private String characterId;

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
