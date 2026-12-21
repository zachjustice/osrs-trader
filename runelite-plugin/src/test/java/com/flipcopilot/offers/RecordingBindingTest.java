package com.flipcopilot.offers;

import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertSame;
import static org.junit.Assert.assertTrue;

import com.flipcopilot.auth.Scheduler;
import org.junit.Test;

public class RecordingBindingTest
{
	private static final SlotReconciliation PASS = new SlotReconciliation(null);

	@Test
	public void aLoginBoundUnderAReplacedConnectionPublishesNothing()
	{
		RecordingBinding old = RecordingBinding.connected("https://example.com", "account-a", "device-a");
		RecordingBinding current = RecordingBinding.connected("https://example.com", "account-a", "device-a");

		assertSame(current, current.recording(old.partition(), PASS));
		assertSame(current, current.busy(old.partition()));
		assertSame(current, current.failed(old.partition()));
		assertSame(RecordingBinding.DISCONNECTED, RecordingBinding.DISCONNECTED.recording(old.partition(), PASS));
		assertFalse(current.isRecording());
	}

	@Test
	public void verificationIsRecordingIntoTheBoundPartition()
	{
		RecordingBinding connected = RecordingBinding.connected("https://example.com", "account-a", "device-a");
		RecordingBinding recording = connected.recording(connected.partition(), PASS);

		assertTrue(recording.isRecordingInto(connected.partition()));
		assertSame(PASS, recording.reconciliation());
		assertSame("a second login cannot rebind a recording value", recording,
			recording.recording(connected.partition(), new SlotReconciliation(null)));
		RecordingBinding unbound = recording.unbound();
		assertFalse(unbound.isRecording());
		assertSame(connected.partition(), unbound.partition());
		assertNull(unbound.reconciliation());
	}

	@Test
	public void aSlotReadAttachesOnlyToItsRecordingAndSurvivesCompletion()
	{
		RecordingBinding connected = RecordingBinding.connected("https://example.com", "account-a", "device-a");
		RecordingBinding recording = connected.recording(connected.partition(), PASS);
		Scheduler.Cancellable read = () -> { };

		assertSame(connected, connected.withSlotRead(connected.partition(), read));
		RecordingBinding reading = recording.withSlotRead(connected.partition(), read);
		assertSame(read, reading.slotRead());
		assertSame(reading, reading.reconciled(new SlotReconciliation(null)));
		RecordingBinding reconciled = reading.reconciled(PASS);
		assertTrue(reconciled.isRecording());
		assertNull(reconciled.reconciliation());
		assertSame(read, reconciled.slotRead());
		assertNull(reading.unbound().slotRead());
	}
}
