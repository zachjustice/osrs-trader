package com.qualityflippingalgorithm.api;

import java.util.Objects;

/**
 * The Character detection resolved for this RuneLite window's login: the
 * server's app identifier, which every Portfolio path carries, and the local
 * recording key ({@code account:<hash>}) that Offer evidence was recorded
 * under. One value holds both so a reader never pairs one login's identifier
 * with another login's key. Never persisted: a restart detects again.
 */
public final class DetectedCharacter
{
	private final String characterId;
	private final String recordingKey;

	public DetectedCharacter(String characterId, String recordingKey)
	{
		// The identifier becomes a path segment, so anything that would need
		// escaping is refused rather than encoded.
		if (characterId == null || !characterId.matches("[A-Za-z0-9_-]+") || recordingKey == null || recordingKey.isBlank())
		{
			throw new IllegalArgumentException("a detected Character and recording key are required");
		}
		this.characterId = characterId;
		this.recordingKey = recordingKey;
	}

	public String characterId()
	{
		return characterId;
	}

	public String recordingKey()
	{
		return recordingKey;
	}

	@Override
	public boolean equals(Object o)
	{
		return o instanceof DetectedCharacter && characterId.equals(((DetectedCharacter) o).characterId)
			&& recordingKey.equals(((DetectedCharacter) o).recordingKey);
	}

	@Override
	public int hashCode()
	{
		return Objects.hash(characterId, recordingKey);
	}

	@Override
	public String toString()
	{
		return "DetectedCharacter{" + characterId + "}";
	}
}
