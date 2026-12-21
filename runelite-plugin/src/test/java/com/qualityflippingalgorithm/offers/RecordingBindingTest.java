package com.qualityflippingalgorithm.offers;

import static net.runelite.http.api.RuneLiteAPI.GSON;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.auth.Scheduler;
import org.junit.Test;

public class RecordingBindingTest
{
	private static final OfferRecording PASS = new OfferRecording(GSON, null);

	@Test
	public void aLoginBoundUnderAReplacedConnectionPublishesNothing()
	{
		OfferRecording replacement = new OfferRecording(GSON, null);
		RecordingBinding current = RecordingBinding.connected("https://example.com", "account-a", "device-a").opening(replacement);

		assertSame(current, current.opened(PASS));
		assertSame(current, current.busy(PASS));
		assertSame(current, current.failed(PASS));
		assertSame(RecordingBinding.DISCONNECTED, RecordingBinding.DISCONNECTED.opened(PASS));
		assertFalse(current.isRecording());
	}

	@Test
	public void verificationIsRecordingIntoTheBoundPartition()
	{
		RecordingBinding connected = RecordingBinding.connected("https://example.com", "account-a", "device-a");
		RecordingBinding recording = connected.opening(PASS).opened(PASS);

		assertTrue(recording.isRecording());
		assertSame(connected.partition(), recording.partition());
		assertSame(PASS, recording.login());
		assertSame("a second login cannot rebind a recording value", recording,
			recording.opened(new OfferRecording(GSON, null)));
		RecordingBinding unbound = recording.unbound();
		assertFalse(unbound.isRecording());
		assertSame(connected.partition(), unbound.partition());
		assertNull(unbound.login());
	}

	@Test
	public void aSlotReadAttachesOnlyToItsRecording()
	{
		RecordingBinding connected = RecordingBinding.connected("https://example.com", "account-a", "device-a");
		RecordingBinding recording = connected.opening(PASS).opened(PASS);
		Scheduler.Cancellable read = () -> { };

		assertSame(connected, connected.withSlotRead(PASS, read));
		RecordingBinding reading = recording.withSlotRead(PASS, read);
		assertSame(read, reading.slotRead());
		assertNull(reading.unbound().slotRead());
	}
}
