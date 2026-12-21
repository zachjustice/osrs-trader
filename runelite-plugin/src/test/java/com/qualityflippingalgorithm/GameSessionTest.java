package com.qualityflippingalgorithm;

import static org.junit.Assert.assertEquals;
import static org.junit.Assert.assertFalse;
import static org.junit.Assert.assertNull;
import static org.junit.Assert.assertTrue;

import com.qualityflippingalgorithm.GameSession.State;
import com.qualityflippingalgorithm.api.CharacterDetectionRequest;
import org.junit.Test;

public class GameSessionTest
{
	private static final long HASH_A = 1001;
	private static final long HASH_B = 2002;

	/** A login read in full and checked: the only state advice may go out from. */
	private static GameSession checked()
	{
		GameSession s = validated(GameSession.initial().login(), HASH_A);
		return s.characterSettled(s.check(), true);
	}

	private static GameSession validated(GameSession s, long hash)
	{
		return s.accountRead(hash).membershipRead(14).goldRead().validate();
	}

	@Test
	public void aLoginIsReadThenValidatedThenChecked()
	{
		GameSession s = GameSession.initial();
		assertEquals(State.LOGGED_OUT, s.state());
		s = s.login();
		assertEquals(State.LOGGED_IN, s.state());
		assertTrue("a login reports its Character", s.detectionPending());
		assertEquals("nothing read yet", State.LOGGED_IN, s.validate().state());
		s = s.accountRead(HASH_A).membershipRead(14).validate();
		assertEquals(State.VALIDATED, s.state());
		s = s.characterSettled(s.check(), true);
		assertEquals(State.CHARACTER_CHECKED, s.state());
	}

	@Test
	public void aLoginUnchecksTheCharacter()
	{
		GameSession s = checked();
		GameSession next = s.login();
		assertEquals(State.VALIDATED, next.state());
		assertTrue(next.check() > s.check());
	}

	@Test
	public void aHopRetiresTheLoginAndItsReadsUntilTheGameIsBack()
	{
		GameSession s = checked();
		GameSession hop = s.left();
		assertEquals(State.LOGGED_IN, hop.state());
		assertTrue(hop.check() > s.check());
		assertTrue(hop.contextGeneration() > s.contextGeneration());
		assertEquals(GameSession.NO_ACCOUNT, hop.accountHash());
		assertNull(hop.membership());
		assertFalse(hop.goldKnown());
		assertFalse(hop.detectionPending());
		GameSession back = hop.rejoined();
		assertTrue("the new world reports its Character again", back.detectionPending());
		assertEquals(State.VALIDATED, validated(back, HASH_A).state());
	}

	@Test
	public void aCheckAskedBeforeAHopCannotCheckTheNextWorld()
	{
		GameSession s = validated(GameSession.initial().login(), HASH_A);
		long before = s.check();
		GameSession next = validated(s.left().rejoined(), HASH_A);
		assertEquals(State.VALIDATED, next.characterSettled(before, true).state());
		assertEquals(State.CHARACTER_CHECKED, next.characterSettled(next.check(), true).state());
	}

	@Test
	public void anAccountSwitchRetiresTheLoginAndKeepsTheNewHash()
	{
		GameSession s = checked();
		assertFalse(s.switchesAccount(HASH_A));
		assertTrue(s.switchesAccount(HASH_B));
		assertFalse("nothing observed yet", GameSession.initial().login().switchesAccount(HASH_B));
		GameSession next = s.accountSwitched(HASH_B);
		assertEquals(State.LOGGED_IN, next.state());
		assertEquals(HASH_B, next.accountHash());
		assertTrue(next.detectionPending());
		assertTrue(next.check() > s.check());
		assertTrue(next.contextGeneration() > s.contextGeneration());
		assertFalse(next.goldKnown());
	}

	@Test
	public void anUnsupportedModeHoldsUntilLeftAndThenReportsAgain()
	{
		GameSession s = checked();
		GameSession unsupported = s.enteredUnsupportedMode();
		assertEquals(State.UNSUPPORTED, unsupported.state());
		assertTrue(unsupported.contextGeneration() > s.contextGeneration());
		assertEquals("an unsupported mode never validates", State.UNSUPPORTED,
			unsupported.accountRead(HASH_A).membershipRead(14).validate().state());
		GameSession back = unsupported.leftUnsupportedMode();
		assertEquals(State.LOGGED_IN, back.state());
		assertTrue(back.detectionPending());
		assertEquals("a hop leaves the mode too", State.LOGGED_IN, unsupported.left().state());
	}

	@Test
	public void aLogoutEndsTheLogin()
	{
		GameSession s = checked();
		GameSession out = s.loggedOut();
		assertEquals(State.LOGGED_OUT, out.state());
		assertTrue(out.check() > s.check());
		assertTrue(out.contextGeneration() > s.contextGeneration());
		assertFalse(out.goldKnown());
		assertEquals(GameSession.NO_ACCOUNT, out.accountHash());
		assertEquals("a logged-out window rejoins nothing", out, out.rejoined());
		assertEquals(State.LOGGED_OUT, s.enteredUnsupportedMode().loggedOut().state());
	}

	@Test
	public void adviceIsRefusedInEveryStateButCharacterChecked()
	{
		GameSession loggedIn = GameSession.initial().login().goldRead();
		GameSession validated = validated(GameSession.initial().login(), HASH_A);
		GameSession[] refused = {
			GameSession.initial().goldRead(),
			loggedIn,
			validated,
			validated.enteredUnsupportedMode().goldRead(),
			checked().loggedOut().goldRead(),
			checked().left().goldRead(),
			checked().characterUnchecked(),
		};
		for (GameSession s : refused)
		{
			assertFalse(s.state() + " refuses advice", s.adviceAllowed());
		}
		for (State state : State.values())
		{
			assertEquals(state == State.CHARACTER_CHECKED, stateOf(state).adviceAllowed());
		}
		assertFalse("a check without coins refuses advice",
			checked().stopped().characterSettled(checked().stopped().check(), true).adviceAllowed());
	}

	private static GameSession stateOf(State state)
	{
		switch (state)
		{
			case LOGGED_OUT: return GameSession.initial().goldRead();
			case LOGGED_IN: return GameSession.initial().login().goldRead();
			case VALIDATED: return validated(GameSession.initial().login(), HASH_A);
			case CHARACTER_CHECKED: return checked();
			case UNSUPPORTED: return checked().enteredUnsupportedMode().goldRead();
			default: throw new AssertionError(state);
		}
	}

	@Test
	public void onlyAValidatedLoginCanBeChecked()
	{
		GameSession loggedIn = GameSession.initial().login();
		assertEquals(State.LOGGED_IN, loggedIn.characterSettled(loggedIn.check(), true).state());
		GameSession unsupported = checked().enteredUnsupportedMode();
		assertEquals(State.UNSUPPORTED, unsupported.characterSettled(unsupported.check(), true).state());
		GameSession s = checked();
		assertEquals("a failed check closes the gate", State.VALIDATED,
			s.characterSettled(s.check(), false).state());
	}

	@Test
	public void aZeroMembershipSettlesAsFreeToPlayOnlyAfterItHolds()
	{
		GameSession s = GameSession.initial().login();
		for (int tick = 1; tick < GameSession.MEMBERSHIP_ZERO_WAIT_TICKS; tick++)
		{
			s = s.membershipRead(0);
			assertNull(s.membership());
		}
		s = s.membershipRead(0);
		assertEquals(CharacterDetectionRequest.F2P, s.membership());
		assertEquals(CharacterDetectionRequest.MEMBER, s.membershipRead(3).membership());
		assertNull(s.membershipRead(-1).membership());
		assertNull("an unread varp starts the wait again", s.membershipRead(-1).membershipRead(0).membership());
	}

	@Test
	public void anUnreadableMembershipAfterACheckClosesTheGateUnderANewCheck()
	{
		GameSession s = checked();
		GameSession lost = s.membershipRead(-1);
		assertEquals(State.LOGGED_IN, lost.state());
		assertNull(lost.membership());
		assertFalse(lost.adviceAllowed());
		assertTrue(lost.check() > s.check());
		assertEquals("the login keeps its account and coins", HASH_A, lost.accountHash());
		assertTrue(lost.goldKnown());
		assertTrue("personal replies from the retired membership are stale", lost.contextGeneration() > s.contextGeneration());
		assertEquals("a membership still waiting to settle is lost too", State.LOGGED_IN,
			s.membershipRead(0).state());
	}

	@Test
	public void aSettledMembershipChangeRequiresAFreshDetectionAndCheck()
	{
		GameSession free = GameSession.initial().login().accountRead(HASH_A).goldRead();
		for (int tick = 0; tick < GameSession.MEMBERSHIP_ZERO_WAIT_TICKS; tick++)
		{
			free = free.membershipRead(0);
		}
		free = free.validate().detected(CharacterDetectionRequest.F2P);
		free = free.characterSettled(free.check(), true);

		GameSession paid = free.membershipRead(14).validate();
		assertEquals(State.VALIDATED, paid.state());
		assertTrue(paid.detectionPending());
		assertFalse(paid.adviceAllowed());
		assertEquals(State.VALIDATED, paid.characterSettled(free.check(), true).state());
		assertTrue(paid.characterSettled(paid.check(), true).adviceAllowed());
	}

	@Test
	public void aRecoveredMembershipValidatesAgainForAFreshCheck()
	{
		GameSession lost = checked().membershipRead(-1);
		assertEquals("nothing validates without a membership", State.LOGGED_IN, lost.validate().state());
		GameSession back = lost.membershipRead(14).validate();
		assertEquals(State.VALIDATED, back.state());
		assertEquals(CharacterDetectionRequest.MEMBER, back.membership());
		assertEquals("revalidation keeps the check", lost.check(), back.check());
		GameSession rechecked = back.characterSettled(back.check(), true);
		assertEquals(State.CHARACTER_CHECKED, rechecked.state());
		assertTrue(rechecked.adviceAllowed());
		GameSession held = rechecked.membershipRead(14);
		assertEquals("a settled membership leaves a checked login alone", State.CHARACTER_CHECKED, held.state());
		assertEquals(rechecked.check(), held.check());
	}

	@Test
	public void aLateResultFromTheRetiredCheckCannotCheckTheRecoveredLogin()
	{
		GameSession validated = validated(GameSession.initial().login(), HASH_A);
		long retired = validated.check();
		GameSession lost = validated.membershipRead(-1);
		assertEquals("a late result cannot check an unvalidated login", State.LOGGED_IN,
			lost.characterSettled(retired, true).state());
		GameSession back = lost.membershipRead(14).validate();
		assertEquals(State.VALIDATED, back.characterSettled(retired, true).state());
		GameSession checked = back.characterSettled(back.check(), true);
		assertEquals("a late failure from the retired check leaves the new check", State.CHARACTER_CHECKED,
			checked.characterSettled(retired, false).state());
	}

	@Test
	public void aMembershipChangeAfterDetectionReportsAgain()
	{
		GameSession s = validated(GameSession.initial().login(), HASH_A).detected(CharacterDetectionRequest.MEMBER);
		assertFalse(s.detectionPending());
		assertFalse(s.detectionDue().detectionPending());
		GameSession lapsed = s.membershipRead(0);
		for (int tick = 1; tick < GameSession.MEMBERSHIP_ZERO_WAIT_TICKS; tick++)
		{
			lapsed = lapsed.membershipRead(0);
		}
		assertTrue(lapsed.detectionDue().detectionPending());
		assertEquals("a login that reports nothing keeps the last report", CharacterDetectionRequest.MEMBER,
			s.detected(null).detectedMembership());
	}

	@Test
	public void theEdtFlagSurvivesClientThreadTransitions()
	{
		GameSession s = checked().withResumeNeeded(true);
		assertTrue(s.left().rejoined().login().resumeNeeded());
		assertFalse(s.stopped().resumeNeeded());
	}
}
