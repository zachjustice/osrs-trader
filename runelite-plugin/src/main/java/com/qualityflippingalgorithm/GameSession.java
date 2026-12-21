package com.qualityflippingalgorithm;

import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import java.util.Objects;
import javax.annotation.Nullable;

/**
 * This window's game session, as one immutable value: the {@link State} the
 * login has reached and what the plugin has read of it. Transitions return
 * the next value and never touch the client, so the plugin publishes each
 * through one reference and a reader on any thread sees one consistent
 * combination.
 *
 * <p>Advice goes out only from {@link State#CHARACTER_CHECKED} with the
 * coins read. Every transition that ends a login, a world or a connection's
 * check advances {@link #check()}, so a Character check asked under an
 * earlier value cannot open the gate ({@link #characterSettled}). Leaving the
 * game context also advances {@link #contextGeneration()}, which drops
 * replies asked before it.
 *
 * <p>The validated states hold only while their account and membership stay
 * read: a membership that changes or becomes unreadable drops the login to
 * {@link State#LOGGED_IN} under a new check, and the settled value validates
 * it again for a fresh detection and check ({@link #membershipRead}).
 */
public final class GameSession
{
	public enum State
	{
		/** No login since the login screen, or since the plugin started outside the game. */
		LOGGED_OUT,
		/** In a login whose account, membership or world is not read yet (after a hop too). */
		LOGGED_IN,
		/** Account, membership and world read on a supported mode; the Character is not checked yet. */
		VALIDATED,
		/** Recording has opened the detected Character's partition for this login and connection. */
		CHARACTER_CHECKED,
		/** A mode with its own economy (seasonal, Deadman, beta). Nothing personal goes out. */
		UNSUPPORTED,
	}

	public static final long NO_ACCOUNT = -1;
	// Login and hops expose a transient zero membership varp ahead of a
	// member's paid value, so a zero counts as F2P only after it holds.
	static final int MEMBERSHIP_ZERO_WAIT_TICKS = 5;

	private static final GameSession INITIAL = new GameSession(State.LOGGED_OUT, 0, 0, NO_ACCOUNT, null, 0,
		false, false, 0, null, false, false);

	private final State state;
	private final long check;
	private final long contextGeneration;
	private final long accountHash;
	@Nullable
	private final String membership;
	private final int membershipZeroTicks;
	private final boolean goldKnown;
	// A login (or a change since the last report) whose Character is not
	// reported yet, and the ticks it has waited for a name.
	private final boolean detectionPending;
	private final int detectionTicks;
	@Nullable
	private final String detectedMembership;
	// Client-thread edge detector: whether the last GameTick had a context
	// to ask personal Quotes under.
	private final boolean liveContextKnown;
	// EDT: personal state was dropped, or a new identity connected, and
	// nothing has asked since; the next passed check asks again.
	private final boolean resumeNeeded;

	private GameSession(State state, long check, long contextGeneration, long accountHash,
		@Nullable String membership, int membershipZeroTicks, boolean goldKnown, boolean detectionPending,
		int detectionTicks, @Nullable String detectedMembership, boolean liveContextKnown, boolean resumeNeeded)
	{
		this.state = state;
		this.check = check;
		this.contextGeneration = contextGeneration;
		this.accountHash = accountHash;
		this.membership = membership;
		this.membershipZeroTicks = membershipZeroTicks;
		this.goldKnown = goldKnown;
		this.detectionPending = detectionPending;
		this.detectionTicks = detectionTicks;
		this.detectedMembership = detectedMembership;
		this.liveContextKnown = liveContextKnown;
		this.resumeNeeded = resumeNeeded;
	}

	public static GameSession initial()
	{
		return INITIAL;
	}

	public State state()
	{
		return state;
	}

	/** Advances whenever the Character becomes unchecked; a check result applies only to its own. */
	public long check()
	{
		return check;
	}

	/** Advances whenever the window retires its game context, including a membership change. */
	public long contextGeneration()
	{
		return contextGeneration;
	}

	public long accountHash()
	{
		return accountHash;
	}

	/** The settled membership signal, or null until it settles. */
	@Nullable
	public String membership()
	{
		return membership;
	}

	public boolean goldKnown()
	{
		return goldKnown;
	}

	public boolean detectionPending()
	{
		return detectionPending;
	}

	public int detectionTicks()
	{
		return detectionTicks;
	}

	@Nullable
	public String detectedMembership()
	{
		return detectedMembership;
	}

	public boolean liveContextKnown()
	{
		return liveContextKnown;
	}

	public boolean resumeNeeded()
	{
		return resumeNeeded;
	}

	public boolean isValidated()
	{
		return state == State.VALIDATED || state == State.CHARACTER_CHECKED;
	}

	/** The game side of the personal gate: a checked Character and its coins read. */
	public boolean adviceAllowed()
	{
		return state == State.CHARACTER_CHECKED && goldKnown;
	}

	/** True when {@code hash} differs from an account already observed in this login. */
	public boolean switchesAccount(long hash)
	{
		return accountHash != NO_ACCOUNT && hash != accountHash;
	}

	// --- transitions ----------------------------------------------------------

	/** A login from the login screen or a reconnect: reports its Character again under a new check. */
	public GameSession login()
	{
		return copy(state == State.LOGGED_OUT ? State.LOGGED_IN : unchecked(state), check + 1, contextGeneration,
			accountHash, membership, membershipZeroTicks, goldKnown, true, 0, null, liveContextKnown);
	}

	/** The plugin started while logged in: no login transition follows, so this is the login. */
	public GameSession startedInGame()
	{
		return copy(state == State.LOGGED_OUT ? State.LOGGED_IN : state, check, contextGeneration, accountHash,
			membership, membershipZeroTicks, goldKnown, true, 0, detectedMembership, liveContextKnown);
	}

	/** Back in the game after a hop or reconnect within this login: the world reports its Character again. */
	public GameSession rejoined()
	{
		if (state == State.LOGGED_OUT)
		{
			return this;
		}
		return copy(state, check, contextGeneration, accountHash, membership, membershipZeroTicks, goldKnown,
			true, 0, detectedMembership, liveContextKnown);
	}

	/** Left the game context within the login (a hop or lost connection): every read is retired. */
	public GameSession left()
	{
		return retired(state == State.LOGGED_OUT ? State.LOGGED_OUT : State.LOGGED_IN);
	}

	/** The login screen: the login has ended. */
	public GameSession loggedOut()
	{
		return retired(State.LOGGED_OUT);
	}

	public GameSession enteredUnsupportedMode()
	{
		return retired(State.UNSUPPORTED);
	}

	public GameSession leftUnsupportedMode()
	{
		if (state != State.UNSUPPORTED)
		{
			return this;
		}
		return copy(State.LOGGED_IN, check, contextGeneration, accountHash, membership, membershipZeroTicks,
			goldKnown, true, 0, detectedMembership, liveContextKnown);
	}

	/** Another account in the same login: the old one's reads are retired and the new one reports. */
	public GameSession accountSwitched(long hash)
	{
		GameSession left = left();
		return left.copy(left.state, left.check, left.contextGeneration, hash, null, 0, false, true, 0, null, false);
	}

	public GameSession accountRead(long hash)
	{
		return copy(state, check, contextGeneration, hash, membership, membershipZeroTicks, goldKnown,
			detectionPending, detectionTicks, detectedMembership, liveContextKnown);
	}

	/**
	 * One tick's membership varp: days remaining, or negative when it is not
	 * readable. A validated login whose membership changes must be validated
	 * and detected again. Its check and personal replies are retired while
	 * its independent account and coin reads remain.
	 */
	public GameSession membershipRead(int days)
	{
		String settled;
		int zeroTicks;
		if (days < 0)
		{
			settled = null;
			zeroTicks = 0;
		}
		else if (days > 0)
		{
			settled = CharacterDetectionRequest.MEMBER;
			zeroTicks = 0;
		}
		else
		{
			zeroTicks = membershipZeroTicks + 1;
			settled = zeroTicks >= MEMBERSHIP_ZERO_WAIT_TICKS ? CharacterDetectionRequest.F2P : null;
		}
		if (isValidated() && !Objects.equals(membership, settled))
		{
			return copy(State.LOGGED_IN, check + 1, contextGeneration + 1, accountHash, settled, zeroTicks,
				goldKnown, true, 0, detectedMembership, false).withResumeNeeded(true);
		}
		return copy(state, check, contextGeneration, accountHash, settled, zeroTicks, goldKnown, detectionPending,
			detectionTicks, detectedMembership, liveContextKnown);
	}

	/** The world is read too: a login with its account and membership read is validated. */
	public GameSession validate()
	{
		if (state != State.LOGGED_IN || accountHash == NO_ACCOUNT || membership == null)
		{
			return this;
		}
		return copy(State.VALIDATED, check, contextGeneration, accountHash, membership, membershipZeroTicks,
			goldKnown, detectionPending, detectionTicks, detectedMembership, liveContextKnown);
	}

	public GameSession goldRead()
	{
		if (goldKnown)
		{
			return this;
		}
		return copy(state, check, contextGeneration, accountHash, membership, membershipZeroTicks, true,
			detectionPending, detectionTicks, detectedMembership, liveContextKnown);
	}

	/** A new or ended connection: nothing yet says which Character's Portfolio a request would reach. */
	public GameSession characterUnchecked()
	{
		return copy(unchecked(state), check + 1, contextGeneration, accountHash, membership, membershipZeroTicks,
			goldKnown, detectionPending, detectionTicks, detectedMembership, liveContextKnown);
	}

	/**
	 * The Offer Tracker's answer for the check asked under {@code askedCheck}:
	 * only a verified partition for the current check of a validated login
	 * opens the gate.
	 */
	public GameSession characterSettled(long askedCheck, boolean verified)
	{
		if (askedCheck != check || !isValidated())
		{
			return this;
		}
		State next = verified ? State.CHARACTER_CHECKED : State.VALIDATED;
		if (next == state)
		{
			return this;
		}
		return copy(next, check, contextGeneration, accountHash, membership, membershipZeroTicks, goldKnown,
			detectionPending, detectionTicks, detectedMembership, liveContextKnown);
	}

	/** A settled membership that differs from the last one reported asks for another report. */
	public GameSession detectionDue()
	{
		if (detectedMembership == null || membership == null || membership.equals(detectedMembership))
		{
			return this;
		}
		return copy(state, check, contextGeneration, accountHash, membership, membershipZeroTicks, goldKnown, true,
			detectionTicks, detectedMembership, liveContextKnown);
	}

	public GameSession nameWaited()
	{
		return copy(state, check, contextGeneration, accountHash, membership, membershipZeroTicks, goldKnown,
			detectionPending, detectionTicks + 1, detectedMembership, liveContextKnown);
	}

	/** The pending report went out with {@code reported} membership, or null when the login reports nothing. */
	public GameSession detected(@Nullable String reported)
	{
		return copy(state, check, contextGeneration, accountHash, membership, membershipZeroTicks, goldKnown, false,
			detectionTicks, reported == null ? detectedMembership : reported, liveContextKnown);
	}

	public GameSession withLiveContextKnown(boolean known)
	{
		return copy(state, check, contextGeneration, accountHash, membership, membershipZeroTicks, goldKnown,
			detectionPending, detectionTicks, detectedMembership, known);
	}

	public GameSession withResumeNeeded(boolean needed)
	{
		return new GameSession(state, check, contextGeneration, accountHash, membership, membershipZeroTicks,
			goldKnown, detectionPending, detectionTicks, detectedMembership, liveContextKnown, needed);
	}

	/** The plugin is shutting down: the Character is unchecked and the coins unread until it starts again. */
	public GameSession stopped()
	{
		return new GameSession(unchecked(state), check + 1, contextGeneration, accountHash, membership,
			membershipZeroTicks, false, detectionPending, detectionTicks, detectedMembership, false, false);
	}

	private GameSession retired(State next)
	{
		return copy(next, check + 1, contextGeneration + 1, NO_ACCOUNT, null, 0, false, false, detectionTicks, null,
			false);
	}

	private static State unchecked(State state)
	{
		return state == State.CHARACTER_CHECKED ? State.VALIDATED : state;
	}

	private GameSession copy(State state, long check, long contextGeneration, long accountHash,
		@Nullable String membership, int membershipZeroTicks, boolean goldKnown, boolean detectionPending,
		int detectionTicks, @Nullable String detectedMembership, boolean liveContextKnown)
	{
		return new GameSession(state, check, contextGeneration, accountHash, membership, membershipZeroTicks,
			goldKnown, detectionPending, detectionTicks, detectedMembership, liveContextKnown, resumeNeeded);
	}

	@Override
	public String toString()
	{
		// No account hash: it never reaches a log.
		return "GameSession{" + state + ", check=" + check + ", membership=" + membership + ", gold=" + goldKnown + '}';
	}
}
