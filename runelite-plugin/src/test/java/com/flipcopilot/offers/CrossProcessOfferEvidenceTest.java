package com.flipcopilot.offers;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNotNull;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.google.gson.Gson;
import com.google.gson.JsonObject;
import java.io.BufferedReader;
import java.io.InputStreamReader;
import java.nio.charset.StandardCharsets;
import java.nio.file.Files;
import java.nio.file.Path;
import java.util.ArrayList;
import java.util.Collections;
import java.util.HashMap;
import java.util.HashSet;
import java.util.List;
import java.util.Map;
import java.util.Random;
import java.util.Set;
import java.util.concurrent.TimeUnit;
import net.runelite.client.util.Filepath;
import org.junit.After;
import org.junit.Before;
import org.junit.Rule;
import org.junit.Test;
import org.junit.rules.TemporaryFolder;

/**
 * One Character partition shared by separate RuneLite processes, with real
 * JVMs ({@link OfferEvidencePeer}) on one temporary directory: recorders
 * appending through the real Offer Tracker while a deliverer reads batches and
 * removes acknowledged IDs, processes killed at any moment, deaths at the
 * append/checkpoint and removal boundaries, and the delivery lease. Every
 * event a recorder reported durable survives, none is repeated, only the
 * IDs an acknowledgement named leave the queue, and the sequence checkpoint
 * stays readable and covers every sequence before its event can leave.
 */
public class CrossProcessOfferEvidenceTest
{
	private static final Gson GSON = new Gson();

	@Rule
	public final TemporaryFolder temp = new TemporaryFolder();

	private final List<Process> started = new ArrayList<>();
	private final OfferObservationOutbox outbox = new OfferObservationOutbox();
	private Filepath root;
	private Path barrier;
	private PartitionedOfferEvidence.Partition partition;

	@Before
	public void setUp() throws Exception
	{
		root = Filepath.Unchecked.getRooted(temp.getRoot().toPath()).joinSegment("offers");
		barrier = temp.getRoot().toPath().resolve("start");
		PartitionedOfferEvidence evidence = new PartitionedOfferEvidence(root, id -> "");
		evidence.connected(OfferEvidencePeer.ORIGIN, OfferEvidencePeer.ACCOUNT);
		assertTrue(evidence.login(OfferEvidencePeer.CHARACTER));
		evidence.logout();
		partition = OfferEvidencePeer.partition(root);
	}

	@After
	public void tearDown()
	{
		for (Process process : started)
		{
			process.destroyForcibly();
		}
	}

	@Test
	public void twoRecordersAndADelivererOnOnePartitionLoseAndRepeatNothing() throws Exception
	{
		Path removedLog = temp.getRoot().toPath().resolve("removed.txt");
		Path startRecording = temp.getRoot().toPath().resolve("record");
		Peer first = peer("record", "1000", "60", startRecording.toString());
		Peer second = peer("record", "2000", "60", startRecording.toString());
		Peer deliverer = peer("acknowledge", "100", removedLog.toString());
		Files.createFile(barrier);
		// A Character cannot have two game sessions. A login that lands while the other recorder holds an
		// open Offer departs it, and that recorder's own collection then departs it again: a duplicate
		// departure Observation. Finish both synthetic logins before either records.
		first.awaitLine("READY"::equals);
		second.awaitLine("READY"::equals);
		Files.createFile(startRecording);
		first.exits(0);
		second.exits(0);
		deliverer.exits(0);

		Map<String, Recorded> removed = removedEvents(removedLog);
		Map<String, Recorded> queued = queuedEvents();
		assertEquals("the deliverer removed exactly what it named", 100, removed.size());
		for (String id : removed.keySet())
		{
			assertFalse("a removed event is gone from the queue", queued.containsKey(id));
		}
		Map<String, Recorded> all = new HashMap<>(queued);
		all.putAll(removed);
		assertEquals("every observation of both recorders, once", 2 * 60 * 2, all.size());
		Map<Integer, Integer> perItem = new HashMap<>();
		Set<String> sequences = new HashSet<>();
		for (Recorded event : all.values())
		{
			perItem.merge(event.itemId, 1, Integer::sum);
			assertTrue("no sequence is used twice", sequences.add(event.offerUuid + "#" + event.seq));
		}
		for (int i = 0; i < 60; i++)
		{
			assertEquals(Integer.valueOf(2), perItem.get(1000 + i));
			assertEquals(Integer.valueOf(2), perItem.get(2000 + i));
		}
		assertCheckpointCovers(all.values());
		assertRestartRecovers();
	}

	@Test
	public void processesKilledAtAnyMomentKeepEveryReportedEventAndReadableFiles() throws Exception
	{
		Random random = new Random(312);
		Map<String, Recorded> removed = new HashMap<>();
		List<Integer> reported = new ArrayList<>();
		for (int round = 0; round < 5; round++)
		{
			Path removedLog = temp.getRoot().toPath().resolve("removed-" + round + ".txt");
			Path roundBarrier = temp.getRoot().toPath().resolve("start-" + round);
			Peer recorder = peer(roundBarrier, "record", String.valueOf(10_000 * (round + 1)), "400");
			Peer deliverer = peer(roundBarrier, "acknowledge", "1000000", removedLog.toString());
			Files.createFile(roundBarrier);
			recorder.awaitLine(line -> line.startsWith("RECORDED"));
			Thread.sleep(20 + random.nextInt(200));
			recorder.process.destroyForcibly();
			deliverer.process.destroyForcibly();
			recorder.process.waitFor(30, TimeUnit.SECONDS);
			deliverer.process.waitFor(30, TimeUnit.SECONDS);
			for (String line : recorder.lines())
			{
				if (line.startsWith("RECORDED "))
				{
					reported.add(Integer.parseInt(line.substring("RECORDED ".length())));
				}
			}
			removed.putAll(removedEvents(removedLog));

			// An event leaves only once the checkpoint covers it. A death between an
			// append and its checkpoint leaves one uncovered queued event, which the
			// next process to open the partition covers before anything else.
			Map<String, Recorded> all = new HashMap<>(removed);
			all.putAll(queuedEvents());
			assertCheckpointCovers(removed.values());
			assertRestartRecovers();
			assertCheckpointCovers(all.values());
			Map<Integer, Integer> perItem = new HashMap<>();
			Map<String, String> bySequence = new HashMap<>();
			for (Map.Entry<String, Recorded> event : all.entrySet())
			{
				perItem.merge(event.getValue().itemId, 1, Integer::sum);
				String previous = bySequence.put(event.getValue().offerUuid + "#" + event.getValue().seq,
					event.getKey());
				assertTrue("no sequence names two events", previous == null || previous.equals(event.getKey()));
			}
			for (int item : reported)
			{
				assertEquals("both durable events of item " + item + " survive", Integer.valueOf(2),
					perItem.get(item));
			}
		}
		assertFalse("the recorders got some way before each death", reported.isEmpty());
	}

	@Test
	public void aDeathBetweenAnAppendAndItsCheckpointIsRepairedBeforeTheEventCanLeave() throws Exception
	{
		Peer crash = peer("append-then-crash", "offer-x", "7");
		Files.createFile(barrier);
		crash.exits(9);
		assertEquals("event-offer-x-7", outbox.readAll(partition.outbox).get(0).observation.eventId);
		assertNull("the checkpoint was never written", checkpoint().get("offer-x"));

		// A deliverer covers the sequence under the lock before anything is acknowledged.
		try (OfferObservationOutbox.PartitionLock ignored = OfferObservationOutbox.lock(partition.outbox.getParent()))
		{
			partition.coverSequences(outbox.readAll(partition.outbox));
		}
		assertEquals(Long.valueOf(7), checkpoint().get("offer-x"));

		Path removeBarrier = temp.getRoot().toPath().resolve("remove");
		Peer acknowledged = peer(removeBarrier, "remove-then-crash");
		Files.createFile(removeBarrier);
		acknowledged.exits(9);
		assertTrue(outbox.readAll(partition.outbox).isEmpty());
		assertRestartRecovers();
		assertEquals("the sequence outlives its event", Long.valueOf(7), checkpoint().get("offer-x"));
	}

	@Test
	public void aRestartAfterADeathBetweenAnAppendAndItsCheckpointRepairsTheCheckpoint() throws Exception
	{
		Peer crash = peer("append-then-crash", "offer-y", "3");
		Files.createFile(barrier);
		crash.exits(9);
		assertNull(checkpoint().get("offer-y"));

		assertRestartRecovers();

		assertEquals(Long.valueOf(3), checkpoint().get("offer-y"));
		assertEquals(1, outbox.readAll(partition.outbox).size());
	}

	@Test
	public void anotherProcessCannotSendThePartitionsBatchWhileOneIsInFlight() throws Exception
	{
		Path release = temp.getRoot().toPath().resolve("release");
		Peer holder = peer("hold-lease", Filepath.Unchecked.getPath(partition.outbox.getParent()).toString(), release.toString());
		Files.createFile(barrier);
		holder.awaitLine("HELD"::equals);

		Peer competitor = peer("probe-lease");
		competitor.exits(0);
		assertNull("not this process either", OfferObservationOutbox.tryDeliveryLease(partition.outbox.getParent()));

		Files.createFile(release);
		holder.exits(0);
		try (OfferObservationOutbox.DeliveryLease lease =
			OfferObservationOutbox.tryDeliveryLease(partition.outbox.getParent()))
		{
			assertNotNull("the lease is free once its holder is done", lease);
		}
	}

	// --- helpers ------------------------------------------------------------------

	/** One queued or removed observation, as the checks need it. */
	private static final class Recorded
	{
		final String offerUuid;
		final long seq;
		final int itemId;

		Recorded(String offerUuid, long seq, int itemId)
		{
			this.offerUuid = offerUuid;
			this.seq = seq;
			this.itemId = itemId;
		}
	}

	private Map<String, Recorded> queuedEvents() throws Exception
	{
		Map<String, Recorded> events = new HashMap<>();
		for (OfferObservationOutbox.PendingEvent event : outbox.readAll(partition.outbox))
		{
			assertTrue("every queued event belongs to the partition", partition.owns(event));
			assertNull("no event is queued twice", events.put(event.observation.eventId,
				new Recorded(event.observation.offerUuid, event.observation.offerSeq, event.parent.itemId)));
		}
		return events;
	}

	private static Map<String, Recorded> removedEvents(Path log) throws Exception
	{
		Map<String, Recorded> events = new HashMap<>();
		if (!Files.exists(log))
		{
			return events;
		}
		for (String line : Files.readAllLines(log, StandardCharsets.UTF_8))
		{
			String[] fields = line.split(" ");
			if (fields.length == 4)
			{
				events.put(fields[0], new Recorded(fields[1], Long.parseLong(fields[2]), Integer.parseInt(fields[3])));
			}
		}
		return events;
	}

	private Map<String, Long> checkpoint() throws Exception
	{
		JsonObject saved = GSON.fromJson(Files.readString(Filepath.Unchecked.getPath(partition.outbox).resolveSibling(
			"offer-observation-sequences.json")), JsonObject.class);
		Map<String, Long> sequences = new HashMap<>();
		saved.getAsJsonObject("sequences").entrySet()
			.forEach(entry -> sequences.put(entry.getKey(), entry.getValue().getAsLong()));
		return sequences;
	}

	private void assertCheckpointCovers(Iterable<Recorded> events) throws Exception
	{
		Map<String, Long> saved = checkpoint();
		for (Recorded event : events)
		{
			Long covered = saved.get(event.offerUuid);
			assertTrue("the checkpoint covers " + event.offerUuid + "#" + event.seq,
				covered != null && covered >= event.seq);
		}
	}

	/** A fresh process opens the partition from what is on disk. */
	private void assertRestartRecovers() throws Exception
	{
		PartitionedOfferEvidence restarted = new PartitionedOfferEvidence(root, id -> "");
		restarted.connected(OfferEvidencePeer.ORIGIN, OfferEvidencePeer.ACCOUNT);
		assertTrue(restarted.login(OfferEvidencePeer.CHARACTER));
		restarted.logout();
	}

	private Peer peer(String mode, String... args) throws Exception
	{
		return peer(barrier, mode, args);
	}

	private Peer peer(Path start, String mode, String... args) throws Exception
	{
		List<String> command = new ArrayList<>(List.of(Path.of(System.getProperty("java.home"), "bin", "java").toString(),
			"-cp", System.getProperty("java.class.path"), OfferEvidencePeer.class.getName(), Filepath.Unchecked.getPath(root).toString(), mode,
			start.toString()));
		Collections.addAll(command, args);
		Process process = new ProcessBuilder(command).redirectErrorStream(true).start();
		started.add(process);
		return new Peer(process);
	}

	/** A started peer and every line it has written so far. */
	private static final class Peer
	{
		final Process process;
		private final List<String> lines = Collections.synchronizedList(new ArrayList<>());
		private final Thread reader;

		Peer(Process process)
		{
			this.process = process;
			reader = new Thread(() -> {
				try (BufferedReader output = new BufferedReader(new InputStreamReader(process.getInputStream(),
					StandardCharsets.UTF_8)))
				{
					for (String line; (line = output.readLine()) != null; )
					{
						lines.add(line);
					}
				}
				catch (Exception ignored)
				{
					// The process died mid-line; what it wrote before stays.
				}
			});
			reader.setDaemon(true);
			reader.start();
		}

		void exits(int code) throws Exception
		{
			assertTrue("peer timed out", process.waitFor(60, TimeUnit.SECONDS));
			reader.join(5_000);
			assertEquals(String.join("\n", lines), code, process.exitValue());
		}

		void awaitLine(java.util.function.Predicate<String> wanted) throws Exception
		{
			long deadline = System.nanoTime() + TimeUnit.SECONDS.toNanos(30);
			while (true)
			{
				synchronized (lines)
				{
					if (lines.stream().anyMatch(wanted))
					{
						return;
					}
				}
				assertTrue("peer never wrote the line: " + lines, System.nanoTime() < deadline && process.isAlive());
				Thread.sleep(1);
			}
		}

		List<String> lines() throws Exception
		{
			reader.join(5_000);
			synchronized (lines)
			{
				return new ArrayList<>(lines);
			}
		}
	}
}
