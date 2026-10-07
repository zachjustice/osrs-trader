package com.flipcopilot.offers;

import com.google.gson.Gson;
import com.google.gson.JsonSyntaxException;
import com.google.gson.reflect.TypeToken;
import java.io.IOException;
import java.io.Reader;
import java.io.Writer;
import java.lang.reflect.Type;
import java.nio.channels.FileChannel;
import java.nio.charset.StandardCharsets;
import java.nio.file.AtomicMoveNotSupportedException;
import java.nio.file.Files;
import java.nio.file.Path;
import java.nio.file.StandardCopyOption;
import java.nio.file.StandardOpenOption;
import java.util.HashMap;
import java.util.Map;

/** Durable high-water marks that keep each offer's sequence increasing after acknowledged events leave the outbox. */
public class OfferObservationSequences
{
	private static final String FILE_NAME = "offer-observation-sequences.json";
	private static final Type MAP_TYPE = new TypeToken<Map<String, Long>>() { }.getType();
	private final Gson gson = new Gson();

	public static Path defaultPath()
	{
		return OfferHistoryFile.runeliteDir().resolve(FILE_NAME);
	}

	public Map<String, Long> load(Path path) throws IOException
	{
		if (!Files.exists(path))
		{
			return new HashMap<>();
		}
		try (Reader reader = Files.newBufferedReader(path, StandardCharsets.UTF_8))
		{
			Map<String, Long> parsed = gson.fromJson(reader, MAP_TYPE);
			return parsed == null ? new HashMap<>() : new HashMap<>(parsed);
		}
		catch (JsonSyntaxException e)
		{
			throw new IOException("invalid observation sequence file", e);
		}
	}

	public void write(Path path, Map<String, Long> sequences) throws IOException
	{
		Files.createDirectories(path.getParent());
		Path tmp = Files.createTempFile(path.getParent(), "offer-observation-sequences", ".json.tmp");
		try
		{
			try (Writer writer = Files.newBufferedWriter(tmp, StandardCharsets.UTF_8))
			{
				gson.toJson(sequences, MAP_TYPE, writer);
			}
			try (FileChannel channel = FileChannel.open(tmp, StandardOpenOption.WRITE))
			{
				channel.force(true);
			}
			try
			{
				Files.move(tmp, path, StandardCopyOption.REPLACE_EXISTING, StandardCopyOption.ATOMIC_MOVE);
			}
			catch (AtomicMoveNotSupportedException e)
			{
				Files.move(tmp, path, StandardCopyOption.REPLACE_EXISTING);
			}
			OfferObservationOutbox.forceDirectory(path.getParent());
		}
		finally
		{
			Files.deleteIfExists(tmp);
		}
	}
}
