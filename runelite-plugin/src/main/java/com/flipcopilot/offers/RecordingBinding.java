package com.flipcopilot.offers;

import com.flipcopilot.auth.Scheduler;
import java.util.Objects;
import javax.annotation.Nullable;

/**
 * The connected identity's partition and how far this login has bound it, as
 * one immutable value. {@link OfferTracker} publishes each value through one
 * reference, so a reader on any thread sees a partition, its phase and its
 * reconciliation together. Verification is {@link Phase#RECORDING}, never a
 * separate flag, so no reader sees a verified Character without the partition
 * it was verified for.
 *
 * <p>Each {@link #connected} value names a new partition instance. A reply
 * asked under one applies only while the current value holds that instance
 * (and, for a reconciliation step, that pass).
 */
final class RecordingBinding
{
	enum Phase
	{
		/** No connected identity: nothing is recorded or delivered. */
		DISCONNECTED,
		/** Connected; no login has bound the detected Character's partition yet. */
		CONNECTED,
		/** This login records into the partition: the Character is verified. */
		RECORDING,
		/** Another process was creating the Account's partition marker; the Plugin retries while this login is current. */
		BUSY,
		/** The partition could not be bound for this login. */
		FAILED,
	}

	static final RecordingBinding DISCONNECTED = new RecordingBinding(Phase.DISCONNECTED, null, null, null);

	private final Phase phase;
	// {origin, userId, deviceId}; null only while disconnected.
	@Nullable
	private final String[] partition;
	// The login's reconciliation while it is in progress; client-thread-only.
	@Nullable
	private final SlotReconciliation reconciliation;
	// The login's slot read, cancelled by whatever replaces this value.
	@Nullable
	private final Scheduler.Cancellable slotRead;

	private RecordingBinding(Phase phase, @Nullable String[] partition,
		@Nullable SlotReconciliation reconciliation, @Nullable Scheduler.Cancellable slotRead)
	{
		this.phase = phase;
		this.partition = partition;
		this.reconciliation = reconciliation;
		this.slotRead = slotRead;
	}

	static RecordingBinding connected(String origin, String userId, String deviceId)
	{
		return new RecordingBinding(Phase.CONNECTED, new String[]{origin, userId, deviceId}, null, null);
	}

	Phase phase()
	{
		return phase;
	}

	@Nullable
	String[] partition()
	{
		return partition;
	}

	@Nullable
	SlotReconciliation reconciliation()
	{
		return reconciliation;
	}

	@Nullable
	Scheduler.Cancellable slotRead()
	{
		return slotRead;
	}

	boolean isRecording()
	{
		return phase == Phase.RECORDING;
	}

	/** Recording into exactly this partition instance. */
	boolean isRecordingInto(String[] partition)
	{
		return phase == Phase.RECORDING && this.partition == partition;
	}

	boolean isConnectedAs(String origin, String userId, String deviceId)
	{
		return partition != null && Objects.equals(partition[0], origin)
			&& Objects.equals(partition[1], userId) && Objects.equals(partition[2], deviceId);
	}

	/** The login's binding ends: back to the bare connection, if any. */
	RecordingBinding unbound()
	{
		return partition == null ? DISCONNECTED : new RecordingBinding(Phase.CONNECTED, partition, null, null);
	}

	/** From the bare connection of {@code partition} only, so a login bound under a replaced identity publishes nothing. */
	RecordingBinding recording(String[] partition, SlotReconciliation pass)
	{
		return bound(partition, Phase.RECORDING, pass);
	}

	RecordingBinding busy(String[] partition)
	{
		return bound(partition, Phase.BUSY, null);
	}

	RecordingBinding failed(String[] partition)
	{
		return bound(partition, Phase.FAILED, null);
	}

	private RecordingBinding bound(String[] partition, Phase next, @Nullable SlotReconciliation pass)
	{
		if (phase != Phase.CONNECTED || this.partition != partition)
		{
			return this;
		}
		return new RecordingBinding(next, partition, pass, null);
	}

	/** Attaches {@code read} to the login still recording into {@code partition}. */
	RecordingBinding withSlotRead(String[] partition, Scheduler.Cancellable read)
	{
		return isRecordingInto(partition) ? new RecordingBinding(phase, partition, reconciliation, read) : this;
	}

	/** {@code pass} completed; recording goes on. */
	RecordingBinding reconciled(SlotReconciliation pass)
	{
		return reconciliation == pass && pass != null ? new RecordingBinding(phase, partition, null, slotRead) : this;
	}
}
