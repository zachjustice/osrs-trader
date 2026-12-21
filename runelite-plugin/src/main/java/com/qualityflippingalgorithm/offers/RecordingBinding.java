package com.qualityflippingalgorithm.offers;

import com.qualityflippingalgorithm.auth.Scheduler;
import java.util.Objects;
import javax.annotation.Nullable;

/**
 * The connected identity's partition and how far this login has bound it, as
 * one immutable value. {@link OfferTracker} publishes each value through one
 * reference, so a reader on any thread sees a partition, its phase and its
 * login together. Verification is {@link Phase#RECORDING}, never a
 * separate flag, so no reader sees a verified Character without the partition
 * it was verified for.
 *
 * <p>Each {@link #connected} value names a new partition instance. A reply
 * asked under one applies only while the current value holds that instance
 * and the same login.
 */
final class RecordingBinding
{
	enum Phase
	{
		/** No connected identity: nothing is recorded or delivered. */
		DISCONNECTED,
		/** Connected; no login has bound the detected Character's partition yet. */
		CONNECTED,
		/** The worker is opening the partition. */
		OPENING,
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
	// Each login owns independent worker state.
	@Nullable
	private final OfferRecording login;
	// The login's slot read, cancelled by whatever replaces this value.
	@Nullable
	private final Scheduler.Cancellable slotRead;

	private RecordingBinding(Phase phase, @Nullable String[] partition,
		@Nullable OfferRecording login, @Nullable Scheduler.Cancellable slotRead)
	{
		this.phase = phase;
		this.partition = partition;
		this.login = login;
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
	OfferRecording login()
	{
		return login;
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

	RecordingBinding opening(OfferRecording recording)
	{
		return partition == null ? this : new RecordingBinding(Phase.OPENING, partition, recording, null);
	}

	RecordingBinding opened(OfferRecording recording)
	{
		return phase == Phase.OPENING && login == recording
			? new RecordingBinding(Phase.RECORDING, partition, login, null) : this;
	}

	RecordingBinding busy(OfferRecording recording)
	{
		return login == recording ? new RecordingBinding(Phase.BUSY, partition, null, null) : this;
	}

	RecordingBinding failed(OfferRecording recording)
	{
		return login == recording ? new RecordingBinding(Phase.FAILED, partition, null, null) : this;
	}

	RecordingBinding withSlotRead(OfferRecording recording, Scheduler.Cancellable read)
	{
		return isRecording() && login == recording ? new RecordingBinding(phase, partition, login, read) : this;
	}
}
